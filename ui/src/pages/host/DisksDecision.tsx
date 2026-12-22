// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { CircleAlert, Hand, TriangleAlert } from 'lucide-react';
import { createContext, useContext, useEffect, useId, useMemo, useRef, useState, type RefObject, type ReactNode } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useDiskDecision, useHostDisks, useKeepPlan } from '../../api/queries';
import { useApi } from '../../auth/auth-context';
import type { DiskDecision, DiskItem, DiskPlan, DiskPlanRequest, DiskSurvey, DiskUse, DiskWish, DiskWishKeep, HostDetail, HostDisks, SurveyDisk } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input } from '../../components/ui/form';
import { Panel } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import {
  BLIND_ALLOW,
  decisionLine,
  disksOfThing,
  eraseAllLine,
  fixedDisk,
  groupDisks,
  isGroupProblem,
  isUsed,
  preselected,
  preselectedUses,
  providerVolume,
  USE_LABEL,
  USED_DECISION,
  whatChanged,
  wishOf,
  type Choice,
} from '../../lib/decision';
import { diskKindLabel, diskSerial, disksVersion } from '../../lib/disks';
import { formatDiskSize } from '../../lib/format';
import { holderText } from '../../lib/hold';
import { hostTitle } from '../../lib/host';
import { asksWhichSystem, KEEP_ALL, keepImpossible, keepPreselected } from '../../lib/keep';
import { providerInfo } from '../../lib/providers';
import { cn } from '../../lib/util';
import { HoldDialog } from './HoldPanels';
import { KeepColumns } from './KeepColumns';
import { KeepHelp, KeepProblems, KeepRootChoice, WhichSystem } from './KeepData';

/**
 * Says that a save or a take back was refused because the decision or the
 * look changed meanwhile (409). The panel keeps the text: the view it came
 * from may be gone with the fresh answer, as when someone else decided.
 */
const RefusedContext = createContext<(text: string | null) => void>(() => {});

/**
 * The choice inside the install dialog (InstallDialog.tsx), where nobody
 * has to know that deciding and installing are two steps: the dialog's
 * Next saves the decision, for the installation that follows. Leaving
 * the server alone is no choice there, and neither is letting others use
 * it: the decision is for this installation.
 */
export interface InstallStep {
  /** Whether the decision shown can be saved now, and whether it is saving; null when nothing is shown to save. */
  report: (state: { ready: boolean; busy: boolean } | null) => void;
  /** Saves the decision shown: what Next calls. */
  submit: RefObject<(() => void) | null>;
  /** The decision is saved: what GET …/disks says now. */
  saved: (answer: HostDisks) => void;
}

const InstallStepContext = createContext<InstallStep | null>(null);

/**
 * The choice of what happens to the disks in the install dialog: the
 * panel's (Deciding), with the dialog's Next (step) in place of Save, and
 * 409s shown where the dialog says (onRefused). editing chooses afresh
 * over a decision.
 */
export function DecideForInstall({
  host,
  answer,
  step,
  editing,
  onRefused,
}: {
  host: HostDetail;
  answer: HostDisks | null;
  step: InstallStep;
  editing: boolean;
  onRefused: (text: string | null) => void;
}) {
  return (
    <RefusedContext.Provider value={onRefused}>
      <InstallStepContext.Provider value={step}>
        <Deciding host={host} answer={answer} canInstall canHold={false} editing={editing} onDone={() => {}} />
      </InstallStepContext.Provider>
    </RefusedContext.Provider>
  );
}

/** Refusals of a 409 go to the panel; others stay where they happened. */
function useRefusals(error: unknown) {
  const setRefused = useContext(RefusedContext);
  const conflict = error instanceof ApiError && error.status === 409;
  return {
    setRefused,
    conflict,
    onError: (err: unknown) => {
      if (err instanceof ApiError && err.status === 409) setRefused(errorMessage(err));
    },
  };
}

/**
 * What happens to the server's disks: a person decides from what the last
 * look found, and the API makes the decision from it, as ump words it.
 * Deciding needs hosts.install (canInstall), taking a decision back
 * hosts.update (canUpdate), leaving the server alone hosts.operate and
 * hosts.update (canHold). A decision starts nothing.
 *
 * Everything the server named is text in a <bdi> of its own.
 */
