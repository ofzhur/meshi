// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { CircleAlert, TriangleAlert } from 'lucide-react';
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { ApiError, errorMessage } from '../../api/client';
import { useProfile } from '../../api/profiles';
import { useAccounts, useHostDisks, useInstall } from '../../api/queries';
import type {
  DecisionAllow,
  DiskDecision,
  DiskSurvey,
  HostDetail,
  HostDisks,
  HostInstall,
  InstallParams,
  MachineConfigFacts,
  ProfileRef,
} from '../../api/types';
import { ProfilePicker } from '../../components/ProfilePicker';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input, Textarea } from '../../components/ui/form';
import { Skeleton } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { decidedByRule, decisionLine, isUsed, ruleElsewhere, USED_DECISION, whatChanged } from '../../lib/decision';
import { disksVersion } from '../../lib/disks';
import { holderText } from '../../lib/hold';
import { hostTitle } from '../../lib/host';
import {
  changedMeanwhile,
  checkHostname,
  defaultHostname,
  erasesOthers,
  goneSummary,
  installLabel,
  installProblems,
  staysNames,
  systemTitle,
  writtenBefore,
} from '../../lib/install';
import { showsStaying } from '../../lib/keep';
import { mayLetOldKeyIn } from '../../lib/rescueSetting';
import { takesOwnMove } from '../../lib/newServers';
import { keepsThere, rescueUnknown, stillInRescue, waitsInRescue, whyNotKept, whyNotThere } from '../../lib/waiting';
import { DecideForInstall, DecisionColumns, type InstallStep } from './DisksDecision';

type Page = 'disks' | 'system' | 'confirm';

/** What is wrong with the fields of the second page, as meshi says it. */
type Problems = { profile?: string | undefined; hostname?: string | undefined; config?: string | undefined };

/** Those fields, in their order on the page. */
const FIELDS = ['profile', 'hostname', 'config'] as const;

const refKey = (p: ProfileRef | null) => (p ? `${p.profileSource}/${p.profile}` : '');

/**
 * Installs an operating system on a host, in three pages: what happens to
 * its disks (the decision, or the choice of the panel What happens to its
 * disks, Deciding in DisksDecision.tsx, inside the dialog: Next saves
 * it), the system and the host name, and what is gone and stays with the
 * host's name typed. again fills in an earlier installation's profile and
 * host name; decideAgain chooses afresh over the decision there is, which
 * no installation gets further with. A refusal (409) keeps the dialog
 * open: it says why and offers to look again.
 *
 * Talos needs a machine configuration too, a file with the secrets of its
 * cluster: the second page asks for it, and has meshi check it before the
 * third one. The file is nowhere but in the state of this component, and in
 * the requests while they run.
 *
 * Everything the server named is text in a <bdi> of its own.
 */
