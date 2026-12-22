// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId, type ReactNode } from 'react';
import { errorMessage } from '../api/client';
import { useOSProfileCatalogue, useOSProfiles } from '../api/profiles';
import type { ProfileRef } from '../api/types';
import { archsText } from '../lib/profiles';
import { cn } from '../lib/util';
import { Skeleton } from './ui/misc';

export interface ProfilePickerProps {
  /** The host's namespace: its profiles of your own are offered. */
  namespace: string;
  /** The host's architecture (amd64, arm64); "" when not known. */
  arch: string;
  value: ProfileRef | null;
  onChange: (v: ProfileRef) => void;
  /** The system takes an old one's place and the data stays: only some systems can. */
  keeps?: boolean;
}

/** A profile to pick; disabled says why it cannot be, note what to know about one that can. */
interface Choice extends ProfileRef {
  description: string;
  disabled?: string;
  note?: string;
}

/**
 * Picks the OS profile of a host: one of your own in its namespace, or a
 * published one, named by the pair {profileSource, profile}. A profile
 * that cannot be installed on the host is disabled and says why; an
 * architecture nobody knows is a note only.
 */
export function ProfilePicker({ namespace, arch, value, onChange, keeps = false }: ProfilePickerProps) {
  const group = useId();
  const own = useOSProfiles(namespace);
  const catalogue = useOSProfileCatalogue();

  const archNote = (archs: readonly string[]): Pick<Choice, 'disabled' | 'note'> => {
    if (arch === '') return { note: archs.length > 0 ? `for ${archsText(archs)}; the architecture of the host is not known` : 'the architecture is not known' };
    if (archs.length === 0) return { note: 'the architectures of the profile are not known' };
    return archs.includes(arch) ? {} : { disabled: `for ${archsText(archs)} only; the host is ${arch}` };
  };
  // The API says of each profile whether meshi installs it, and why not.
  const uninstallable = (reason: string): Pick<Choice, 'disabled'> => ({ disabled: reason || 'meshi cannot install it' });
  const fits = (p: { archs: readonly string[]; keepReason: string }) => (keeps && p.keepReason ? { disabled: p.keepReason } : archNote(p.archs));
  const ownChoices: Choice[] = (own.data?.items ?? []).map((p) => ({
    profileSource: 'own',
    profile: p.name,
    description: p.description || p.os,
    ...(!p.checked
      ? { disabled: 'meshi is checking it' }
      : p.valid.status !== 'True'
        ? { disabled: `${p.valid.status === 'False' ? 'not valid' : 'not checked'}: ${p.valid.message}` }
        : !p.installable
          ? uninstallable(p.reason)
          : fits(p)),
  }));
  const published = (offered: boolean): Choice[] =>
    (catalogue.data?.profiles ?? [])
      .filter((p) => p.offered === offered)
      .map((p) => ({
        profileSource: 'published',
        profile: p.name,
        description: p.description,
        ...(p.problem ? { disabled: p.problem } : !p.installable ? uninstallable(p.reason) : fits(p)),
      }));
  const others = published(false);
  const list = (choices: Choice[]) =>
    choices.map((c) => (
      <Option
        key={`${c.profileSource}/${c.profile}`}
        group={group}
        choice={c}
        checked={value?.profileSource === c.profileSource && value.profile === c.profile}
        onPick={() => onChange({ profileSource: c.profileSource, profile: c.profile })}
      />
    ));

  return (
    <div role="radiogroup" aria-label="OS profile" className="grid gap-4">
      <Group title="Published">
        {catalogue.isPending && <Skeleton className="h-12" />}
        {catalogue.error && <Failure>Could not read the published profiles: {errorMessage(catalogue.error)}</Failure>}
        {catalogue.data?.error && <Failure>{catalogue.data.error}</Failure>}
        {list(published(true))}
        {others.length > 0 && (
          <details open={value?.profileSource === 'published' && others.some((c) => c.profile === value.profile)}>
            <summary className="cursor-pointer text-sm font-medium">
              Other published profiles <span className="font-normal text-muted">({others.length})</span>
            </summary>
            <p className="py-1 text-xs text-muted">They are ump&apos;s; meshi does not offer them itself.</p>
            <div className="grid gap-2">{list(others)}</div>
          </details>
        )}
      </Group>
      <Group title="Yours">
        {own.isPending && <Skeleton className="h-12" />}
        {own.error && <Failure>Could not read your profiles: {errorMessage(own.error)}</Failure>}
        {own.data && ownChoices.length === 0 && <p className="text-xs text-muted">None in this namespace.</p>}
        {list(ownChoices)}
      </Group>
    </div>
  );
}

function Group({ title, children }: { title: string; children: ReactNode }) {
  const id = useId();
  return (
    <div role="group" aria-labelledby={id} className="grid gap-2">
      <h3 id={id} className="text-xs font-semibold text-muted">
        {title}
      </h3>
      {children}
    </div>
  );
}

function Failure({ children }: { children: ReactNode }) {
  return (
    <p role="alert" className="text-xs break-words text-rose-600 dark:text-rose-400">
      {children}
    </p>
  );
}

function Option({ group, choice: c, checked, onPick }: { group: string; choice: Choice; checked: boolean; onPick: () => void }) {
  const id = useId();
  const more = c.disabled ?? c.note;
  return (
    <label
      className={cn(
        'flex items-start gap-3 rounded-lg border p-3',
        c.disabled ? 'cursor-not-allowed opacity-70' : 'cursor-pointer hover:bg-surface-2',
        checked ? 'border-accent bg-accent-soft/60 ring-1 ring-accent' : 'border-border',
      )}
    >
      <input
        type="radio"
        name={group}
        checked={checked}
        disabled={c.disabled !== undefined}
        onChange={onPick}
        aria-labelledby={`${id}-name`}
        aria-describedby={`${id}-about`}
        className="mt-1 accent-[var(--c-accent)]"
      />
      <span className="min-w-0">
        <span id={`${id}-name`} className="block font-mono text-sm font-medium">
          {c.profile}
        </span>
        <span id={`${id}-about`} className="block text-xs break-words text-muted">
          {c.description}
          {more && <span className={cn('block', c.disabled && 'text-amber-700 dark:text-amber-300')}>{more}</span>}
        </span>
      </span>
    </label>
  );
}
