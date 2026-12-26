// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useMemo, useState } from 'react';
import { Link } from 'react-router';
import { ofOneCopy, useDiskPlans, useDisksOfHosts, useOneCopy } from '../../api/diskPlans';
import { useAccounts, useHosts } from '../../api/queries';
import type { Account, DiskPlan, DiskWish, Host, HostDisks } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { DiskAnswers } from '../../components/DiskAnswers';
import { DiskItems, GoneAndStays } from '../../components/GoneAndStays';
import { ResetBox } from '../../components/ResetBox';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { mayBeRuledOut } from '../../lib/acquisition';
import { dayAndTime, decisionWay } from '../../lib/decision';
import { answerHere, asksAboutDisks, knownDisks, pastDecision, SEEN, withDisks, type DiskAnswer, type KnownDisks } from '../../lib/diskAnswers';
import { disksVersion, disksWordLabel, disksWordTone } from '../../lib/disks';
import { formatDiskSize, plural } from '../../lib/format';
import { holdDay, holderText } from '../../lib/hold';
import { hostTitle, showsObjectName } from '../../lib/host';
import { fasterWithOneSync, hostNotes, keptHere, movesNow, notMoved, pendingThenText, queueText, type Move } from '../../lib/makeReady';
import { beforeStep } from '../../lib/phaseWords';
import { accountSettingsPath } from '../../lib/rescueSetting';
import { resetAsk, resetForMany, restartWords, type ResetAsk } from '../../lib/shutdown';
import { objectKey } from '../../lib/util';
import { decidesAfterMove, rescueRequired, ruleHoldsOn, waitsInRescue } from '../../lib/waiting';
import { MovesAsked } from './MovesAsked';

/** A selected host as it is now; gone says that the list does not have it any more. */
interface Chosen {
  host: Host;
  gone: boolean;
}

/**
 * Makes the servers of a selection ready for an install: one dialog for all of
 * them, which lists each with what the last look found and what is to happen to
 * it, and those that it does not apply to with the reason. Then it asks for each
 * (MovesAsked), and says how that went. It follows the hosts of chosen as they
 * change, also out of the filters that they were selected with.
 */
export function MakeReadyMany({ chosen, namespace, onClose }: { chosen: Host[]; namespace: string; onClose: () => void }) {
  const [round, setRound] = useState({ no: 0, hosts: chosen });
  const [moves, setMoves] = useState<Move[] | null>(null);
  const list = useHosts(namespace ? { namespace } : {});
  const all = list.isPlaceholderData ? undefined : list.data?.items;
  const hosts = useMemo<Chosen[]>(() => {
    const now = new Map((all ?? []).map((h) => [objectKey(h), h]));
    return round.hosts.map((h) => ({ host: now.get(objectKey(h)) ?? h, gone: all !== undefined && h.phase !== 'Archived' && !now.has(objectKey(h)) }));
  }, [round.hosts, all]);
  if (moves) {
    return (
      <MovesAsked
        moves={moves}
        now={hosts.map((c) => c.host)}
        onClose={onClose}
        onAgain={(rest) => {
          setRound({ no: round.no + 1, hosts: rest });
          setMoves(null);
        }}
      />
    );
  }
  return <Ask key={round.no} hosts={hosts} all={all} namespace={namespace} onClose={onClose} onAsk={setMoves} />;
}

/** A host with what the API says of its disks now: the list may be behind that. */
interface Heard {
  host: Host;
  /** undefined while it is read, or where that failed. */
  answer: HostDisks | undefined;
  reading: boolean;
  error: string;
}

/** One server that can be moved, and what the answers in the dialog come to for it. */
interface Row {
  host: Host;
  known: KnownDisks;
  /** What to know of it before it restarts, beside its disks: a decision about them that does not hold any more is among it. */
  notes: string[];
  /** What is decided about its disks, and its plan as the API made it; null where nothing is. */
  wish: DiskWish | null;
  plan: DiskPlan | null;
  /** What happens to its disks, in a sentence. */
  disks: string;
  /** Something about it is still asked for. */
  loading: boolean;
  nothingToLose: boolean;
  /** What the dialog asks before a reset; none also for a server whose data is to be kept: no box here is about it. */
  ask: ResetAsk;
}