export function InstallDialog({
  host,
  again,
  decideAgain = false,
  onClose,
}: {
  host: HostDetail;
  again?: HostInstall;
  decideAgain?: boolean;
  onClose: () => void;
}) {
  const qc = useQueryClient();
  const toast = useToast();
  const id = useId();
  const { check, dropCheck, send } = useInstall(host);
  const query = useHostDisks(host.namespace, host.name, disksVersion(host));
  // A host of which meshi knows nothing asks nothing: no look, no decision.
  const known = host.disks !== null;
  const answer = known ? (query.data ?? null) : null;
  const [page, setPage] = useState<Page>('disks');
  const [editing, setEditing] = useState(decideAgain);
  // The decision the person saw when they went on; null for disks that look empty, undecided.
  const [chosen, setChosen] = useState<DiskDecision | null>(null);
  // What meshi refused at the top of the dialog; again where looking at the disks once more helps.
  const [refused, setRefused] = useState<{ text: string; again: boolean } | null>(null);
  const [profile, setProfile] = useState<ProfileRef | null>(again ? { profile: again.profile, profileSource: again.profileSource } : null);
  const [hostname, setHostname] = useState(again?.hostname ?? defaultHostname(host));
  const [typed, setTyped] = useState('');
  const [problems, setProblems] = useState<Problems>({});
  const [config, setConfig] = useState('');
  // Whether the person says that the network in the file is right; null while meshi did not ask.
  const [network, setNetwork] = useState<boolean | null>(null);
  const [facts, setFacts] = useState<MachineConfigFacts | null>(null);
  // The profile that turned out to need a file: one of your own has no family before its first check.
  const [needsFile, setNeedsFile] = useState('');

  const keeps = chosen?.way === 'keep';

  // The decision's own Next: what the choice inside says, and how it saves.
  const [stepState, setStepState] = useState<{ ready: boolean; busy: boolean } | null>(null);
  const submit = useRef<(() => void) | null>(null);
  const saved = useRef<(a: HostDisks) => void>(() => {});
  useEffect(() => {
    saved.current = (a) => {
      setRefused(null);
      setChosen(a.decision);
      setEditing(false);
      setPage('system');
    };
  });
  const step = useMemo<InstallStep>(() => ({ report: setStepState, submit, saved: (a) => saved.current(a) }), []);

  /** Keeps nothing of a request, nor what it said was wrong with the fields. An answer that comes later counts for nothing. */
  const forget = () => {
    setProblems({});
    dropCheck();
    send.reset();
  };

  /**
   * Shows what meshi refused, and puts it in sight and in focus: the button
   * that asked is off until the answer comes, and a button that is off loses
   * the focus.
   */
  const showAt = (what: 'refused' | (typeof FIELDS)[number], change: () => void) => {
    flushSync(change);
    const place = document.getElementById(`${id}-${what}`);
    place?.focus({ preventScroll: true });
    (document.getElementById(`${id}-${what}-error`) ?? place)?.scrollIntoView?.({ block: 'center' });
  };

  const lookAgain = () => {
    setRefused(null);
    setTyped('');
    forget();
    setPage('disks');
    void qc.invalidateQueries({ queryKey: ['host-disks', host.namespace, host.name] });
  };

  const title = hostTitle(host);
  const picked = useProfile(host.namespace, profile);
  const system = (picked && systemTitle(picked.os)) || (profile?.profile ?? '');
  // What was checked is what is sent: the last page, which says what the file makes
  // of the server, keeps it when nobody can read the profiles any more.
  const takesFile = picked?.family === 'talos' || (needsFile !== '' && needsFile === refKey(profile)) || (page === 'confirm' && facts !== null);

  const request = (p: ProfileRef) => ({
    params: {
      profile: p.profile,
      profileSource: p.profileSource,
      hostname,
      ...(chosen ? { decision: chosen.hash } : {}),
      ...(takesFile && network ? { networkFromConfig: 'true' } : {}),
    } satisfies InstallParams,
    ...(takesFile ? { machineConfig: config } : {}),
  });

  /** Shows what of a refusal is about the fields of the second page, at the first of them; says whether anything is. also is what else changes then. */
  const showProblems = (err: unknown, also?: () => void): boolean => {
    const fields = err instanceof ApiError ? installProblems(err) : {};
    const network = fields['params.networkFromConfig'];
    const found: Problems = { profile: fields['params.profile'], hostname: fields['params.hostname'], config: fields.machineConfig ?? network };
    const first = FIELDS.find((field) => found[field]);
    if (!first) return false;
    showAt(first, () => {
      setProblems(found);
      // only this one asks the person about the network in the file
      if (network) setNetwork((n) => n ?? false);
      also?.();
    });
    return true;
  };

  const runCheck = () => {
    if (!profile) return;
    forget();
    check.mutate(request(profile), {
      onSuccess: (answer) => {
        check.reset();
        setFacts(answer.machineConfig);
        setPage('confirm');
      },
      onError: (err) => {
        if (!showProblems(err)) showAt('refused', () => setRefused({ text: errorMessage(err), again: err instanceof ApiError && err.status === 409 }));
      },
    });
  };

  const install = () => {
    if (!profile || typed !== host.name) return;
    setRefused(null);
    forget();
    send.mutate(
      { confirm: host.name, ...request(profile) },
      {
        onSuccess: () => {
          send.reset();
          toast.success('Install requested', `${title}: the operation runs in the background.`);
          onClose();
        },
        onError: (err) => {
          if (!(err instanceof ApiError)) return;
          if (err.status === 409) showAt('refused', () => setRefused({ text: errorMessage(err), again: true }));
          // what is wrong with the file is said where it is given; the rest stands here
          const fields = installProblems(err);
          if (!fields.machineConfig && !fields['params.networkFromConfig']) return;
          send.reset();
          showProblems(err, () => {
            setNeedsFile(refKey(profile));
            setTyped('');
            setPage('system');
          });
        },
      },
    );
  };

  return (
    <Dialog
      open
      size="lg"
      onClose={onClose}
      busy={send.isPending || stepState?.busy}
      title={
        page === 'confirm' ? (
          <>
            Install <bdi>{system}</bdi> on <bdi>{title}</bdi>
          </>
        ) : (
          <>
            Install an operating system on <bdi>{title}</bdi>
          </>
        )
      }
    >
      <div className="space-y-4 text-sm" data-testid="install-dialog" data-page={page}>
        {refused && (
          <div
            id={`${id}-refused`}
            role="alert"
            tabIndex={-1}
            className="rounded-md bg-rose-50 px-3 py-2 text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
            data-testid="install-refused"
          >
            <p className="flex items-start gap-2 break-words">
              <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
              <span className="min-w-0">{refused.text}</span>
            </p>
            {refused.again && (
              <Button size="sm" className="mt-2" onClick={lookAgain}>
                Look again
              </Button>
            )}
          </div>
        )}
        {page === 'disks' && (
          <DisksPage
            host={host}
            answer={answer}
            loading={known && query.isPending}
            error={query.isError ? errorMessage(query.error) : null}
            editing={editing}
            step={step}
            stepState={stepState}
            onRefused={(text) => setRefused(text === null ? null : { text, again: true })}
            onEdit={setEditing}
            onClose={onClose}
            onNext={(decision) => {
              setRefused(null);
              setChosen(decision);
              setPage('system');
            }}
            onSave={() => submit.current?.()}
          />
        )}
        {page === 'system' && (
          <SystemPage
            id={id}
            host={host}
            profile={profile}
            onProfile={(p) => {
              forget();
              setProfile(p);
            }}
            hostname={hostname}
            onHostname={(name) => {
              forget();
              setHostname(name);
            }}
            keeps={keeps}
            problems={problems}
            file={
              takesFile && (
                <MachineConfigField
                  id={`${id}-config`}
                  value={config}
                  onChange={(text) => {
                    forget();
                    setNetwork(null);
                    setConfig(text);
                  }}
                  network={network}
                  onNetwork={(right) => {
                    forget();
                    setNetwork(right);
                  }}
                  problem={problems.config}
                  onProblem={(text) => {
                    forget();
                    setProblems({ config: text });
                  }}
                />
              )
            }
            busy={check.isPending}
            onBack={() => {
              forget();
              setPage('disks');
            }}
            onNext={() => {
              setRefused(null);
              if (!takesFile) {
                setFacts(null);
                setPage('confirm');
              } else if (config.trim() === '') showAt('config', () => setProblems({ config: 'is required' }));
              else runCheck();
            }}
          />
        )}
        {page === 'confirm' && profile && (
          <ConfirmPage
            host={host}
            answer={answer}
            chosen={chosen}
            system={system}
            facts={facts}
            typed={typed}
            onTyped={setTyped}
            busy={send.isPending}
            error={send.error && !refused ? errorMessage(send.error) : null}
            onBack={() => {
              // the name confirms what the page says: a new page, a new confirmation
              setTyped('');
              forget();
              setPage('system');
            }}
            onLookAgain={lookAgain}
            onInstall={install}
          />
        )}
      </div>
    </Dialog>
  );
}

