// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { useId, useState } from 'react';
import { errorMessage } from '../../api/client';
import { qk } from '../../api/keys';
import { ofOneCopy, useDiskPlans, useOneCopy } from '../../api/diskPlans';
import { useDiskDecision, useHostAction, useHostDisks } from '../../api/queries';
import type { DiskPlan, HostDetail, HostDisks } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { DiskAnswers } from '../../components/DiskAnswers';
import { DiskItems, GoneAndStays } from '../../components/GoneAndStays';
import { ResetBox } from '../../components/ResetBox';
import { mayBeRuledOut } from '../../lib/acquisition';
import { dayAndTime, decisionLine, eraseAllLine, OTHERS_LABEL } from '../../lib/decision';
import { answerHere, asksAboutDisks, knownDisks, pastDecision, SEEN, wishText, withDisks, type DiskAnswer, type KnownDisks } from '../../lib/diskAnswers';
import { disksVersion, disksWordLabel, lookedFrom } from '../../lib/disks';
import { heldText } from '../../lib/hold';
import { hostTitle, showsObjectName } from '../../lib/host';
import { refusalText, refusedFor } from '../../lib/makeReady';
import { newServerComes, takesOwnMove } from '../../lib/newServers';
import { returnUndecided, returnWaits } from '../../lib/returns';
import { resetAsk, shutdownSteps, type ResetAsk } from '../../lib/shutdown';
import { ACTION_HELP, ACTION_LABEL } from '../../lib/status';
import { decidesAfterMove, keepsDataText, mayBeInRescue, rescueRequired, rescueUnknown, ruleHoldsOn, stillInRescue, type RescueThen } from '../../lib/waiting';

/**
 * Asks before one server restarts into the rescue system: what becomes of it
 * then, what may happen to its disks later where it stays there, and whether one
 * that does not shut down may be reset; and for the host's object name. makeReady
 * starts at the answer that it stays there.
 *
 * It asks for the operation itself, and before that saves the decision about the
 * disks that the person saw here, where one is made: both under the one name
 * that is typed. A decision that is refused moves nothing. One whose move is
 * refused holds, and is said here; what is asked again then is the move alone.
 */