export function DisksDecision({ host, canInstall, canUpdate, canHold }: { host: HostDetail; canInstall: boolean; canUpdate: boolean; canHold: boolean }) {
  const query = useHostDisks(host.namespace, host.name, disksVersion(host));
  const [editing, setEditing] = useState(false);
  const [refused, setRefused] = useState<string | null>(null);
  const answer = query.data ?? null;
  const decision = answer?.decision ?? null;
  const leftAlone = host.hold !== null && host.hold.reason !== 'Install';
  return (
    <Panel title="What happens to its disks" data-testid="disks-decision">
      <RefusedContext.Provider value={setRefused}>
        <div className="space-y-4 text-sm">
          {query.isError && (
            <p role="alert" className="text-rose-600 dark:text-rose-400">
              Could not read the decision about the disks: {errorMessage(query.error)}
            </p>
          )}
          {refused && (
            <p role="alert" className="break-words text-rose-600 dark:text-rose-400" data-testid="decision-error">
              {refused}
            </p>
          )}
          {decision && !editing && (
            <Decided
              host={host}
              answer={answer as HostDisks}
              decision={decision}
              canInstall={canInstall && !leftAlone}
              canUpdate={canUpdate}
              onChange={() => {
                setRefused(null);
                setEditing(true);
              }}
            />
          )}
          {leftAlone && !decision && (
            <p className="flex items-start gap-2 text-muted" data-testid="decision-left-alone">
              <Hand className="mt-0.5 size-3.5 shrink-0" aria-hidden />
              It is left alone: nothing is decided about its disks until someone releases it.
            </p>
          )}
          {!leftAlone && (!decision || editing) && (host.disks !== null ? answer !== null : true) && (
            <Deciding host={host} answer={answer} canInstall={canInstall} canHold={canHold} onDone={() => setEditing(false)} editing={editing} />
          )}
          {!canInstall && <p className="text-xs text-muted" data-testid="decision-read-only">Deciding needs the right to install.</p>}
        </div>
      </RefusedContext.Provider>
    </Panel>
  );
}