/** The buttons at the bottom of a page. */
function Footer({ children }: { children: ReactNode }) {
  return <div className="-mx-5 -mb-4 flex flex-wrap items-center justify-end gap-2 border-t border-border bg-surface-2/60 px-5 py-3">{children}</div>;
}

/** Whether a decision can be installed with as it is: it can be read, nothing changed since, it did not run out, and it is no rule's for a server elsewhere. */
function holds(answer: HostDisks | null, host: HostDetail): answer is HostDisks & { decision: DiskDecision } {
  const d = answer?.decision;
  const reason = answer?.condition?.reason ?? '';
  return !!d && !d.problem && reason !== 'Changed' && reason !== 'RunOut' && !ruleElsewhere(d, host);
}

/**
 * What happens to the disks: the decision with Change…, the choice where
 * there is none or it no longer holds, and for disks that look empty
 * nothing to decide.
 */
function DisksPage({
  host,
  answer,
  loading,
  error,
  editing,
  step,
  stepState,
  onRefused,
  onEdit,
  onClose,
  onNext,
  onSave,
}: {
  host: HostDetail;
  answer: HostDisks | null;
  loading: boolean;
  error: string | null;
  editing: boolean;
  step: InstallStep;
  stepState: { ready: boolean; busy: boolean } | null;
  onRefused: (text: string | null) => void;
  onEdit: (editing: boolean) => void;
  onClose: () => void;
  onNext: (decision: DiskDecision | null) => void;
  onSave: () => void;
}) {
  const decision = answer?.decision ?? null;
  const blank = answer?.survey?.word === 'blank' && decision === null;
  const kept = holds(answer, host);
  if (loading) {
    return (
      <>
        <Skeleton className="h-24" />
        <Footer>
          <Button onClick={onClose}>Cancel</Button>
        </Footer>
      </>
    );
  }
  if (error) {
    return (
      <>
        <p role="alert" className="text-rose-600 dark:text-rose-400">
          Could not read what is on its disks: {error}
        </p>
        <Footer>
          <Button onClick={onClose}>Cancel</Button>
        </Footer>
      </>
    );
  }
  if (kept && !editing) {
    const d = answer.decision;
    return (
      <>
        <div className="space-y-1" data-testid="install-decision">
          <p className="font-medium" data-testid="decision-line">
            {decisionLine(d)}
          </p>
          {d.note && (
            <p className="break-words text-muted">
              <bdi>{d.note}</bdi>
            </p>
          )}
        </div>
        {(d.gone.length > 0 || d.stays.length > 0) && <DecisionColumns decision={d} />}
        <Button size="sm" onClick={() => onEdit(true)}>
          Change…
        </Button>
        <Footer>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" onClick={() => onNext(d)}>
            Next
          </Button>
        </Footer>
      </>
    );
  }
  if (blank && !editing) {
    return (
      <>
        <div className="space-y-1" data-testid="install-blank">
          <p className="font-medium">Its disks look empty.</p>
          <p className="text-muted">There is nothing to decide. In the rescue system meshi checks once more that they are, before it writes anything.</p>
        </div>
        <Button size="sm" variant="ghost" onClick={() => onEdit(true)}>
          Decide anyway
        </Button>
        <Footer>
          <Button onClick={onClose}>Cancel</Button>
          <Button variant="primary" onClick={() => onNext(null)}>
            Next
          </Button>
        </Footer>
      </>
    );
  }
  return (
    <>
      {decision && !editing && <NoLongerHolds host={host} answer={answer as HostDisks} decision={decision} />}
      <DecideForInstall host={host} answer={answer} step={step} editing onRefused={onRefused} />
      <Footer>
        {(kept || blank) && (
          <Button variant="ghost" className="mr-auto" onClick={() => onEdit(false)} disabled={stepState?.busy}>
            {kept ? 'Keep the decision as it is' : 'Back'}
          </Button>
        )}
        <Button onClick={onClose} disabled={stepState?.busy}>
          Cancel
        </Button>
        <Button variant="primary" onClick={onSave} disabled={!stepState?.ready} loading={stepState?.busy}>
          Next
        </Button>
      </Footer>
    </>
  );
}