export function RescueDialog({
  host,
  makeReady = false,
  onClose,
  onRequested,
}: {
  host: HostDetail;
  makeReady?: boolean;
  onClose: () => void;
  onRequested: (then: RescueThen) => void;
}) {
  const { can } = useAuth();
  const qc = useQueryClient();
  const decide = useDiskDecision();
  const move = useHostAction();
  const [then, setThen] = useState<RescueThen>(makeReady ? 'wait' : 'back');
  const [picked, setPicked] = useState<DiskAnswer>('ask');
  const [free, setFree] = useState(false);
  // What the person allowed: where the host changes meanwhile, and another
  // box stands there, that one is not ticked.
  const [allowed, setAllowed] = useState<ResetAsk>('none');
  const [error, setError] = useState<string | null>(null);

  // The host itself may not say yet what somebody decided a moment ago.
  const disks = useHostDisks(host.namespace, host.name, disksVersion(host) ?? '');
  const answer = disks.data ?? null;
  const seen = withDisks(host, disks.data);
  const known = knownDisks(seen.disks);
  const past = answer ? pastDecision(answer, ruleHoldsOn(host)) : '';
  const mayDecide = can('hosts.install', host.namespace);
  const asks = then === 'wait' && asksAboutDisks(known);
  // Without what is known of them there is nothing to decide from.
  const off = (a: DiskAnswer) => {
    if (a !== 'ask' && !answer) return disks.isError ? 'What is known of its disks could not be read' : 'Reading what is known of its disks';
    return answerHere(known, a).but;
  };
  // An answer that cannot be given any more is not given.
  const given = off(picked) ? 'ask' : picked;
  const wish = asks && mayDecide ? answerHere(known, given).wish : null;
  const [planned] = useDiskPlans(wish && answer ? [{ host, wish, version: answer.resourceVersion }] : []);
  const plan = wish ? (planned?.data ?? null) : null;
  // A plan of another copy than the one shown is not saved; both are read again.
  const pair = { host, disks: disks.data, plan: wish ? planned : undefined };
  useOneCopy([pair]);
  const planReady = plan !== null && ofOneCopy(pair) && !planned?.isFetching && plan.hash !== '' && plan.problems.length === 0;

  const nothingToLose = (wish ? plan?.nothingToLose : answer?.nothingToLose) ?? false;
  const reset = resetAsk(host, nothingToLose);
  const mayReset = reset !== 'none' && allowed === reset;
  // Whoever typed the name agreed to this: what it says of the disks and what is
  // decided about them, which its own decision does not change once it is saved,
  // and how the server comes to its restart.
  const agreesTo = JSON.stringify([
    disks.isPending ? 'reading' : wish ? (plan?.hash || 'asking') : known === 'decided' ? answer?.decision?.hash : [known, answer?.decision?.hash, past],
    [seen.disks?.word, seen.disks?.sentence, seen.disks?.at, answer?.survey?.hash],
    [host.power, stillInRescue(host), host.rescue?.state === 'NoAnswer', rescueUnknown(host), host.disks?.word === 'blank', nothingToLose, reset],
    [returnWaits(host), returnUndecided(host), newServerComes(host), keepsDataText(seen)],
  ]);
  const taken = takesOwnMove(host, then);
  const busy = decide.isPending || move.isPending;

  const ask = async () => {
    setError(null);
    let decided = false;
    try {
      if (wish) {
        if (!plan || !planReady) return;
        await decide.mutateAsync({ host, decision: { ...wish, hash: plan.hash, resourceVersion: plan.resourceVersion, free, confirm: host.name } });
        decided = true;
      }
      // The API checks the name that was typed for this one too.
      await move.mutateAsync({ host, action: 'acquire-rescue', confirm: host.name, params: { then, ...(mayReset ? { hard: 'true' } : {}) } });
    } catch (err) {
      setError(
        wish && !decided
          ? `The decision about its disks: ${refusalText(err, 'decision')}${refusedFor(err) ? ' The server was not moved.' : ''}`
          : refusedFor(err)
            ? `${ACTION_LABEL['acquire-rescue']} was refused: ${errorMessage(err)}${decided ? `. ${DECISION_HOLDS}` : ''}`
            : `${ACTION_LABEL['acquire-rescue']}: ${refusalText(err, 'move', decided)}`,
      );
      // The move may be under way all the same: the host says so.
      if (!refusedFor(err)) void qc.invalidateQueries({ queryKey: qk.host(host.namespace, host.name) });
      return;
    }
    onRequested(then);
    onClose();
  };

  return (
    <ConfirmDialog
      open
      size="md"
      onClose={onClose}
      onConfirm={() => void ask()}
      ready={!disks.isPending && (reset !== 'must' || mayReset) && (!wish || planReady)}
      busy={busy}
      error={error}
      danger
      title={makeReady ? `Make ${hostTitle(host)} ready for an install?` : `Acquire ${hostTitle(host)} through the rescue system?`}
      confirmLabel={makeReady && then === 'wait' ? 'Make ready' : ACTION_LABEL['acquire-rescue']}
      typeToConfirm={host.name}
      typeToConfirmWhat="the host's object name"
      agreesTo={agreesTo}
    >
      {host.hold && (
        <p className="font-medium break-words" data-testid="held-sentence">
          {heldText(host)}.{host.hold.note && <span className="font-normal"> “{host.hold.note}”</span>}
        </p>
      )}
      <p>{ACTION_HELP['acquire-rescue']}</p>
      <Afterwards host={host} then={then} onThen={setThen} />
      {taken && (
        <p className="font-medium" data-testid="takes-return">
          {taken}
        </p>
      )}
      {then === 'wait' && (
        <>
          {disks.isPending ? (
            <p className="text-xs text-muted">Reading what is known of its disks…</p>
          ) : (
            <WhatIsThere host={seen} answer={answer} known={known} past={past} replaced={wish !== null} listed={wish?.allow === 'listed'} />
          )}
          {disks.isError && (
            <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
              Could not read what is known of its disks: {errorMessage(disks.error)}
            </p>
          )}
          {asks && (
            <DiskAnswers
              answer={given}
              onAnswer={setPicked}
              mayDecide={mayDecide}
              help={(a) => answerHelp(a, known, answer)}
              off={off}
              free={free}
              onFree={wish ? setFree : null}
            />
          )}
          {wish && <WhatIsDecided plan={plan} asking={planned?.isFetching ?? true} error={planned?.error ?? null} />}
          {!wish && !disks.isPending && <DecidesThen host={seen} />}
        </>
      )}
      <RescueSteps host={host} then={then} nothingToLose={nothingToLose} />
      {reset !== 'none' && <ResetBox ask={reset} checked={mayReset} onChange={(on) => setAllowed(on ? reset : 'none')} />}
      <p className="text-xs text-muted">
        Server #{host.serverID} of account {host.account}
        {showsObjectName(host) && (
          <>
            , host <span className="font-mono text-fg">{host.name}</span>
          </>
        )}
        .
      </p>
    </ConfirmDialog>
  );
}