/** A saved decision, what it loses and keeps, and whether it still holds. */
function Decided({
  host,
  answer,
  decision: d,
  canInstall,
  canUpdate,
  onChange,
}: {
  host: HostDetail;
  answer: HostDisks;
  decision: DiskDecision;
  canInstall: boolean;
  canUpdate: boolean;
  onChange: () => void;
}) {
  const toast = useToast();
  const remove = useDiskDecision();
  const refusals = useRefusals(remove.error);
  const reason = answer.condition?.reason ?? '';
  const who = holderText(d.by);
  const changed = reason === 'Changed';
  const difference = answer.lastCheck?.differences[0];
  return (
    <div className="space-y-3">
      <div className="space-y-1">
        <p className="font-medium" data-testid="decision-line">
          {decisionLine(d)}
        </p>
        {d.free && <p data-testid="decision-free">Others may use this server without asking again.</p>}
        {reason === 'KeepsData' && <p data-testid="decision-keeps">It can be installed, and no cluster claims it: its data is to be kept.</p>}
        {d.note && (
          <p className="break-words text-muted">
            <bdi>{d.note}</bdi>
          </p>
        )}
        <p className="text-xs text-muted">It starts nothing.</p>
      </div>
      {changed && (
        <div className="rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200" data-testid="decision-changed">
          <p className="flex items-start gap-2">
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>
              {isUsed(answer.condition) ? (
                USED_DECISION
              ) : (
                <>Something changed since {who} decided: {difference ? <bdi>{whatChanged(difference)}</bdi> : 'a look found what the decision does not cover'}</>
              )}
            </span>
          </p>
          {canInstall && (
            <Button size="sm" className="mt-2" onClick={onChange}>
              Look at it and decide again
            </Button>
          )}
        </div>
      )}
      {reason === 'RunOut' && (
        <div className="rounded-md bg-amber-50 px-3 py-2 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200" data-testid="decision-run-out">
          The decision is older than 30 days: look at the disks again, and decide again.
        </div>
      )}
      {d.problem && (
        <p className="text-rose-700 dark:text-rose-300" data-testid="decision-problem">
          The decision cannot be read: {d.problem}. Decide again.
        </p>
      )}
      {(d.gone.length > 0 || d.stays.length > 0) && <DecisionColumns decision={d} />}
      {remove.error && !refusals.conflict && (
        <p role="alert" className="text-rose-600 dark:text-rose-400">
          {errorMessage(remove.error)}
        </p>
      )}
      {(canInstall || canUpdate) && (
        <div className="flex flex-wrap gap-2">
          {canInstall && !changed && (
            <Button size="sm" onClick={onChange}>
              Change…
            </Button>
          )}
          {canUpdate && (
            <Button
              size="sm"
              variant="ghost"
              loading={remove.isPending}
              onClick={() =>
                remove.mutate(
                  { host, decision: null, resourceVersion: answer.resourceVersion },
                  {
                    onSuccess: () => {
                      refusals.setRefused(null);
                      toast.success('Decision taken back', `${hostTitle(host)}: nobody decided about its disks now.`);
                    },
                    onError: refusals.onError,
                  },
                )
              }
            >
              Take back
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

/** What a saved decision loses and keeps: with the way keep also where the new system has it. */
export function DecisionColumns({ decision: d }: { decision: DiskDecision }) {
  return d.way === 'keep' ? <KeepColumns gone={d.gone} stays={d.stays} keepRoot={d.keepRoot} /> : <GoneAndStays gone={d.gone} stays={d.stays} />;
}

/**
 * A plan asked for 300 ms after the last change, one request at a time:
 * the latest wish waits for the request under way. A plan belongs to the
 * copy of what is kept that it was made from (version, its
 * resourceVersion): a new look, or anything else that changes the copy,
 * asks for it again.
 */
function usePlan(host: HostDetail, request: DiskPlanRequest | null, version: string): Planned {
  const api = useApi();
  const key = request ? JSON.stringify({ request, version }) : null;
  const [got, setGot] = useState<{ key: string; plan: DiskPlan } | null>(null);
  const [error, setError] = useState<{ key: string; text: string } | null>(null);
  const busy = useRef(false);
  const next = useRef<string | null>(null);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  useEffect(() => {
    if (key === null) return;
    const pump = () => {
      if (busy.current || next.current === null || !alive.current) return;
      const k = next.current;
      next.current = null;
      busy.current = true;
      api
        .planDisks(host.namespace, host.name, (JSON.parse(k) as { request: DiskPlanRequest }).request)
        .then((plan) => {
          if (!alive.current) return;
          setGot({ key: k, plan });
          setError(null);
        })
        .catch((err: unknown) => {
          if (alive.current) setError({ key: k, text: errorMessage(err) });
        })
        .finally(() => {
          busy.current = false;
          pump();
        });
    };
    const timer = setTimeout(() => {
      next.current = key;
      pump();
    }, 300);
    return () => clearTimeout(timer);
  }, [api, host.namespace, host.name, key]);
  const current = got !== null && got.key === key;
  // While the next plan is asked for, the last one stays, greyed and not
  // to be saved (stale), so that the columns do not jump.
  const of = got !== null ? (JSON.parse(got.key) as { request: DiskPlanRequest }).request.way : null;
  return { plan: key !== null ? (got?.plan ?? null) : null, way: of, stale: key !== null && !current, error: error && error.key === key ? error.text : null };
}

/** A plan, the way it is of, whether another one is on its way, and why that could not be asked for. */
interface Planned {
  plan: DiskPlan | null;
  way: DiskWish['way'] | null;
  stale: boolean;
  error: string | null;
}

/** The choices, the plan of the one chosen, and saving it. */
function Deciding({
  host,
  answer,
  canInstall,
  canHold,
  editing,
  onDone,
}: {
  host: HostDetail;
  answer: HostDisks | null;
  canInstall: boolean;
  canHold: boolean;
  editing: boolean;
  onDone: () => void;
}) {
  const survey = answer?.survey ?? null;
  const [anyway, setAnyway] = useState(false);
  const [blind, setBlind] = useState(false);
  if (!survey) {
    return (
      <div className="space-y-3">
        <p className="text-muted" data-testid="decision-not-looked">
          Nobody has seen what is on its disks{answer?.reason ? `: ${answer.reason}` : ''}. Look at them first, or decide without looking.
        </p>
        {blind ? (
          <BlindForm host={host} answer={answer} canInstall={canInstall} onDone={onDone} onCancel={() => setBlind(false)} />
        ) : (
          canInstall && (
            <Button size="sm" onClick={() => setBlind(true)}>
              Decide without looking…
            </Button>
          )
        )}
      </div>
    );
  }
  if (survey.word === 'blank' && !anyway && !editing) {
    return (
      <div className="flex flex-wrap items-center justify-between gap-2" data-testid="decision-blank">
        <p>Nothing to decide: its disks look empty.</p>
        {canInstall && (
          <Button size="sm" variant="ghost" onClick={() => setAnyway(true)}>
            Decide anyway
          </Button>
        )}
      </div>
    );
  }
  // a new look chooses afresh: what is preselected follows what it found
  return <Chooser key={survey.hash} host={host} answer={answer as HostDisks} survey={survey} canInstall={canInstall} canHold={canHold} onDone={onDone} editing={editing} />;
}

function Chooser({
  host,
  answer,
  survey,
  canInstall,
  canHold,
  editing,
  onDone,
}: {
  host: HostDetail;
  answer: HostDisks;
  survey: DiskSurvey;
  canInstall: boolean;
  canHold: boolean;
  editing: boolean;
  onDone: () => void;
}) {
  const id = useId();
  const step = useContext(InstallStepContext);
  // Whether the data can be kept is known only once the API said so: until
  // then nothing is chosen where there is data, unless the person does.
  const possible = useKeepPlan(host.namespace, host.name, answer.resourceVersion);
  const [picked, setChoice] = useState<Choice | null>(null);
  const choice = picked ?? (possible.data && keepPreselected(survey, possible.data) ? 'keep' : preselected(survey));
  const [keep, setKeep] = useState<DiskWishKeep>(KEEP_ALL);
  const [uses, setUses] = useState<Record<string, DiskUse>>(() => preselectedUses(survey));
  const [volumes, setVolumes] = useState<string[]>([]);
  const [free, setFree] = useState(false);
  const [holding, setHolding] = useState(false);
  // A person who changes something of what is preselected has chosen it.
  const changeKeep = (next: Partial<DiskWishKeep>) => {
    setChoice('keep');
    setKeep({ ...keep, ...next });
  };
  const wish = wishOf(choice, survey, uses, volumes, keep);
  // The plan that says whether the data can be kept is the plan of the wish as it starts.
  const asIs = choice === 'keep' && keep.root === '' && !keep.keepRoot && keep.format.length === 0;
  // A server whose data is kept is not for others.
  const others = choice !== 'keep' && free;
  const asked = usePlan(host, wish && !asIs ? { ...wish, free: others } : null, answer.resourceVersion);
  const first: Planned = {
    plan: possible.data ?? null,
    way: 'keep',
    stale: possible.isPlaceholderData,
    error: possible.error ? errorMessage(possible.error) : null,
  };
  // While the first plan of a change is asked for, the one before it stays, greyed.
  const { plan, stale, error } = asIs ? first : choice === 'keep' && asked.way !== 'keep' ? { ...asked, plan: first.plan, stale: true } : asked;
  const isp = providerInfo(host.provider).isp?.name ?? 'provider';
  const volumeDisks = survey.disks.filter(providerVolume);
  const fixed = survey.disks.filter(fixedDisk);
  return (
    <div className="space-y-4">
      <fieldset className="space-y-2" disabled={!canInstall}>
        <legend className="mb-1 font-medium">What should happen to it?</legend>
        <Radio
          name={`${id}-choice`}
          checked={choice === 'keep'}
          disabled={!possible.data || keepImpossible(possible.data) !== ''}
          onChange={() => setChoice('keep')}
          label="Keep the data, replace the system"
          help={<KeepHelp survey={survey} keep={keep} plan={possible.data ?? null} now={choice === 'keep' ? plan : null} error={first.error} />}
        />
        <Radio name={`${id}-choice`} checked={choice === 'disks'} onChange={() => setChoice('disks')} label="Choose disk by disk" />
        <Radio
          name={`${id}-choice`}
          checked={choice === 'erase'}
          onChange={() => setChoice('erase')}
          label="Erase everything and start over"
          help={eraseAllLine(survey)}
        />
        {!editing && !step && (
          <Radio
            name={`${id}-choice`}
            checked={choice === 'leave'}
            onChange={() => setChoice('leave')}
            label="Leave this server alone: it is in use"
            help="Nothing is installed on it, whatever else is asked, until someone releases it."
          />
        )}
      </fieldset>

      {choice === 'leave' && (
        <div className="space-y-2">
          {canHold ? (
            <Button size="sm" icon={<Hand className="size-3.5" />} onClick={() => setHolding(true)}>
              Leave it alone…
            </Button>
          ) : (
            <p className="text-xs text-muted">Leaving a server alone needs the permissions hosts.operate and hosts.update.</p>
          )}
          {holding && <HoldDialog host={host} onClose={() => setHolding(false)} />}
        </div>
      )}

      {choice === 'erase' && (volumeDisks.length > 0 || fixed.length > 0) && (
        <ul className="space-y-1" aria-label="Disks that stay unless you choose them">
          {volumeDisks.map((d) => (
            <li key={d.key}>
              <label className="flex items-start gap-2">
                <Checkbox
                  disabled={!canInstall}
                  checked={volumes.includes(d.key)}
                  onChange={(e) => setVolumes(e.target.checked ? [...volumes, d.key] : volumes.filter((k) => k !== d.key))}
                />
                <span>
                  <DiskName disk={d} />: a {isp} volume, left alone unless you tick it
                </span>
              </label>
            </li>
          ))}
          {fixed.map((d) => (
            <li key={d.key} className="text-muted">
              <DiskName disk={d} />: {d.kind === 'usb' ? 'a USB disk' : 'read only'}, it stays
            </li>
          ))}
        </ul>
      )}

      {choice === 'disks' && (
        <DiskByDisk survey={survey} uses={uses} plan={plan} canInstall={canInstall} onUses={(next) => setUses({ ...uses, ...next })} />
      )}

      {choice === 'keep' && possible.data && (asksWhichSystem(possible.data.problems) || keep.root !== '') && (
        <WhichSystem survey={survey} root={keep.root} canInstall={canInstall} onRoot={(root) => changeKeep({ root, format: [] })} />
      )}

      {wish && (
        <PlanView
          host={host}
          answer={answer}
          wish={wish}
          plan={plan}
          stale={stale}
          error={error}
          free={others}
          onFree={choice === 'keep' ? null : setFree}
          canInstall={canInstall}
          onDone={onDone}
          showProblems={choice !== 'disks'}
          keep={choice === 'keep' ? { survey, wish: keep, onChange: changeKeep } : undefined}
        />
      )}
      {editing && !step && (
        <Button size="sm" variant="ghost" onClick={onDone}>
          Keep the decision as it is
        </Button>
      )}
    </div>
  );
}

function Radio({
  name,
  checked,
  disabled = false,
  onChange,
  label,
  help,
}: {
  name: string;
  checked: boolean;
  disabled?: boolean;
  onChange: () => void;
  label: ReactNode;
  help?: ReactNode;
}) {
  return (
    <label className={cn('flex items-start gap-2', disabled ? 'cursor-not-allowed opacity-70' : 'cursor-pointer')}>
      <input type="radio" name={name} checked={checked} disabled={disabled} onChange={onChange} className="mt-1 size-3.5 accent-[var(--c-accent)]" />
      <span>
        {label}
        {help && <span className="block text-xs text-muted">{help}</span>}
      </span>
    </label>
  );
}

function DiskName({ disk }: { disk: SurveyDisk }) {
  const serial = diskSerial(disk);
  return (
    <span>
      <span className="font-medium">
        {diskKindLabel(disk.kind)} {formatDiskSize(disk.size)}
      </span>{' '}
      <bdi className="font-mono text-xs">{serial || disk.name}</bdi>
    </span>
  );
}

/** Each disk with its use, ump's problems at the disk and *Do that* where one click solves one. */
function DiskByDisk({
  survey,
  uses,
  plan,
  canInstall,
  onUses,
}: {
  survey: DiskSurvey;
  uses: Record<string, DiskUse>;
  plan: DiskPlan | null;
  canInstall: boolean;
  onUses: (uses: Record<string, DiskUse>) => void;
}) {
  const id = useId();
  const keys = new Set(survey.disks.map((d) => d.key));
  const general = (plan?.problems ?? []).filter((p) => !keys.has(p.key));
  return (
    <div className="space-y-3">
      <ul className="space-y-3" aria-label="Disk by disk">
        {survey.disks.map((d) => {
          const use = uses[d.key];
          const problems = (plan?.problems ?? []).filter((p) => p.key === d.key);
          return (
            <li key={d.key} className="rounded-md border border-border px-3 py-2" data-testid="decision-disk" data-key={d.key}>
              <DiskName disk={d} />
              {fixedDisk(d) ? (
                <p className="text-xs text-muted">{d.kind === 'usb' ? 'A USB disk' : 'Read only'}: it stays as it is.</p>
              ) : (
                <div role="radiogroup" aria-label={`Use of ${d.name}`} className="mt-1 flex flex-wrap gap-x-4 gap-y-1">
                  {(['system', 'leave', 'erase'] as const).map((u) => (
                    <label key={u} className="flex items-center gap-1.5">
                      <input
                        type="radio"
                        name={`${id}-${d.key}`}
                        disabled={!canInstall}
                        checked={use === u}
                        onChange={() => onUses({ [d.key]: u })}
                        className="size-3.5 accent-[var(--c-accent)]"
                      />
                      {USE_LABEL[u]}
                    </label>
                  ))}
                </div>
              )}
              {use === 'leave' && !fixedDisk(d) && <p className="mt-1 text-xs text-muted">It stays as it is, and the new system does not mount it.</p>}
              {problems.map((p, i) => {
                // A group split by the uses: one click gives this disk, and the group's others, the use the rest of the group has.
                const group = isGroupProblem(p.text) ? [d.key, ...groupDisks(survey, d.key)] : [];
                const target = group.map((k) => uses[k]).find((u) => u !== undefined && u !== use);
                return (
                  <p key={i} className="mt-1 flex flex-wrap items-center gap-2 text-xs text-rose-700 dark:text-rose-300" data-testid="decision-problem">
                    <CircleAlert className="size-3.5 shrink-0" aria-hidden />
                    <bdi>{p.text}</bdi>
                    {target && canInstall && (
                      <Button size="sm" variant="ghost" onClick={() => onUses(Object.fromEntries(group.map((k) => [k, target])))}>
                        Do that
                      </Button>
                    )}
                  </p>
                );
              })}
            </li>
          );
        })}
      </ul>
      {general.map((p, i) => (
        <p key={i} className="flex items-center gap-2 text-xs text-rose-700 dark:text-rose-300" data-testid="decision-problem">
          <CircleAlert className="size-3.5 shrink-0" aria-hidden />
          <bdi>{p.text}</bdi>
        </p>
      ))}
      {(plan?.warnings ?? [])
        .filter((w) => w.code === 'old-system')
        .map((w, i) => {
          const on = disksOfThing(survey, w.key).filter((k) => uses[k] === 'leave');
          return (
            <p key={i} className="flex flex-wrap items-center gap-2 text-xs text-amber-800 dark:text-amber-300" data-testid="decision-warning">
              <TriangleAlert className="size-3.5 shrink-0" aria-hidden />
              <bdi>{w.text}</bdi>
              {on.length > 0 && canInstall && (
                <Button size="sm" variant="ghost" onClick={() => onUses(Object.fromEntries(on.map((k) => [k, 'erase' as const])))}>
                  Erase it too
                </Button>
              )}
            </p>
          );
        })}
    </div>
  );
}

/** What goes and what stays: the "!" lines are data on a system's own root, the loss that people forget. */
export function GoneAndStays({ gone, stays }: { gone: DiskItem[]; stays: DiskItem[] }) {
  return (
    <div className="grid gap-4 sm:grid-cols-2" data-testid="decision-columns">
      <Items title="Gone" items={gone} testId="decision-gone" />
      <Items title="Stays" items={stays} testId="decision-stays" />
    </div>
  );
}

function Items({ title, items, testId }: { title: string; items: DiskItem[]; testId: string }) {
  return (
    <div>
      <h3 className="mb-1 text-[11px] font-semibold tracking-wide text-muted uppercase">{title}</h3>
      <ul className="space-y-1" data-testid={testId}>
        {items.length === 0 && <li className="text-muted">nothing</li>}
        {items.map((it, i) => (
          <li key={i} className="break-words">
            <bdi className="font-mono text-xs">{it.name}</bdi>{' '}
            {it.text && (
              <>
                <bdi>{it.text}</bdi>{' '}
              </>
            )}
            <span className="text-xs text-muted">
              {it.count > 0 ? '' : it.closed ? 'encrypted or locked: cannot tell' : [it.holds, it.used >= 0 ? `${formatDiskSize(it.used)} used` : ''].filter(Boolean).join(', ')}
            </span>
            {it.folders.map((f) => (
              <span key={f} className="block text-xs text-rose-700 dark:text-rose-300" data-testid="decision-folder">
                ! <bdi className="font-mono">{f}</bdi>, with that system
              </span>
            ))}
          </li>
        ))}
      </ul>
    </div>
  );
}

/** The plan of a wish, *Others may use this server*, the typed name where it is needed, and saving. */
function PlanView({
  host,
  answer,
  wish,
  plan,
  stale,
  error,
  free,
  onFree,
  canInstall,
  onDone,
  showProblems,
  keep,
}: {
  host: HostDetail;
  answer: HostDisks | null;
  wish: DiskWish;
  plan: DiskPlan | null;
  stale: boolean;
  error: string | null;
  free: boolean;
  /** null where others may not use the server: its data is kept. */
  onFree: ((free: boolean) => void) | null;
  canInstall: boolean;
  onDone: () => void;
  showProblems: boolean;
  /** The wish of the way keep, with the look it is made from: its lists can be switched. */
  keep?: { survey: DiskSurvey; wish: DiskWishKeep; onChange: (next: Partial<DiskWishKeep>) => void };
}) {
  const id = useId();
  const toast = useToast();
  const qc = useQueryClient();
  const save = useDiskDecision();
  const step = useContext(InstallStepContext);
  const [confirm, setConfirm] = useState('');
  const version = answer?.resourceVersion ?? '';
  // A plan of another copy than the one shown is not saved; the one shown
  // is read again, and the plan follows it.
  const otherCopy = plan !== null && !stale && plan.resourceVersion !== version;
  useEffect(() => {
    if (otherCopy) void qc.invalidateQueries({ queryKey: ['host-disks', host.namespace, host.name] });
  }, [otherCopy, qc, host.namespace, host.name]);
  const ready = plan !== null && !stale && !otherCopy && plan.hash !== '' && plan.problems.length === 0;
  const named = !plan?.needsName || confirm === host.name;
  const saveError = save.error;
  const refusals = useRefusals(saveError);
  const confirmError = saveError instanceof ApiError && saveError.status === 422 ? (saveError.fieldErrors.confirm ?? null) : null;
  const shown = useMemo(() => (plan ? plan : null), [plan]);
  const submit = () => {
    if (!ready || !plan || !named) return;
    save.mutate(
      {
        host,
        decision: { ...wish, hash: plan.hash, resourceVersion: plan.resourceVersion, free, ...(plan.needsName ? { confirm } : {}) },
      },
      {
        onSuccess: (answer) => {
          refusals.setRefused(null);
          if (step) {
            step.saved(answer);
            return;
          }
          toast.success('Decision saved', `${hostTitle(host)}: it starts nothing.`);
          onDone();
        },
        onError: refusals.onError,
      },
    );
  };
  // In the install dialog its Next saves: it learns what can be saved, and how.
  const ok = ready && named;
  useEffect(() => {
    if (step) step.submit.current = submit;
  });
  useEffect(() => step?.report({ ready: ok, busy: save.isPending }), [step, ok, save.isPending]);
  useEffect(
    () => () => {
      if (!step) return;
      step.report(null);
      step.submit.current = null;
    },
    [step],
  );
  return (
    <div className="space-y-3">
      {error && (
        <p role="alert" className="text-rose-600 dark:text-rose-400">
          Could not ask what it would do: {error}
        </p>
      )}
      {keep && shown && <KeepProblems survey={keep.survey} problems={shown.problems} keep={keep.wish} canInstall={canInstall} onChange={keep.onChange} />}
      {!keep &&
        showProblems &&
        shown?.problems.map((p, i) => (
          <p key={i} className="flex items-center gap-2 text-xs text-rose-700 dark:text-rose-300" data-testid="decision-problem">
            <CircleAlert className="size-3.5 shrink-0" aria-hidden />
            <bdi>{p.text}</bdi>
          </p>
        ))}
      {keep && shown && shown.problems.length === 0 && (
        <div className={cn(stale && 'opacity-60')} aria-busy={stale || undefined}>
          <KeepColumns
            gone={shown.gone}
            stays={shown.stays}
            keepRoot={keep.wish.keepRoot}
            warnings={shown.warnings}
            survey={keep.survey}
            change={
              canInstall
                ? {
                    format: keep.wish.format,
                    onFormat: (key, erase) => keep.onChange({ format: erase ? [...keep.wish.format, key] : keep.wish.format.filter((k) => k !== key) }),
                  }
                : undefined
            }
          />
        </div>
      )}
      {keep && <KeepRootChoice survey={keep.survey} plan={shown} keep={keep.wish} canInstall={canInstall} onChange={keep.onChange} />}
      {!keep && shown && shown.problems.length === 0 && (
        <div className={cn(stale && 'opacity-60')} aria-busy={stale || undefined}>
          {(shown.gone.length > 0 || shown.stays.length > 0) && <GoneAndStays gone={shown.gone} stays={shown.stays} />}
          {showProblems &&
            shown.warnings.map((w, i) => (
              <p key={i} className="mt-2 text-xs text-amber-800 dark:text-amber-300" data-testid="decision-warning">
                <bdi>{w.text}</bdi>
              </p>
            ))}
        </div>
      )}
      {canInstall && (
        <form
          className="flex flex-wrap items-end justify-between gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            submit();
          }}
        >
          <div className="space-y-2">
            {!step && onFree && (
              <label className="flex items-center gap-2">
                <Checkbox checked={free} onChange={(e) => onFree(e.target.checked)} />
                Others may use this server without asking again
              </label>
            )}
            {plan?.needsName && (
              <Field id={`${id}-confirm`} label={<>Type {host.name} to confirm</>} error={confirmError}>
                <Input value={confirm} onChange={(e) => setConfirm(e.target.value)} autoComplete="off" spellCheck={false} {...fieldAria(`${id}-confirm`, confirmError)} />
              </Field>
            )}
          </div>
          {!step && (
            <Button type="submit" variant={free && plan?.loses ? 'danger' : 'primary'} disabled={!ready || !named} loading={save.isPending}>
              {free && plan?.loses ? 'They may be erased' : 'Save the decision'}
            </Button>
          )}
        </form>
      )}
      {saveError && !confirmError && !refusals.conflict && (
        <p role="alert" className="break-words text-rose-600 dark:text-rose-400" data-testid="decision-error">
          {errorMessage(saveError)}
        </p>
      )}
    </div>
  );
}

/** A decision without a look: what the check before the first write may find. The third choice needs the name. */
function BlindForm({ host, answer, canInstall, onDone, onCancel }: { host: HostDetail; answer: HostDisks | null; canInstall: boolean; onDone: () => void; onCancel: () => void }) {
  const id = useId();
  const [allow, setAllow] = useState<(typeof BLIND_ALLOW)[number]['allow']>('ifBlank');
  const [free, setFree] = useState(false);
  const wish: DiskWish = { way: 'erase', allow };
  const { plan, stale, error } = usePlan(host, { ...wish, free }, answer?.resourceVersion ?? '');
  return (
    <div className="space-y-3 rounded-md border border-border px-3 py-2" data-testid="decision-blind">
      <fieldset className="space-y-1" disabled={!canInstall}>
        <legend className="mb-1">The server is looked at when it is installed, before anything is written. Install only if</legend>
        {BLIND_ALLOW.map((b) => (
          <Radio key={b.allow} name={`${id}-allow`} checked={allow === b.allow} onChange={() => setAllow(b.allow)} label={b.label} />
        ))}
        <p className="pt-1 text-xs text-muted">If it is not so, nothing is written and the server starts its old system again.</p>
      </fieldset>
      <PlanView
        host={host}
        answer={answer}
        wish={wish}
        plan={plan}
        stale={stale}
        error={error}
        free={free}
        onFree={setFree}
        canInstall={canInstall}
        onDone={onDone}
        showProblems
      />
      <Button size="sm" variant="ghost" onClick={onCancel}>
        Cancel
      </Button>
    </div>
  );
}