/** Why a decision cannot be installed with: what changed since, that it ran out, that it cannot be read, or that it is the rule's. */
function NoLongerHolds({ host, answer, decision: d }: { host: HostDetail; answer: HostDisks; decision: DiskDecision }) {
  const reason = answer.condition?.reason ?? '';
  const difference = answer.lastCheck?.differences[0];
  return (
    <div className="rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200" data-testid="install-decide-again">
      <p className="flex items-start gap-2">
        <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
        <span className="min-w-0 break-words">
          {d.problem ? (
            <>The decision cannot be read: {d.problem}. Look at it and decide again.</>
          ) : reason === 'RunOut' ? (
            'The decision is older than 30 days: look at the disks again, and decide again.'
          ) : reason !== 'Changed' && ruleElsewhere(d, host) ? (
            "The account's rule for new servers decided. That holds for an install only while the server waits in the rescue system: look at its disks and decide yourself."
          ) : isUsed(answer.condition) ? (
            <>{USED_DECISION} Look at it and decide again.</>
          ) : (
            <>
              Something changed since {holderText(d.by)} decided:{' '}
              {difference ? <bdi>{whatChanged(difference)}</bdi> : 'a look found what the decision does not cover'}. Look at it and decide again.
            </>
          )}
        </span>
      </p>
    </div>
  );
}