function Ask({
  hosts,
  all,
  namespace,
  onClose,
  onAsk,
}: {
  hosts: Chosen[];
  /** Every host of the namespace, for the queue; undefined until they were read. */
  all: Host[] | undefined;
  namespace: string;
  onClose: () => void;
  onAsk: (moves: Move[]) => void;
}) {
  const { can } = useAuth();
  const accounts = useAccounts(namespace);
  const [answer, setAnswer] = useState<DiskAnswer>('ask');
  const [free, setFree] = useState(false);
  const [mayReset, setMayReset] = useState(false);
  const [mustReset, setMustReset] = useState(false);
  const [open, setOpen] = useState(false);
  const accountOf = (h: Host) => accounts.data?.items.find((a) => a.namespace === h.namespace && a.name === h.account);
  const why = (h: Host) =>
    notMoved(h, accountOf(h), {
      operate: can('hosts.operate', h.namespace),
      update: can('hosts.update', h.namespace),
      writeAccount: can('accounts.write', h.namespace),
    });
  const listed = hosts.map(({ host, gone }) => ({ host, why: gone ? 'It is not in the list any more: somebody archived or deleted it' : why(host) }));
  const heard = useHeard(listed.filter((c) => c.why === '').map((c) => c.host));
  // Whoever decided what cannot be read may have wanted the data.
  const heardWhy = ({ host, answer }: Heard) => (answer?.decision?.problem ? `${pastDecision(answer)}: decide about them on its own page` : why(host));
  const others = [...listed.filter((c) => c.why !== ''), ...heard.map((h) => ({ host: h.host, why: heardWhy(h) })).filter((c) => c.why !== '')];
  const movable = heard.filter((h) => heardWhy(h) === '');

  const asked = movable.filter((h) => asksAboutDisks(knownDisks(h.host.disks)));
  const unseen = asked.filter((h) => knownDisks(h.host.disks) === 'unseen').length;
  const off = (a: DiskAnswer) => (a === 'seen' && unseen === asked.length ? 'Nobody has looked at their disks yet' : '');
  // An answer that cannot be given any more is not given.
  const given = off(answer) ? 'ask' : answer;
  const { rows, found } = useRows(movable, given, (h) => can('hosts.install', h.namespace), open);
  const must = rows.filter((r) => r.ask === 'must');
  const may = rows.filter((r) => r.ask === 'may');
  const going = mustReset ? rows : rows.filter((r) => r.ask !== 'must');
  const allowed = (r: Row) => (r.ask === 'must' ? mustReset : r.ask === 'may' && mayReset);
  const loading = accounts.isPending || rows.some((r) => r.loading);
  const n = going.length;
  // Whoever typed the number agreed to these servers, and to this of each.
  const agreesTo = loading
    ? 'reading'
    : JSON.stringify(
        going.map(({ host: h, plan, known, ask, disks, notes, nothingToLose }) => [
          objectKey(h),
          plan?.hash ?? '',
          plan?.warnings ?? [],
          known,
          ask,
          h.disks?.at ?? '',
          h.disks?.sentence ?? '',
          disks,
          notes,
          restartWords(h, nothingToLose, false),
        ]),
      );

  if (movable.length === 0) {
    return (
      <Dialog open size="lg" onClose={onClose} title="None of these servers can be made ready now" footer={<Button data-autofocus onClick={onClose}>Close</Button>}>
        <NotMoved others={others} />
      </Dialog>
    );
  }

  const deciding = asked.some((h) => can('hosts.install', h.host.namespace));
  const undecided = loading ? [] : going.filter((r) => !r.wish && rescueRequired(r.host)).map((r) => decidesAfterMove(r.host));
  const pending = pendingThenText(undecided.filter((d) => d === 'yes').length, undecided.filter((d) => d === 'perhaps').length);
  const unknown = rows.filter((r) => beforeStep(r.host) === 'look').length;
  const cloud = going.some((r) => r.host.provider === 'hetzner-cloud');
  const accountNames = [...new Set(going.map((r) => `${r.host.namespace}/${r.host.account}`))];
  return (
    <ConfirmDialog
      open
      size="lg"
      scrolls="whole"
      danger
      onClose={onClose}
      title={`Make ${plural(n, 'server')} ready for an install?`}
      confirmLabel="Make ready"
      ready={!loading && n > 0}
      typeToConfirm={String(n)}
      typeToConfirmWhat="the number of servers"
      agreesTo={agreesTo}
      onConfirm={() =>
        onAsk(
          going.map((r) => ({
            host: r.host,
            decision: r.wish && r.plan ? { ...r.wish, hash: r.plan.hash, resourceVersion: r.plan.resourceVersion, free } : null,
            params: { then: 'wait', ...(allowed(r) ? { hard: 'true' as const } : {}) },
          })),
        )
      }
    >
      {/* The focus starts here: the arrow keys and Page Down scroll through the list, and Tab goes to what is asked. */}
      <p tabIndex={-1} data-autofocus className="focus:outline-none">
        Whatever runs on these servers stops. meshi asks the system of each to shut down, starts the server in the ISP&apos;s rescue system,
        looks at its hardware and its disks there, and leaves it there, ready for an install. That erases nothing.
      </p>
      <ul className="list-disc space-y-1 pl-4 text-xs text-muted">
        <li>
          Their own systems do not run then. Whoever has the account&apos;s key gets in as root; password logins are off.
          {cloud && ' It costs the same as a running server.'}
        </li>
        {going.some((r) => mayBeRuledOut(r.host.acquisition.state)) && (
          <li>A host where meshi finds something wrong is ruled out until an acquisition finds it in order or someone accepts it.</li>
        )}
      </ul>

      {asked.length > 0 ? (
        <DiskAnswers
          many
          answer={given}
          onAnswer={setAnswer}
          mayDecide={deciding}
          help={(a) => helpForMany(a, unseen, asked.length)}
          off={off}
          free={free}
          onFree={rows.some((r) => r.wish) ? setFree : null}
        />
      ) : (
        <p className="text-xs text-muted">Nothing is asked about their disks: they look empty, or somebody decided about them already.</p>
      )}
      {pending && <p data-testid="make-ready-pending">{pending}</p>}

      <section className="space-y-1.5" aria-labelledby="make-ready-servers">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h3 id="make-ready-servers" className="font-medium">
            {plural(rows.length, 'server')}, with what the last look found
          </h3>
          {rows.some((r) => seen(r.host)) && (
            <Button size="sm" variant="ghost" aria-expanded={open} onClick={() => setOpen(!open)}>
              {open ? 'Hide what is on each' : 'Show what is on each'}
            </Button>
          )}
        </div>
        {unknown > 0 && (
          <p className="text-xs" data-testid="make-ready-unknown">
            {unknown === 1 ? '1 of them was there before meshi, and nobody has looked at it' : `${unknown} of them were there before meshi, and nobody has looked at them`}: find out
            what runs there first.
          </p>
        )}
        <ul className="divide-y divide-border rounded-md border border-border" data-testid="make-ready-list">
          {rows.map((r) => (
            <ServerRow
              key={objectKey(r.host)}
              row={r}
              manyAccounts={accountNames.length > 1}
              restart={r.ask === 'must' && !mustReset ? 'it is left out: the ISP does not say whether it is on' : restartWords(r.host, r.nothingToLose, allowed(r))}
              open={open}
              found={found.get(objectKey(r.host))}
            />
          ))}
        </ul>
      </section>

      {others.length > 0 && <NotMoved others={others} />}

      {may.length > 0 && <ResetBox ask="may" checked={mayReset} onChange={setMayReset} {...resetForMany('may', may.length)} />}
      {must.length > 0 && (
        <ResetBox
          ask="must"
          required={false}
          checked={mustReset}
          onChange={setMustReset}
          {...resetForMany('must', must.length, nameList(must.map((r) => hostTitle(r.host))))}
        />
      )}

      <Queue
        accounts={accountNames}
        accountOf={(key) => accounts.data?.items.find((a) => objectKey(a) === key)}
        mayWrite={(a) => can('accounts.write', a.namespace)}
        going={going.map((r) => r.host)}
        all={all}
      />
      {loading && <p className="text-xs text-muted">Reading what is known of them…</p>}
    </ConfirmDialog>
  );
}

