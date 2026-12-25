// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronDown, ChevronRight, HardDrive, LifeBuoy, ScanSearch } from 'lucide-react';
import { useMemo, useState, type ReactNode } from 'react';
import { errorMessage } from '../../api/client';
import { useAccounts, useHostAction, useHostDisks } from '../../api/queries';
import type { DiskSurvey, HostDetail, SurveyDisk } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Panel, Skeleton } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import {
  diskBars,
  diskKindLabel,
  diskSerial,
  disksVersion,
  disksWordHelp,
  disksWordLabel,
  disksWordTone,
  formatUptime,
  holdsText,
  isCannotTell,
  lookedFrom,
  thingKindLabel,
  thingRows,
  type Piece,
  type ThingRow,
} from '../../lib/disks';
import { formatDiskSize, formatNumber, plural } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { noLoginText } from '../../lib/login';
import { busyProblem } from '../../lib/power';
import { rescueProblem } from '../../lib/rescue';
import { ACTION_HELP, ACTION_LABEL } from '../../lib/status';
import { cn } from '../../lib/util';
import { ActionConfirm } from './HostActions';

/**
 * What meshi saw last on the server's disks: a word and a sentence, a bar
 * for each disk and a table of everything on them. For those who may
 * operate the host (canOperate), Look again, which is an inspection; where
 * no look went through, also the one through the rescue system, which
 * needs hosts.update too (canUpdate).
 *
 * Everything the server named (disks, volumes, labels, places) is text in
 * a <bdi> of its own, so that it cannot pass for meshi's words.
 */
export function DisksPanel({ host, canOperate, canUpdate }: { host: HostDetail; canOperate: boolean; canUpdate: boolean }) {
  const { disks } = host;
  const at = disks?.at ?? null;
  const query = useHostDisks(host.namespace, host.name, disksVersion(host));
  const survey = at === null ? null : (query.data?.survey ?? null);
  // The host's reason is of the last look; the answer's says also why meshi cannot read what it found.
  const reason = disks?.reason || (survey ? '' : (query.data?.reason ?? ''));
  const mayOperate = canOperate && host.phase !== 'Archived';
  return (
    <Panel
      title={`Disks of ${hostTitle(host)}`}
      data-testid="disks-panel"
      actions={
        <>
          {disks && at && (
            <span className="text-xs text-muted" data-testid="disks-looked">
              looked at <RelativeTime time={at} />, {lookedFrom(disks.from)}
            </span>
          )}
          {mayOperate && host.inspectionConfigured && <LookButton host={host} again={at !== null} />}
        </>
      }
    >
      <div className="space-y-4">
        <div className="text-sm">
          <p className="flex flex-wrap items-baseline gap-x-2 gap-y-1" data-testid="disks-sentence">
            <WordBadge word={disks?.word ?? 'not-looked'} />
            {disks?.sentence && (
              <bdi className="min-w-0 break-words">{disks.sentence}</bdi>
            )}
            {survey?.from === 'running' && formatUptime(survey.up) && (
              <span className="text-muted">Up {formatUptime(survey.up)}.</span>
            )}
          </p>
          <Reason host={host} reason={reason} survey={survey} canUpdate={canUpdate} />
          {survey?.stale && (
            <p className="mt-1 text-muted" data-testid="disks-stale">
              This look is more than a week old. A server that runs writes on.
            </p>
          )}
        </div>
        {at !== null && query.isPending && <Skeleton className="h-16" />}
        {at !== null && query.isError && (
          <p role="alert" className="text-sm text-rose-600 dark:text-rose-400">
            Could not read what is on the disks: {errorMessage(query.error)}
          </p>
        )}
        {survey && <Survey survey={survey} />}
        {mayOperate && canUpdate && (reason !== '' || disks === null || (at !== null && query.isSuccess && survey === null)) && (
          <RescueLook host={host} />
        )}
      </div>
    </Panel>
  );
}

function WordBadge({ word }: { word: string }) {
  return (
    <Badge tone={disksWordTone(word)} dot title={disksWordHelp(word)} data-testid="disks-word" data-word={word}>
      {disksWordLabel(word)}
    </Badge>
  );
}