/** The system to install and the new system's host name; keeps where it takes the old one's place and the data stays. */
function SystemPage({
  id,
  host,
  profile,
  onProfile,
  hostname,
  onHostname,
  keeps,
  problems,
  file,
  busy,
  onBack,
  onNext,
}: {
  /** What the ids of its fields begin with. */
  id: string;
  host: HostDetail;
  profile: ProfileRef | null;
  onProfile: (p: ProfileRef) => void;
  hostname: string;
  onHostname: (name: string) => void;
  keeps: boolean;
  problems: Problems;
  /** The field of the machine configuration, for a system that needs one. */
  file: ReactNode;
  /** meshi checks what stands here. */
  busy: boolean;
  onBack: () => void;
  onNext: () => void;
}) {
  const [tried, setTried] = useState(false);
  const problem = checkHostname(hostname);
  const shown = (tried || hostname !== '' ? problem : null) ?? problems.hostname;
  // A profile filled in from an earlier installation may be one that cannot be installed now.
  const picked = useProfile(host.namespace, profile);
  const unfit = keeps && picked ? picked.keepReason : '';
  const usable = !!picked && picked.installable !== false && !('problem' in picked && picked.problem) && !unfit;
  return (
    <form
      noValidate
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        setTried(true);
        if (usable && problem === null && !busy) onNext();
      }}
    >
      <ProfilePicker namespace={host.namespace} arch={host.arch || host.hardware?.arch || ''} value={profile} onChange={onProfile} keeps={keeps} />
      {profile && picked && (!usable || problems.profile) && (
        <p id={`${id}-profile`} role="alert" tabIndex={-1} className="text-rose-600 dark:text-rose-400" data-testid="install-profile-problem">
          <bdi className="font-mono">{profile.profile}</bdi> cannot be installed:{' '}
          {usable ? problems.profile : picked.reason || ('problem' in picked ? picked.problem : '') || unfit}
        </p>
      )}
      <Field
        id={`${id}-hostname`}
        label="Host name of the new system"
        help="Labels of a-z, 0-9 and “-”, joined by dots. With a domain, the server's reverse DNS can be pointed at it afterwards."
        error={shown}
      >
        <Input
          mono
          value={hostname}
          onChange={(e) => onHostname(e.target.value.trim())}
          autoComplete="off"
          spellCheck={false}
          {...fieldAria(`${id}-hostname`, shown, true)}
        />
      </Field>
      {file}
      <Footer>
        <Button className="mr-auto" variant="ghost" onClick={onBack}>
          Back
        </Button>
        <Button type="submit" variant="primary" disabled={!usable || problem !== null} loading={busy}>
          {busy ? 'Checking…' : 'Next'}
        </Button>
      </Footer>
    </form>
  );
}

/** The largest file that the dialog reads: with JSON's escapes it has to fit into a request of 1 MiB. */
const MAX_CONFIG = 900 * 1024;

/**
 * The machine configuration of Talos, typed, pasted or read from a file, and
 * once meshi asked for it whether the network in it is right.
 */
function MachineConfigField({
  id,
  value,
  onChange,
  network,
  onNetwork,
  problem,
  onProblem,
}: {
  id: string;
  value: string;
  onChange: (text: string) => void;
  network: boolean | null;
  onNetwork: (right: boolean) => void;
  problem: string | undefined;
  onProblem: (text: string) => void;
}) {
  const input = useRef<HTMLInputElement>(null);
  const chosen = useRef<File>(null);
  const read = async (file: File) => {
    chosen.current = file;
    if (file.size > MAX_CONFIG) {
      onProblem('This file has more than 900 KiB: a machine configuration has a few.');
      return;
    }
    const text = await file.text().catch(() => null);
    // A slow one, such as from a network drive, comes too late once another was
    // chosen, or once the last page says what the file in the field is.
    if (chosen.current !== file || !input.current) return;
    if (text === null) onProblem('This file cannot be read.');
    else onChange(text);
  };
  return (
    <div className="space-y-2">
      <Field id={id} label="Machine configuration" help="The file for this machine, with the cluster's secrets. meshi deletes it when the installation ends." error={problem}>
        <Textarea mono rows={6} value={value} onChange={(e) => onChange(e.target.value)} autoComplete="off" spellCheck={false} {...fieldAria(id, problem, true)} />
        <Button size="sm" className="self-start" onClick={() => input.current?.click()}>
          Choose a file…
        </Button>
      </Field>
      <input
        ref={input}
        type="file"
        accept=".yaml,.yml"
        hidden
        data-testid="machine-config-file"
        onChange={(e) => {
          const file = e.target.files?.[0];
          // the same file, changed meanwhile, can be chosen again
          e.target.value = '';
          if (file) void read(file);
        }}
      />
      {network !== null && (
        <label className="flex cursor-pointer items-start gap-2">
          <Checkbox checked={network} onChange={(e) => onNetwork(e.target.checked)} className="mt-0.5" />
          <span>The network in this file is right as it is</span>
        </label>
      )}
    </div>
  );
}