const nameList = (names: string[]): string =>
  names.length === 1 ? (names[0] ?? '') : names.length <= 4 ? `${names.slice(0, -1).join(', ')} and ${names.at(-1) ?? ''}` : `${names.slice(0, 3).join(', ')} and ${names.length - 3} more`;

const seen = (h: Host) => h.disks !== null && !['', 'not-looked', 'blank'].includes(h.disks.word);

/** What an answer means for a selection. */
function helpForMany(answer: DiskAnswer, unseen: number, n: number): string {
  switch (answer) {
    case 'ask':
      return 'Nothing is decided now, and nothing is erased before somebody decides.';
    case 'seen':
      return `Decided for each server from its own look.${unseen > 0 ? ` Nobody has looked at ${unseen} of the ${n}: these are asked about after the look.` : ''}`;
    case 'oldSystem':
      return 'Decided where the last look found an old system and nothing else, and for servers that nobody has looked at, only if that is so. The others are asked about after the look.';
    case 'anything':
      return 'Decided without a look for servers that nobody has looked at: nobody will have seen what is lost. For the others it is what the last look found, and no more.';
  }
}

/** Reads what the API says of the disks of each host, once the dialog is open: the list may not have the last decision or look yet. */
function useHeard(hosts: Host[]): Heard[] {
  const read = useDisksOfHosts(hosts.map((host) => ({ host, version: disksVersion(host) ?? '' })));
  return hosts.map((host, i) => {
    const { data, error, isPending = true, isFetchedAfterMount = false } = read[i] ?? {};
    if (isPending || !isFetchedAfterMount) return { host, answer: undefined, reading: true, error: '' };
    if (error) return { host, answer: undefined, reading: false, error: error.message };
    return { host: withDisks(host, data), answer: data, reading: false, error: '' };
  });
}