/** Why there is nothing to show, or why what is shown is not of the last look. */
function Reason({ host, reason, survey, canUpdate }: { host: HostDetail; reason: string; survey: DiskSurvey | null; canUpdate: boolean }) {
  if (reason) {
    return (
      <p className="mt-1 break-words text-muted" data-testid="disks-reason">
        {survey ? 'The last look failed: ' : 'Not looked at: '}
        {reason}.{survey && ' This is what the one before it found.'}
      </p>
    );
  }
  if (host.disks) return null;
  return (
    <p className="mt-1 text-muted" data-testid="disks-reason">
      {host.inspectionConfigured
        ? 'Nobody has looked at the disks yet. An inspection or an acquisition does, with commands that only read.'
        : `Nobody has looked at the disks yet: ${noLoginText(host, canUpdate)}`}
    </p>
  );
}

/** Looks at the disks: an inspection, as the host's Inspect button asks for it. */
function LookButton({ host, again }: { host: HostDetail; again: boolean }) {
  const toast = useToast();
  const inspect = useHostAction();
  const busy = busyProblem(host);
  return (
    <Button
      size="sm"
      icon={<ScanSearch className="size-3.5" />}
      disabled={busy !== undefined || inspect.isPending}
      loading={inspect.isPending}
      title={busy ?? ACTION_HELP.inspect}
      onClick={() =>
        inspect.mutate(
          { host, action: 'inspect' },
          {
            onSuccess: () => toast.success(`${ACTION_LABEL.inspect} requested`, `${hostTitle(host)}: the operation runs in the background.`),
            onError: (err) => toast.error(`${ACTION_LABEL.inspect} was refused`, errorMessage(err)),
          },
        )
      }
    >
      {again ? 'Look again' : 'Look at the disks'}
    </Button>
  );
}

/**
 * Looks at the disks through the ISP's rescue system, which restarts the
 * server: an acquire-rescue, with its dialog. help says so below the
 * button, or beside it (inline). makeReady: the dialog starts at the answer
 * that the server stays there.
 */
