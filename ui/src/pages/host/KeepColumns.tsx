// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { ReactNode } from 'react';
import type { DiskItem, DiskSurvey, SurveyNote } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { folderSize, itemWords, keepNotes, mountedAt, showsStaying, writtenBeforeLook } from '../../lib/keep';
import { formatDiskSize } from '../../lib/format';

/** What a person may switch of a plan: a kept volume to Erase, and back. */
export interface KeepSwitch {
  /** The keys that the wish formats besides the old root. */
  format: readonly string[];
  /** The kept volume with this key is erased, or no longer. */
  onFormat: (key: string, erase: boolean) => void;
}

/**
 * What goes with the old system, what stays and where the new one has it,
 * and what is new, of a plan or a saved decision of the way keep. A plan
 * comes with ump's warnings, which stand below as footnotes, and with the
 * look it was made from (survey), which says how large the folders lost
 * with the old root are; a saved decision has neither.
 *
 * Everything the server named is text in a <bdi> of its own.
 */
export function KeepColumns({
  gone,
  stays: all,
  keepRoot,
  warnings = [],
  survey = null,
  change,
}: {
  gone: DiskItem[];
  stays: DiskItem[];
  keepRoot: boolean;
  warnings?: SurveyNote[];
  survey?: DiskSurvey | null;
  /** Without it nothing can be switched. */
  change?: KeepSwitch;
}) {
  // A warning about what is hidden still shows, without a number.
  const stays = all.filter(showsStaying);
  const notes = keepNotes(gone, stays, warnings);
  return (
    <div className="@container space-y-2" data-testid="keep-columns">
      <div className="grid gap-4 @md:grid-cols-2 @2xl:grid-cols-[2fr_3fr_2fr]">
        <Column title="Gone" testId="decision-gone">
          {gone.length === 0 && <li className="text-muted">nothing</li>}
          {gone.map((i, n) => (
            <Line
              key={i.key || n}
              item={i}
              numbers={notes.gone[n] ?? []}
              action={
                change?.format.includes(i.key) && (
                  <Switch label="Keep it" about={i.name} onClick={() => change.onFormat(i.key, false)} />
                )
              }
            >
              {i.folders.map((f) => (
                <FolderLine key={f} path={f} size={folderSize(survey, i.key, f)} />
              ))}
            </Line>
          ))}
        </Column>
        <Column title="Stays" testId="decision-stays">
          {stays.length === 0 && <li className="text-muted">nothing</li>}
          {stays.map((i, n) => (
            <Line
              key={i.key || n}
              item={i}
              numbers={notes.stays[n] ?? []}
              action={change && i.canErase && <Switch label="Erase" about={i.name} onClick={() => change.onFormat(i.key, true)} />}
            >
              {mountedAt(i).map((at) => (
                <span key={at} className="block text-xs text-muted" data-testid="keep-mount">
                  <bdi>{at}</bdi>
                </span>
              ))}
              <LastWritten survey={survey} item={i} />
            </Line>
          ))}
        </Column>
        <Column title="New" testId="decision-new">
          <li>
            the system you choose when installing, {keepRoot ? 'beside the old one, whose files go to a folder of it' : "in the old root's place"}
          </li>
        </Column>
      </div>
      {notes.notes.map((text, n) => (
        <p key={n} className="text-xs text-amber-800 dark:text-amber-300" data-testid="keep-note">
          ({n + 1}) <bdi>{text}</bdi>
        </p>
      ))}
      {notes.general.map((text, n) => (
        <p key={n} className="text-xs text-amber-800 dark:text-amber-300" data-testid="decision-warning">
          <bdi>{text}</bdi>
        </p>
      ))}
    </div>
  );
}

function Column({ title, testId, children }: { title: string; testId: string; children: ReactNode }) {
  return (
    <div className="min-w-0">
      <h3 className="mb-1 text-[11px] font-semibold tracking-wide text-muted uppercase">{title}</h3>
      <ul className="space-y-1.5" data-testid={testId}>
        {children}
      </ul>
    </div>
  );
}

/** Something that goes or stays: its name, ump's words about it, the numbers of its footnotes, and more below. */
function Line({ item, numbers, action, children }: { item: DiskItem; numbers: number[]; action?: ReactNode; children?: ReactNode }) {
  const { name, text } = itemWords(item);
  return (
    <li className="break-words">
      {name && (
        <>
          <bdi className="font-mono text-xs">{name}</bdi>{' '}
        </>
      )}
      <bdi>{text}</bdi>
      {numbers.map((n) => (
        <span key={n} className="text-xs text-amber-800 dark:text-amber-300">
          {' '}
          ({n})
        </span>
      ))}
      {action && <> {action}</>}
      {children}
    </li>
  );
}

/** A folder with data on the old root: the loss that people forget. */
function FolderLine({ path, size }: { path: string; size: number }) {
  return (
    <span className="block text-xs text-rose-700 dark:text-rose-300" data-testid="decision-folder">
      ! <bdi className="font-mono">{path}</bdi>
      {size >= 0 ? ` ${formatDiskSize(size)}` : ''}, lost with it
    </span>
  );
}

function Switch({ label, about, onClick }: { label: string; about: string; onClick: () => void }) {
  return (
    <button type="button" className="cursor-pointer text-xs font-medium text-accent-text hover:underline" aria-label={`${label}: ${about}`} onClick={onClick}>
      {label}
    </button>
  );
}

/** When what stays was last written to, by the look: a volume that nothing uses may be one that nobody misses. */
function LastWritten({ survey, item }: { survey: DiskSurvey | null; item: DiskItem }) {
  if (item.role !== 'data') return null;
  if (item.mounted && survey) return <span className="block text-xs text-muted">in use</span>;
  const seconds = writtenBeforeLook(survey, item.key);
  // A file system may say any time at all, also one that no date can be.
  const time = new Date(Date.parse(survey?.at ?? '') - seconds * 1000);
  if (seconds < 0 || Number.isNaN(time.getTime())) return null;
  return (
    <span className="block text-xs text-muted">
      written <RelativeTime time={time.toISOString()} />
    </span>
  );
}