/** Works out what the dialog's answer comes to for each server, with the plans of the API; found has what is on each, where that is open. */
function useRows(heard: Heard[], picked: DiskAnswer, mayDecide: (h: Host) => boolean, open: boolean): { rows: Row[]; found: Map<string, Found> } {
  const wishes = heard.map((h) => {
    const known = knownDisks(h.host.disks);
    const here = answerHere(known, picked);
    return { ...h, known, here, wish: h.answer && mayDecide(h.host) ? here.wish : null, version: h.answer?.resourceVersion ?? '' };
  });
  const planned = wishes.filter((w): w is typeof w & { wish: DiskWish } => w.wish !== null);
  const plans = useDiskPlans(planned.map(({ host, wish, version }) => ({ host, wish, version })));
  const pairs = planned.map((w, i) => ({ host: w.host, disks: w.answer, plan: plans[i] }));
  useOneCopy(pairs);

  const rows = wishes.map((w): Row => {
    const { host, known, answer } = w;
    const pair = pairs[planned.findIndex((p) => p.host === host)];
    const plan = pair?.plan;
    const loading = w.reading || (pair !== undefined && (plan === undefined || plan.isFetching || (plan.data !== undefined && !ofOneCopy(pair))));
    const made = !loading && plan?.data && plan.data.hash !== '' && plan.data.problems.length === 0 ? plan.data : null;
    const nothingToLose = (known === 'decided' ? answer?.nothingToLose : made?.nothingToLose) ?? false;
    const noPlan = w.wish && !made && !loading ? (plan?.error?.message ?? plan?.data?.problems[0]?.text ?? 'no plan') : '';
    const past = answer ? pastDecision(answer, ruleHoldsOn(host)) : '';
    return {
      host,
      known,
      notes: [...hostNotes(host), ...(past ? [`${past}${made ? '. What is decided now replaces it' : ''}`] : [])],
      wish: made ? w.wish : null,
      plan: made,
      disks: w.reading
        ? 'Its disks: reading what is known of them…'
        : disksText(host, known, { ...w.here, wish: w.wish }, made, w.error ? `could not read what is known of them: ${w.error}` : noPlan, mayDecide(host) || w.here.wish === null),
      loading,
      nothingToLose,
      ask: keptHere(host) ? 'none' : resetAsk(host, nothingToLose),
    };
  });
  // Of a row whose look is decided about, its own plan says what goes and what stays.
  const shown = open ? wishes.filter((w, i) => w.answer !== undefined && seen(w.host) && rows[i]?.plan === null) : [];
  const found = useDiskPlans(shown.map(({ host, version }) => ({ host, wish: SEEN, version })));
  return {
    rows,
    found: new Map(shown.map((w, i) => [objectKey(w.host), { plan: found[i]?.data ?? null, error: found[i]?.error?.message ?? '' }])),
  };
}