export function RescueLook({
  host,
  label = 'Look through the rescue system…',
  help = 'It restarts the server, and looks at every disk as root.',
  inline = false,
  makeReady = false,
}: {
  host: HostDetail;
  label?: string;
  help?: string;
  inline?: boolean;
  makeReady?: boolean;
}) {
  const { can } = useAuth();
  const toast = useToast();
  const mutation = useHostAction();
  const [asking, setAsking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  const action = 'acquire-rescue' as const;
  const problem = busyProblem(host) ?? rescueProblem(host, account, can('accounts.write', host.namespace));
  return (
    <div className={inline ? 'flex flex-wrap items-center gap-x-2 gap-y-1' : undefined}>
      <Button
        size="sm"
        icon={<LifeBuoy className="size-3.5" />}
        disabled={problem !== null}
        title={problem ?? ACTION_HELP[action]}
        onClick={() => {
          setError(null);
          setAsking(true);
        }}
      >
        {label}
      </Button>
      {/* The banner above says already who left a held host alone. */}
      {!(problem && host.hold) && (problem || help) && (
        <p className={cn('text-xs text-muted', !inline && 'mt-2')}>{problem ? `${problem}.` : help}</p>
      )}
      {asking && (
        <ActionConfirm
          action={action}
          makeReady={makeReady}
          host={host}
          busy={mutation.isPending}
          error={error}
          canForce={false}
          onClose={() => setAsking(false)}
          onConfirm={(_, params) => {
            setError(null);
            mutation.mutate(
              { host, action, confirm: host.name, params: { ...params } },
              {
                onSuccess: () => {
                  toast.success(`${ACTION_LABEL[action]} requested`, `${hostTitle(host)}: the operation runs in the background.`);
                  setAsking(false);
                },
                onError: (err) => setError(`${ACTION_LABEL[action]} was refused: ${errorMessage(err)}`),
              },
            );
          }}
        />
      )}
    </div>
  );
}

function Survey({ survey }: { survey: DiskSurvey }) {
  const bars = useMemo(() => diskBars(survey), [survey]);
  const rows = useMemo(() => thingRows(survey), [survey]);
  if (survey.tooMany > 0) {
    return (
      <p className="text-sm text-muted" data-testid="disks-too-many">
        Too many to show one by one.
      </p>
    );
  }
  return (
    <>
      <ul className="space-y-2" aria-label="Disks">
        {survey.disks.map((d) => (
          <DiskRow key={d.key} disk={d} pieces={bars.get(d.key) ?? []} />
        ))}
      </ul>
      {survey.notes.length > 0 && (
        <ul className="space-y-0.5 text-sm text-muted" aria-label="Notes">
          {survey.notes.map((n, i) => (
            <li key={i} className="break-words" data-testid="disks-note">
              {isCannotTell(n) && 'Cannot tell: '}
              <bdi>{n.text}</bdi>
            </li>
          ))}
        </ul>
      )}
      {rows.length > 0 && <Everything survey={survey} rows={rows} />}
    </>
  );
}

/** A disk by what stands on it, its name at the look small beside, and its bar. */
function DiskRow({ disk, pieces }: { disk: SurveyDisk; pieces: Piece[] }) {
  const serial = diskSerial(disk);
  const odd = [disk.readOnly && 'read only', disk.unusable].filter(Boolean).join(', ');
  return (
    <li className="grid items-center gap-x-4 gap-y-1 sm:grid-cols-[15rem_minmax(0,1fr)]" data-testid="disk-row" data-word={disk.word}>
      <div className="min-w-0">
        <div className="flex flex-wrap items-baseline gap-x-2 text-sm">
          <HardDrive className="size-3.5 shrink-0 self-center text-subtle" aria-hidden />
          <span className="font-medium whitespace-nowrap">
            {diskKindLabel(disk.kind)} {formatDiskSize(disk.size)}
          </span>
          {serial && <bdi className="min-w-0 truncate font-mono text-xs">{serial}</bdi>}
        </div>
        <div className="flex flex-wrap gap-x-2 pl-5.5 text-xs text-muted">
          <span>
            now <bdi className="font-mono">{disk.name}</bdi>
          </span>
          {odd && <span>{odd}</span>}
          {/* The bar says it to the eye, the table lists only what is there. */}
          <span className="sr-only">{disksWordLabel(disk.word)}</span>
        </div>
      </div>
      <Bar disk={disk} pieces={pieces} />
    </li>
  );
}

const PIECE_STYLE: Record<string, string> = {
  system: 'bg-violet-100 text-violet-900 dark:bg-violet-500/20 dark:text-violet-200',
  boot: 'bg-stone-200 text-stone-700 dark:bg-slate-600/50 dark:text-slate-200',
  swap: 'bg-stone-200 text-stone-700 dark:bg-slate-600/50 dark:text-slate-200',
  data: 'bg-sky-100 text-sky-900 dark:bg-sky-500/20 dark:text-sky-200',
  carrier: 'bg-sky-100 text-sky-900 dark:bg-sky-500/20 dark:text-sky-200',
  closed: 'bg-amber-100 text-amber-900 dark:bg-amber-500/20 dark:text-amber-200',
};

/** What lies on a disk, drawn to size. The table says the same in words: a screen reader gets that. */
function Bar({ disk, pieces }: { disk: SurveyDisk; pieces: Piece[] }) {
  return (
    <div
      aria-hidden
      className="flex h-7 min-w-0 gap-px overflow-hidden rounded-md border border-border bg-border"
      data-testid="disk-bar"
    >
      {pieces.length === 0 ? (
        <span
          className={cn('flex min-w-0 flex-1 items-center px-2 text-xs', PIECE_STYLE[disk.word === 'blank' ? '' : 'closed'] ?? 'bg-surface text-muted')}
          title={disksWordHelp(disk.word)}
        >
          {disksWordLabel(disk.word)}
        </span>
      ) : (
        pieces.map((p) => (
          <span
            key={p.key}
            data-testid="disk-piece"
            data-role={p.role}
            className={cn('flex min-w-10 items-center px-1.5 text-xs', PIECE_STYLE[p.role] ?? 'bg-surface text-muted')}
            style={{ flex: `${Math.max(p.share, 0.001)} 1 0` }}
          >
            <span className="truncate">
              <PieceText piece={p} />
            </span>
          </span>
        ))
      )}
    </div>
  );
}

function PieceText({ piece: p }: { piece: Piece }): ReactNode {
  switch (p.role) {
    case 'boot':
    case 'swap':
      return p.role;
    case 'free':
      return `free ${formatDiskSize(p.size)}`;
    case 'empty':
      return 'looks empty';
    case 'more':
      return `… ${formatNumber(p.count)} more`;
  }
  // The name of what another bar shows already would count twice to the eye.
  if (p.again) return p.mirrored ? '(its mirror)' : <>(more of <bdi>{p.name}</bdi>)</>;
  return (
    <>
      {p.group && (
        <>
          <bdi>{p.group}</bdi>:{' '}
        </>
      )}
      <bdi>{p.name}</bdi>
      {p.mirrored && ', mirrored'}
      {p.role === 'closed' ? ', cannot tell' : p.used >= 0 && <>: {formatDiskSize(p.used)} used</>}
    </>
  );
}

/**
 * The table of everything that was found. The button is for the eye: a
 * screen reader, which gets none of the bars, always has the table.
 */
function Everything({ survey, rows }: { survey: DiskSurvey; rows: ThingRow[] }) {
  const [open, setOpen] = useState(false);
  const needs = rows.some((r) => r.needs.length > 0);
  return (
    <div>
      <Button
        size="sm"
        variant="ghost"
        className="-ml-2.5"
        icon={open ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}
        onClick={() => setOpen(!open)}
      >
        {open ? 'Show less' : 'Show everything that was found'}
      </Button>
      <div className={open ? 'mt-2 overflow-x-auto rounded-lg border border-border' : 'sr-only'} data-testid="disks-everything" data-open={open}>
        <table className="w-full text-sm" aria-label="Everything that was found on the disks">
          <thead className="bg-surface-2/50 text-left text-xs text-muted">
            <tr>
              {['Name', 'On', 'File system', 'Size', 'Used', 'Mounted at', 'Last written', ...(needs ? ['Needs'] : [])].map((h) => (
                <th key={h} scope="col" className={cn('px-3 py-1.5 font-medium', (h === 'Size' || h === 'Used') && 'text-right')}>
                  {h}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <Row key={r.thing.key} row={r} at={survey.at} showNeeds={needs} />
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

/** The most disks a line of the table names. */
const MAX_NAMED = 4;

function Row({ row, at, showNeeds }: { row: ThingRow; at: string | null; showNeeds: boolean }) {
  const t = row.thing;
  const holds = holdsText(t.holds);
  const folders = t.folders.filter((f) => f.data);
  return (
    <tr className="border-t border-border align-top" data-testid="disks-thing" data-role={t.role}>
      <td className="px-3 py-1.5">
        <bdi className="font-mono text-xs break-words">{t.name}</bdi>
        <span className="block text-xs text-muted">{thingKindLabel(t.kind)}</span>
      </td>
      <td className="px-3 py-1.5 text-xs">
        {row.disks.slice(0, MAX_NAMED).map((d) => (
          <span key={d.key} className="block whitespace-nowrap">
            <bdi className="font-mono">{diskSerial(d) || d.name}</bdi>
            {diskSerial(d) && (
              <>
                {' '}
                <bdi className="text-muted">{d.name}</bdi>
              </>
            )}
          </span>
        ))}
        {row.disks.length > MAX_NAMED && <span className="text-muted">and {plural(row.disks.length - MAX_NAMED, 'more disk')}</span>}
      </td>
      <td className="min-w-40 px-3 py-1.5">
        {holds ?? <bdi>{t.holds}</bdi>}
        {row.partOf && (
          <>
            {' '}
            “<bdi>{row.partOf}</bdi>”
          </>
        )}
        {t.label && (
          <span className="block text-xs text-muted">
            label “<bdi>{t.label}</bdi>”
          </span>
        )}
      </td>
      <td className="px-3 py-1.5 text-right whitespace-nowrap tabular">{formatDiskSize(t.size)}</td>
      <td className="px-3 py-1.5 text-right whitespace-nowrap tabular">{formatDiskSize(t.used)}</td>
      <td className="px-3 py-1.5">
        {t.at.length === 0 && '—'}
        {t.at.map((p) => (
          <bdi key={p} className="block font-mono text-xs break-words">
            {p}
          </bdi>
        ))}
        {t.at.length > 0 && !t.mounted && <span className="text-xs text-muted">not mounted at the look</span>}
        {folders.map((f) => (
          <span key={f.path} className="block text-xs text-muted">
            data in <bdi className="font-mono">{f.path}</bdi>
            {f.size >= 0 && `, ${formatDiskSize(f.size)}`}
          </span>
        ))}
      </td>
      <td className="px-3 py-1.5 whitespace-nowrap">
        <Written mounted={t.mounted} seconds={t.written} at={at} />
      </td>
      {showNeeds && (
        <td className="px-3 py-1.5">
          {row.needs.length === 0 && '—'}
          {row.needs.map((n, i) => (
            <bdi key={i} className="block font-mono text-xs break-words">
              {n}
            </bdi>
          ))}
        </td>
      )}
    </tr>
  );
}

/** When something was last written to: a file system says it once it is no longer mounted. */
function Written({ mounted, seconds, at }: { mounted: boolean; seconds: number; at: string | null }) {
  if (mounted) return <span className="text-muted">in use</span>;
  // A file system may say any time at all, also one that no date can be.
  const time = new Date(Date.parse(at ?? '') - seconds * 1000);
  if (seconds < 0 || Number.isNaN(time.getTime())) return <>—</>;
  return <RelativeTime time={time.toISOString()} />;
}