/**
 * What is gone and what stays, what happens now, or why that cannot be, and the
 * host's name typed. It notices when the decision changed while the dialog was open,
 * and then installs nothing until somebody looks again.
 */
function ConfirmPage({
  host,
  answer,
  chosen,
  system,
  facts,
  typed,
  onTyped,
  busy,
  error,
  onBack,
  onLookAgain,
  onInstall,
}: {
  host: HostDetail;
  answer: HostDisks | null;
  chosen: DiskDecision | null;
  system: string;
  /** What the machine configuration says of its machine, for Talos. */
  facts: MachineConfigFacts | null;
  typed: string;
  onTyped: (t: string) => void;
  busy: boolean;
  error: string | null;
  onBack: () => void;
  onLookAgain: () => void;
  onInstall: () => void;
}) {
  const id = useId();
  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  const changed = changedMeanwhile(answer, chosen);
  const keeps = chosen?.way === 'keep';
  const inRescue = stillInRescue(host);
  // an install goes on in the rescue system where the server waits, unless that
  // lets only an older key of the account in; one that keeps the data where the
  // old system is known to have shut down before
  const letsIn = !mayLetOldKeyIn(host, account);
  const why = keeps && inRescue ? whyNotKept(answer?.condition?.message) : '';
  const fromThere = letsIn && (keeps ? keepsThere(host) && why === '' : waitsInRescue(host));
  const cannotStart = keeps && inRescue && !fromThere;
  // nobody knows whether it is in the rescue system: an install that keeps the
  // data asks the server first, and goes on with the system on its disks only
  const unknown = rescueUnknown(host);
  const stays = inRescue || (unknown && !keeps);
  const ok = typed === host.name && !changed && !cannotStart;
  // after an install that wrote, a check that stops this one brings no old system back;
  // nor does it on a server that is in the rescue system, or may be
  const before = writtenBefore(host, '', answer?.written);
  const taken = takesOwnMove(host, 'install');
  return (
    <form
      noValidate
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        if (ok && !busy) onInstall();
      }}
    >
      <GoneStays chosen={chosen} survey={answer?.survey ?? null} />
      {cannotStart && (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
          data-testid="install-waits"
        >
          <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>{cannotStartText(why || whyNotThere(host), letsIn)}</span>
        </p>
      )}
      {!cannotStart && (
        <div className="space-y-1.5" data-testid="install-steps">
          <h3 className="font-medium">What happens now</h3>
          <ol className="list-decimal space-y-1 pl-5">
            <li>
              {fromThere
                ? `meshi looks at the disks again, in the rescue system where the server waits${keeps ? ', and whether something there uses them' : ''}.`
                : 'meshi looks at the disks again.'}
            </li>
            {fromThere ? (
              <li>
                The install goes on from there: the server is not restarted before ump&apos;s rescue system runs.
                {keeps && ' Its old system was shut down before the server was moved there.'}
              </li>
            ) : keeps ? (
              <KeepShutdown before={before} />
            ) : (
              <li>{inRescue ? 'The server restarts into a fresh rescue system.' : 'The server restarts into a rescue system. What runs on it stops.'}</li>
            )}
            <li>
              {chosen?.allow === 'anything'
                ? 'There nothing on the disks stops it: whatever is on them is lost, and nobody will have seen it.'
                : before
                  ? 'There it is checked once more. An earlier install wrote to the disks already: if anything else would be lost, nothing more is written, and the server stays in the rescue system.'
                  : chosen
                    ? `There it is checked once more${keeps ? ', and so is what the installer says it would write' : ''}. If anything else would be lost, nothing is written and ${stays ? 'the server stays in the rescue system' : 'the old system starts again'}.`
                    : `There it is checked once more. If its disks are not empty after all, nothing is written and the server ${stays ? 'stays in the rescue system' : 'starts as before'}.`}
            </li>
            <li>
              <bdi>{system}</bdi> is installed{keeps && (chosen.keepRoot ? " beside the old system's files" : " in the old root's place")}
              {facts && <MachineText facts={facts} />}, and the server starts it.
              {keeps && ' What stays is mounted where the old system had it.'}
              {facts && erasesOthers(chosen, answer?.survey ?? null) && <p>Its other disks are erased.</p>}
              {facts?.volumes && answer?.survey?.disks.length !== 1 && (
                <p>The file gives Talos volumes of its own: when it starts, it may take space on the other disks, also on one that stays.</p>
              )}
            </li>
          </ol>
          <p>Afterwards the server is held until someone releases it.</p>
          {fromThere && (
            <p className="text-muted" data-testid="install-from-there">
              {keeps
                ? "If the server's own system runs again, meshi shuts it down first, as on any server that runs, and what runs on it stops. If something uses the disks in the rescue system, if nothing answers there for 2 minutes, or if anything else is not as it was, the install ends, and restarts nothing."
                : chosen && decidedByRule(chosen)
                  ? "If nothing answers there for 2 minutes, or the rescue system does not let meshi in, the server restarts into a fresh one. If the server's own system runs again, or one that nobody knows, the install ends and restarts nothing: the account's rule for new servers decided for the server as it waits there."
                  : "If nothing answers there for 2 minutes, or the server's own system runs again, or the rescue system does not let meshi in, the server restarts into a fresh one. If a system runs there that nobody knows, the install ends and restarts nothing."}
            </p>
          )}
          <p className="text-muted">
            {fromThere ? (keeps ? 'For a restart meshi' : 'For a fresh one meshi') : 'meshi'} registers the account&apos;s key at the ISP if it is not there, and replaces a
            rescue system someone else armed.
          </p>
          {keeps ? (
            <p className="font-medium" data-testid="install-keeps">
              {fromThere ? 'Keeping data is no backup.' : 'Stop your databases first: the shutdown ends them, ready or not. Keeping data is no backup.'}
            </p>
          ) : (
            chosen && !inRescue && <p className="font-medium">Stop your databases first: the restart ends them, ready or not.</p>
          )}
        </div>
      )}
      {taken && (
        <p className="font-medium" data-testid="takes-return">
          {taken}
        </p>
      )}
      {unknown && (
        <p className="font-medium" data-testid="install-may-wait">
          {keeps
            ? 'The server may be in the rescue system. If it is, the install ends before anything restarts, for nobody knows how its old system ended: start the server from its disks then, and install again.'
            : 'The server may be in the rescue system. If the install fails, or somebody cancels it, meshi does not start the server from its disks.'}
        </p>
      )}
      {changed && (
        <div role="alert" className="rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200" data-testid="install-changed">
          <p className="flex items-start gap-2">
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>{changed}</span>
          </p>
          <Button size="sm" className="mt-2" onClick={onLookAgain}>
            Look again
          </Button>
        </div>
      )}
      <div className="space-y-1.5">
        <label htmlFor={`${id}-confirm`} className="block text-xs text-muted">
          Type <span className="font-mono font-semibold text-fg select-all">{host.name}</span> to confirm
        </label>
        <Input
          id={`${id}-confirm`}
          mono
          autoComplete="off"
          spellCheck={false}
          value={typed}
          onChange={(e) => onTyped(e.target.value)}
          aria-label={`Type ${host.name} to confirm`}
        />
      </div>
      {error && (
        <p role="alert" className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs break-words text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">{error}</span>
        </p>
      )}
      <Footer>
        <Button className="mr-auto" variant="ghost" onClick={onBack} disabled={busy}>
          Back
        </Button>
        <Button type="submit" variant="danger" disabled={!ok} loading={busy}>
          {installLabel(chosen)}
        </Button>
      </Footer>
    </form>
  );
}