const DECISION_HOLDS = 'What you decided about its disks is saved, and holds. It starts nothing.';

/** What an answer means for this server. */
function answerHelp(answer: DiskAnswer, known: KnownDisks, disks: HostDisks | null): string {
  switch (answer) {
    case 'ask':
      return 'Nothing is decided now, and nothing is erased before somebody decides.';
    case 'seen':
      return disks?.survey ? eraseAllLine(disks.survey) : '';
    case 'oldSystem':
      if (known === 'oldSystem') return `The last look found an old system and nothing else.${disks?.survey ? ` ${eraseAllLine(disks.survey)}` : ''}`;
      return `${wishText({ way: 'erase', allow: 'ifOldSystem' })}.`;
    case 'anything':
      return `${wishText({ way: 'erase', allow: 'anything' })}. Nobody will have seen it.`;
  }
}

/** What the last look found on the disks, or what somebody decided about them already. */
function WhatIsThere({
  host,
  answer,
  known,
  past,
  replaced,
  listed,
}: {
  host: HostDetail;
  answer: HostDisks | null;
  known: KnownDisks;
  /** A decision that does not hold any more, and whether the answer below replaces it. */
  past: string;
  replaced: boolean;
  /** What is on them is listed below, with what goes and what stays. */
  listed: boolean;
}) {
  const { disks } = host;
  const [open, setOpen] = useState(false);
  const looked = disks !== null && !['', 'not-looked'].includes(disks.word);
  const decision = known === 'decided' || known === 'keeps' ? (answer?.decision ?? null) : null;
  // Whoever has it listed as gone below need not read it twice.
  const details = looked && !listed && !decision && disks.word !== 'blank';
  const [found] = useDiskPlans(details && open ? [{ host, wish: SEEN, version: answer?.resourceVersion ?? '' }] : []);
  return (
    <div className="space-y-1.5" data-testid="disks-found">
      {looked ? (
        <p>
          On its disks at the last look ({[dayAndTime(disks.at), lookedFrom(disks.from)].filter(Boolean).join(', ')}):{' '}
          {disks.word === 'blank' ? (
            'they look empty. There is nothing to decide.'
          ) : (
            <>
              <bdi>{disks.sentence || disksWordLabel(disks.word)}</bdi>.
            </>
          )}
        </p>
      ) : (
        <p>Nobody has looked at its disks{answer?.reason ? <>: {answer.reason}</> : ''}.</p>
      )}
      {decision && (
        <p className="font-medium" data-testid="disks-decided">
          {decisionLine(decision)} {decision.free && `${OTHERS_LABEL}. `}
          <span className="font-normal">It stays as it is: change it in the panel What happens to its disks.</span>
        </p>
      )}
      {past && (
        <p className="font-medium" data-testid="disks-past">
          {past}. <span className="font-normal">{replaced ? 'What is decided here replaces it.' : 'Nothing replaces it here.'}</span>
        </p>
      )}
      {details && (
        <details onToggle={(e) => setOpen(e.currentTarget.open)}>
          <summary className="cursor-pointer text-xs text-accent-text">What is on them</summary>
          <div className="mt-1.5 max-h-60 overflow-y-auto rounded-md border border-border px-3 py-2 text-xs">
            {found?.data ? (
              <DiskItems title="On its disks" items={[...found.data.gone, ...found.data.stays]} testId="disks-items" />
            ) : (
              <p>{found?.error ? `Could not read it: ${errorMessage(found.error)}` : 'Reading it…'}</p>
            )}
          </div>
        </details>
      )}
    </div>
  );
}