const AFTER_THE_LOOK = 'asked about after the look in the rescue system';

/** What happens to the disks of one server, by what the person answered. */
function disksText(
  { disks }: Host,
  known: KnownDisks,
  here: { wish: DiskWish | null; but: string },
  plan: DiskPlan | null,
  failed: string,
  mayDecide: boolean,
): string {
  if (known === 'decided' || known === 'keeps') {
    const day = holdDay(disks?.decidedAt ?? null);
    return `${holderText(disks?.by ?? '')} decided about its disks${day && ` on ${day}`}, and that holds`;
  }
  if (known === 'blank') return 'Nothing to decide about its disks';
  if (failed) return `Nothing is decided about its disks, as that cannot be done (${failed}): ${AFTER_THE_LOOK}`;
  if (here.wish?.allow === 'listed') {
    if (!plan) return 'Its disks: asking what that comes to…';
    const { count, used } = plan.lost;
    const lost = count === 0 ? 'nothing that counts' : `${plural(count, 'thing')}${used > 0 ? `, about ${formatDiskSize(used)}` : ''}`;
    return `May be erased: ${lost}${plan.stays.length > 0 ? `. ${plural(plan.stays.length, 'thing')} ${plan.stays.length === 1 ? 'stays' : 'stay'}` : ''}`;
  }
  if (here.wish) return `Its disks: ${decisionWay({ way: here.wish.way, allow: here.wish.allow || 'listed' })}`;
  if (here.but) return `${here.but}: ${AFTER_THE_LOOK}`;
  return mayDecide ? `Its disks: ${AFTER_THE_LOOK}` : `You may not decide about its disks: ${AFTER_THE_LOOK}`;
}

interface Found {
  plan: DiskPlan | null;
  error: string;
}