/** Where Talos goes, and what the machine becomes in which cluster: what the file names is in a <bdi> each. */
function MachineText({ facts }: { facts: MachineConfigFacts }) {
  const { type, cluster, endpoint } = facts;
  return (
    <span className="wrap-anywhere">
      {' '}
      on one disk, as a {type === 'controlplane' ? 'control plane' : 'worker'}
      {(cluster || endpoint) && ' of the cluster'}
      {cluster && (
        <>
          {' '}
          "<bdi>{cluster}</bdi>"
        </>
      )}
      {endpoint && (
        <>
          {' '}
          at <bdi>{endpoint}</bdi>
        </>
      )}
    </span>
  );
}

/** Why an install that keeps the data cannot start in the rescue system that the server is in, and what to do, as the API refuses it. */
function cannotStartText(why: string, letsIn: boolean): string {
  const cannot = 'The server is in the rescue system, and an install that keeps its data cannot start there: ';
  return why || letsIn ? `${cannot}${why}.` : `${cannot}that may let only an older key of the account in. Make it ready again, then install.`;
}

/**
 * How a server whose data is kept comes into the rescue system: its system
 * is shut down first, for the volumes that stay are in use while it runs.
 * After an install that failed while it wrote (before) there is no system
 * left to shut down.
 */
