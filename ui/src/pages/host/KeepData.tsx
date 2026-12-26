// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId } from 'react';
import type { DiskPlan, DiskSurvey, DiskWishKeep, PlanProblem } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Checkbox } from '../../components/ui/form';
import { formatDiskSize } from '../../lib/format';
import { asksWhichSystem, keepImpossible, oldRoot, roomText } from '../../lib/keep';
import { cn } from '../../lib/util';

/**
 * What the choice Keep the data, replace the system does, or why it is not
 * possible on this server, in ump's words. plan is that of the choice as
 * it starts, null while it is asked for; now the one of what is chosen,
 * null while something else is. A volume group is named only where all of it
 * but the old root stays. there says why no install that keeps the data starts in
 * the rescue system that the server is in, and what to do; '' where one can.
 */
export function KeepHelp({
  survey,
  keep,
  plan,
  now,
  error,
  there,
}: {
  survey: DiskSurvey;
  keep: DiskWishKeep;
  plan: DiskPlan | null;
  now: DiskPlan | null;
  error: string | null;
  there: string;
}) {
  if (error) return <>Could not ask whether its data can be kept: {error}</>;
  if (!plan) return <>Asking whether its data can be kept…</>;
  const impossible = keepImpossible(plan);
  if (impossible) {
    return (
      <>
        Not possible here: <bdi>{impossible}</bdi>
      </>
    );
  }
  const notThere = there !== '' && (
    <span className="mt-1 block text-amber-800 dark:text-amber-200" data-testid="keep-not-there">
      The server is in the rescue system, and an install that keeps its data cannot start there: {there}.
    </span>
  );
  const system = keep.keepRoot ? "The old system's files move to a folder of the new one." : 'The old root is formatted.';
  if (keep.format.length > 0) {
    return (
      <>
        {system} What you chose to erase is formatted. Everything else stays and is mounted where it was.
        {notThere}
      </>
    );
  }
  const root = oldRoot(now ?? plan, keep);
  const gone = new Set((now ?? plan).gone.map((i) => i.key));
  const groups = survey.groups.filter((g) => g.kind === 'lvm' && !g.members.some((m) => m !== root && gone.has(m)));
  const volumes = groups.some((g) => g.members.includes(root)) ? 'other volumes' : 'volumes';
  return (
    <>
      {system} {groups.length === 0 ? 'The other partitions' : 'Partitions, '}
      {groups.map((g, i) => (
        <span key={g.uuid || i}>
          {i > 0 && (i === groups.length - 1 ? ' and ' : ', ')}“<bdi>{g.name}</bdi>”
        </span>
      ))}
      {groups.length > 0 && (groups.length > 1 ? ` with their ${volumes}` : ` and its ${volumes}`)} stay and are mounted where they were.
      {notThere}
    </>
  );
}

/** Which of several old systems is replaced: the others stay as they are. */
export function WhichSystem({ survey, root, canInstall, onRoot }: { survey: DiskSurvey; root: string; canInstall: boolean; onRoot: (root: string) => void }) {
  const id = useId();
  const things = new Map(survey.things.map((t) => [t.key, t]));
  return (
    <fieldset className="space-y-1" disabled={!canInstall} data-testid="keep-systems">
      <legend className="mb-1 font-medium">Which system is replaced?</legend>
      {survey.systems.map((s, i) => {
        const on = things.get(s.root);
        if (!on) return null;
        return (
          <label key={`${s.root}-${i}`} className="flex cursor-pointer items-start gap-2">
            <input type="radio" name={`${id}-system`} checked={root === s.root} onChange={() => onRoot(s.root)} className="mt-1 size-3.5 accent-[var(--c-accent)]" />
            <span>
              <bdi>{s.name}</bdi> on <bdi className="font-mono text-xs">{on.name}</bdi>
              {s.hostName && (
                <>
                  , host name <bdi className="font-mono text-xs">{s.hostName}</bdi>
                </>
              )}
              {on.used >= 0 && `, ${formatDiskSize(on.used)} used`}
              {s.running && ', the one that ran when it was looked at'}
            </span>
          </label>
        );
      })}
    </fieldset>
  );
}

/** Which key a problem is about, where the wish names more to format; "" for another problem. */
function formatKey(p: PlanProblem): string {
  return p.field.startsWith('keep.format[') ? p.key : '';
}

/** ump's problems of the choice; what cannot be formatted is left as it is with one click. */
export function KeepProblems({
  survey,
  problems,
  keep,
  canInstall,
  onChange,
}: {
  survey: DiskSurvey;
  problems: PlanProblem[];
  keep: DiskWishKeep;
  canInstall: boolean;
  onChange: (next: Partial<DiskWishKeep>) => void;
}) {
  return problems.map((p, i) => {
    const key = formatKey(p);
    const name = survey.things.find((t) => t.key === key)?.name;
    return (
      <p key={i} className="flex flex-wrap items-center gap-2 text-xs text-rose-700 dark:text-rose-300" data-testid="decision-problem">
        <CircleAlert className="size-3.5 shrink-0" aria-hidden />
        <bdi>{p.text}</bdi>
        {key !== '' && keep.format.includes(key) && canInstall && (
          <Button size="sm" variant="ghost" onClick={() => onChange({ format: keep.format.filter((k) => k !== key) })}>
            Leave <bdi>{name ?? 'it'}</bdi> as it is
          </Button>
        )}
      </p>
    );
  });
}

/**
 * Whether the old system's files stay too, in a folder of the new one,
 * with the room there is for it. How much the new system needs is known
 * only to the installer, which has the last word.
 */
export function KeepRootChoice({
  survey,
  plan,
  keep,
  canInstall,
  onChange,
}: {
  survey: DiskSurvey;
  plan: DiskPlan | null;
  keep: DiskWishKeep;
  canInstall: boolean;
  onChange: (next: Partial<DiskWishKeep>) => void;
}) {
  const id = useId();
  if (plan && asksWhichSystem(plan.problems)) return null;
  const root = oldRoot(plan, keep);
  const thing = survey.things.find((t) => t.key === root);
  const free = thing && thing.used >= 0 ? Math.max(0, thing.size - thing.used) : -1;
  const said = keep.keepRoot ? roomText(plan?.warnings ?? []) : '';
  const help = said || (free >= 0 ? `The new system has to fit beside them, in the ${formatDiskSize(free)} that the old root has free.` : 'The new system has to fit beside them in the old root.');
  return (
    <label className="flex items-start gap-2" data-testid="keep-root">
      <Checkbox disabled={!canInstall} checked={keep.keepRoot} onChange={(e) => onChange({ keepRoot: e.target.checked })} aria-describedby={`${id}-room`} />
      <span>
        Keep the old system&apos;s files too, in <span className="font-mono text-xs">/old-root-DATE</span>
        <span id={`${id}-room`} className={cn('block text-xs', said.endsWith('refuses that') ? 'text-rose-700 dark:text-rose-300' : 'text-muted')}>
          <bdi>{help}</bdi>
        </span>
      </span>
    </label>
  );
}