function ServerRow({
  row: { host, plan, disks, notes },
  manyAccounts,
  restart,
  open,
  found,
}: {
  row: Row;
  manyAccounts: boolean;
  restart: string;
  /** What is on its disks is shown: by its plan, or found where nothing is decided. */
  open: boolean;
  found: Found | undefined;
}) {
  const { disks: d } = host;
  const looked = d !== null && !['', 'not-looked'].includes(d.word);
  return (
    <li className="space-y-0.5 px-3 py-2" data-testid="make-ready-server">
      <p className="wrap-anywhere">
        <span className="font-medium">{hostTitle(host)}</span>
        {(showsObjectName(host) || manyAccounts) && (
          <span className="text-xs text-muted">
            {' '}
            {[showsObjectName(host) ? host.name : '', manyAccounts ? `account ${host.account}` : ''].filter(Boolean).join(', ')}
          </span>
        )}
        {waitsInRescue(host) && (
          <span className="text-xs text-muted">
            , {host.rescue?.state === 'NoAnswer' ? 'does not answer in the rescue system' : "in the rescue system with the account's old key"}
          </span>
        )}
      </p>
      <p className="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 text-xs">
        <Badge tone={disksWordTone(looked ? d.word : 'not-looked')}>{disksWordLabel(looked ? d.word : 'not-looked')}</Badge>
        {looked && (
          <span className="min-w-0 wrap-anywhere">
            {d.sentence && <bdi>{d.sentence}</bdi>} <span className="whitespace-nowrap text-muted">{dayAndTime(d.at)}</span>
          </span>
        )}
      </p>
      {notes.map((note) => (
        <p key={note} className="text-xs wrap-anywhere text-amber-800 dark:text-amber-300" data-testid="make-ready-note">
          {note}.
        </p>
      ))}
      <p className="text-xs wrap-anywhere text-muted">
        {disks}. {restart.charAt(0).toUpperCase() + restart.slice(1)}.
      </p>
      {plan?.warnings.map((w, i) => (
        <p key={i} className="text-xs wrap-anywhere text-amber-800 dark:text-amber-300" data-testid="make-ready-warning">
          <bdi>{w.text}</bdi>
        </p>
      ))}
      {open && plan && plan.gone.length + plan.stays.length > 0 && (
        <div className="rounded-md bg-surface-2/60 px-2 py-1.5 text-xs">
          <GoneAndStays gone={plan.gone} stays={plan.stays} />
        </div>
      )}
      {open && found && (
        <div className="rounded-md bg-surface-2/60 px-2 py-1.5 text-xs">
          {found.plan ? (
            <DiskItems title="On its disks" items={[...found.plan.gone, ...found.plan.stays]} testId="disks-items" />
          ) : (
            <p>{found.error ? `Could not read what is on them: ${found.error}` : 'Reading what is on them…'}</p>
          )}
        </div>
      )}
    </li>
  );
}

/** The hosts of the selection that stay as they are, and why. */
function NotMoved({ others }: { others: { host: Host; why: string }[] }) {
  return (
    <section className="space-y-1.5" aria-labelledby="make-ready-others">
      <h3 id="make-ready-others" className="font-medium">
        {plural(others.length, 'host stays', 'hosts stay')} as {others.length === 1 ? 'it is' : 'they are'}
      </h3>
      <ul className="divide-y divide-border rounded-md border border-border text-xs" data-testid="make-ready-others">
        {others.map(({ host, why }) => (
          <li key={objectKey(host)} className="px-3 py-1.5 wrap-anywhere">
            <span className="font-medium">{hostTitle(host)}</span>
            {showsObjectName(host) && <span className="text-muted"> {host.name}</span>}: {why}.
          </li>
        ))}
      </ul>
    </section>
  );
}

/** How fast it goes, for each account of the selection, and that it can be taken back. */
function Queue({
  accounts,
  accountOf,
  mayWrite,
  going,
  all,
}: {
  accounts: string[];
  accountOf: (key: string) => Account | undefined;
  mayWrite: (account: Account) => boolean;
  going: Host[];
  all: Host[] | undefined;
}) {
  return (
    <section className="space-y-1 text-xs text-muted" aria-labelledby="make-ready-queue" data-testid="make-ready-queue">
      <h3 id="make-ready-queue" className="text-sm font-medium text-fg">
        How long it takes
      </h3>
      {accounts.map((key) => {
        const account = accountOf(key);
        if (!account) return null;
        const n = going.filter((h) => `${h.namespace}/${h.account}` === key).length;
        const before = movesNow(all ?? [], account);
        const faster = fasterWithOneSync(account, n, before);
        return (
          <p key={key}>
            {accounts.length > 1 && <span className="font-medium text-fg">{account.name}: </span>}
            {queueText(account, n, before)}
            {faster > 0 && ` With a sync interval of 1h it would be ${plural(faster, 'move')} an hour.`}
            {faster > 0 && mayWrite(account) && (
              <>
                {' '}
                <Link to={accountSettingsPath(account)} className="text-accent-text hover:underline">
                  Open the account&apos;s settings
                </Link>
              </>
            )}
          </p>
        );
      })}
      <p>
        Until its turn comes a server stays as it is, and its move can be withdrawn: here once they are asked for, and later on the hosts
        page with <b>Withdraw moves…</b> for selected hosts. The filter <b>Rescue system: moving</b> lists them.
      </p>
    </section>
  );
}