function KeepShutdown({ before }: { before: boolean }) {
  if (before) {
    return (
      <li>
        The install goes on in the rescue system where the server waits. If something else runs there by now, that is shut down first; where it cannot be, nothing more is
        written.
      </li>
    );
  }
  return (
    <>
      <li>The system on the server is shut down, and what runs on it stops. If it is not down after 5 minutes, it is not reset, and nothing is written.</li>
      <li>The server restarts into a rescue system.</li>
    </>
  );
}

/** What a decision taken without a look may lose, by what it allows: nobody saw what that is. */
const BLIND_GONE: Partial<Record<DecisionAllow, string>> = {
  anything: 'whatever is on its disks: nobody looked at them',
  ifOldSystem: 'an old system, if that is all there is: nobody looked',
  ifBlank: 'nothing: the disks must be blank',
};

/** The decision's loss and what it keeps, in two lines; the look names the systems. */
function GoneStays({ chosen, survey }: { chosen: DiskDecision | null; survey: DiskSurvey | null }) {
  if (!chosen) {
    return (
      <p data-testid="install-gone">
        <span className="mr-2 text-[11px] font-semibold tracking-wide text-muted uppercase">Gone</span>
        nothing anybody saw: its disks look empty
      </p>
    );
  }
  const blind = chosen.allow ? BLIND_GONE[chosen.allow] : undefined;
  const { data, systems } = goneSummary(chosen.gone, survey);
  const keeps = chosen.way === 'keep';
  // the old root's files stay in a folder: only its boot partition goes
  const aside = keeps && chosen.keepRoot;
  const folders = keeps ? chosen.gone.flatMap((i) => i.folders) : [];
  const stays = staysNames(keeps ? chosen.stays.filter((i) => showsStaying(i) && i.at !== '/') : chosen.stays);
  const names = systems.map((s, i) => (
    <span key={s}>
      {i > 0 ? ', ' : ''}“<bdi>{s}</bdi>”
    </span>
  ));
  return (
    <div className="grid gap-2 sm:grid-cols-2">
      <p data-testid="install-gone">
        <span className="mr-2 text-[11px] font-semibold tracking-wide text-rose-700 uppercase dark:text-rose-300">Gone</span>
        {blind ? (
          blind
        ) : aside && chosen.gone.length > 0 && chosen.gone.every((i) => i.role === 'boot') ? (
          "the old system's boot partition"
        ) : data || names.length > 0 ? (
          <>
            {data}
            {data && names.length > 0 ? ', and ' : ''}
            {names}
            {folders.map((f, i) => (
              <span key={f}>
                {i > 0 ? ', ' : ', with '}
                <bdi className="font-mono">{f}</bdi>
              </span>
            ))}
          </>
        ) : aside ? (
          'nothing'
        ) : (
          'nothing anybody saw'
        )}
      </p>
      <p data-testid="install-stays">
        <span className="mr-2 text-[11px] font-semibold tracking-wide text-muted uppercase">Stays</span>
        {stays.length === 0
          ? !aside && 'nothing'
          : stays.map((s, i) => (
              <span key={i}>
                {i > 0 ? ', ' : ''}“<bdi>{s}</bdi>”
              </span>
            ))}
        {aside && `${stays.length > 0 ? ', and ' : ''}the old system's files, in /old-root-DATE`}
      </p>
    </div>
  );
}