/** What the answer decides, as the API makes the decision: nobody agrees to what is not shown. */
function WhatIsDecided({ plan, asking, error }: { plan: DiskPlan | null; asking: boolean; error: Error | null }) {
  if (error) {
    return (
      <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
        Could not ask what it would do: {errorMessage(error)}
      </p>
    );
  }
  if (!plan) return <p className="text-xs text-muted">Asking what that comes to…</p>;
  return (
    <div className="space-y-2 text-xs" aria-busy={asking || undefined} data-testid="disks-planned">
      {plan.problems.map((p, i) => (
        <p key={i} className="text-rose-700 dark:text-rose-300">
          <bdi>{p.text}</bdi>
        </p>
      ))}
      {(plan.gone.length > 0 || plan.stays.length > 0) && (
        <div className="rounded-md border border-border px-3 py-2">
          <GoneAndStays gone={plan.gone} stays={plan.stays} />
        </div>
      )}
      {plan.warnings.map((w, i) => (
        <p key={i} className="text-amber-800 dark:text-amber-300">
          <bdi>{w.text}</bdi>
        </p>
      ))}
      <p className="text-muted">
        The decision is saved first, and erases nothing by itself. meshi looks at the disks again in the rescue system: if there is more
        than it covers, it does not hold, and somebody decides again.
      </p>
    </div>
  );
}

/** What becomes of the server after an acquisition through the rescue system, and what each means. */
function Afterwards({ host, then, onThen }: { host: HostDetail; then: RescueThen; onThen: (then: RescueThen) => void }) {
  const id = useId();
  const choice = (value: RescueThen, label: string, help: string) => (
    <div className="flex items-start gap-2">
      <input
        type="radio"
        id={`${id}-${value}`}
        name={`${id}-then`}
        checked={then === value}
        onChange={() => onThen(value)}
        aria-describedby={`${id}-${value}-help`}
        className="mt-1 size-3.5 shrink-0 accent-[var(--c-accent)]"
      />
      <div>
        <label htmlFor={`${id}-${value}`}>{label}</label>
        <p id={`${id}-${value}-help`} className="text-xs text-muted">
          {help}
        </p>
      </div>
    </div>
  );
  return (
    <fieldset className="space-y-1.5" data-testid="rescue-then">
      <legend className="mb-1 font-medium">Afterwards</legend>
      {choice(
        'back',
        'Start it from its disks again',
        host.power === 'off' ? 'It is off now, and is switched off again at the end.' : 'Its own system runs again.',
      )}
      {choice(
        'wait',
        'Leave it in the rescue system, ready for an install',
        `Its own system does not run then. Whoever has the account's key gets in as root; password logins are off.${
          host.provider === 'hetzner-cloud' ? ' It costs the same as a running server.' : ''
        }`,
      )}
    </fieldset>
  );
}

/**
 * That a server which waits is not all that its account asks for: somebody
 * decides about its disks as well. In every account, when an install that keeps
 * the data can start there.
 */
function DecidesThen({ host }: { host: HostDetail }) {
  const keeps = keepsDataText(host);
  if (keeps) {
    return (
      <p className="font-medium" data-testid="then-decide">
        {keeps}
      </p>
    );
  }
  const decides = rescueRequired(host) ? decidesAfterMove(host) : 'no';
  if (decides === 'no' || decides === 'again') return null;
  return (
    <p data-testid="then-decide">
      {decides === 'yes'
        ? 'Then somebody decides about its disks: until that the host stays Pending.'
        : 'meshi looks at its disks there. If they are not empty, somebody decides about them then: until that the host stays Pending.'}
    </p>
  );
}

/** What an acquisition through the rescue system does to the server and at the ISP. */
function RescueSteps({ host, then, nothingToLose }: { host: HostDetail; then: RescueThen; nothingToLose: boolean }) {
  return (
    <ul className="list-disc space-y-1.5 pl-4 text-xs text-muted" data-testid="rescue-steps">
      {shutdownSteps(host, nothingToLose, then === 'back').map((step) => (
        <li key={step}>{step}</li>
      ))}
      {mayBeInRescue(host) && <li>If it fails, or somebody cancels it, meshi does not start the server from its disks.</li>}
      <li>meshi registers the account&apos;s SSH key at the ISP if it is not there. The key stays there.</li>
      <li>A rescue system someone else armed is left alone: the operation fails.</li>
      {mayBeRuledOut(host.acquisition.state) && (
        <li>If it finds something wrong, the host is ruled out until an acquisition finds it in order or someone accepts it.</li>
      )}
    </ul>
  );
}
