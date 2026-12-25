// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Columns3, FilterX, Search, Tags, X } from 'lucide-react';
import { useEffect, useId, useRef, useState } from 'react';
import { useAccounts, useProviderTypes, useSummary } from '../../api/queries';
import { ACQUISITION_STATES, HOST_PHASES, POWER_STATES, RESCUE_STATES } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Input, Select } from '../../components/ui/form';
import { Menu, MenuCheckboxItem, MenuItem, MenuLabel, MenuSeparator } from '../../components/ui/Menu';
import { Kbd } from '../../components/ui/misc';
import { ACQUISITION_LABEL, acquisitionLabel } from '../../lib/acquisition';
import { DISKS_FILTERS, disksFilterLabel } from '../../lib/disks';
import { useDebounced, useHotkey } from '../../lib/hooks';
import { activeFilterCount, type ListFilterKey, type PageFilters } from '../../lib/hostFilters';
import { byProviderLabel, providerLabel } from '../../lib/providers';
import { RESCUE_FILTER_LABEL, rescueLabel } from '../../lib/waiting';
import { COLUMN_LABELS, DEFAULT_VISIBILITY } from './columns';

export interface HostsToolbarProps {
  namespace: string;
  filters: PageFilters;
  onFiltersChange: (f: PageFilters) => void;
  columnVisibility: Record<string, boolean>;
  onColumnVisibilityChange: (v: Record<string, boolean>) => void;
}

export function HostsToolbar({
  namespace,
  filters,
  onFiltersChange,
  columnVisibility,
  onColumnVisibilityChange,
}: HostsToolbarProps) {
  const id = useId();
  const summary = useSummary(namespace);
  const accounts = useAccounts(namespace);
  const providerTypes = useProviderTypes();

  const set = (patch: Partial<PageFilters>) => onFiltersChange({ ...filters, ...patch });
  const setList = (key: ListFilterKey, value: string) => set({ [key]: value ? [value] : [] });

  const accountNames = [...new Set((accounts.data?.items ?? []).map((a) => a.name))].sort();
  if (filters.account && !accountNames.includes(filters.account)) accountNames.push(filters.account);
  // The types the server takes accounts of, those its hosts have and those
  // in the URL; by their names. The values stay account types.
  const chosenProviders = filters.provider ?? [];
  const providers = byProviderLabel(
    new Set([
      ...(providerTypes.data ?? []).map((t) => t.name),
      ...Object.keys(summary.data?.hosts.byProvider ?? {}),
      ...chosenProviders,
    ]),
  );
  const locations = [...new Set([...Object.keys(summary.data?.hosts.byLocation ?? {}), ...(filters.location ?? [])])].sort();

  const active = activeFilterCount(filters);

  return (
    <div className="flex flex-col gap-2 border-b border-border p-3">
      <div className="flex flex-wrap items-center gap-2">
        <SearchBox value={filters.q ?? ''} onChange={(q) => set({ q })} />
        <FilterSelect
          id={`${id}-account`}
          label="Account"
          value={filters.account ?? ''}
          onChange={(v) => set({ account: v })}
          options={accountNames.map((a) => ({ value: a, label: a }))}
        />
        <FilterSelect
          id={`${id}-provider`}
          label="Provider"
          value={single(filters.provider)}
          onChange={(v) => setList('provider', v)}
          options={providers.map((p) => ({ value: p, label: providerLabel(p) }))}
          multi={chosenProviders.length > 1 ? chosenProviders.map((p) => providerLabel(p)) : undefined}
        />
        <FilterSelect
          id={`${id}-location`}
          label="Location"
          value={single(filters.location)}
          onChange={(v) => setList('location', v)}
          options={locations.map((l) => ({ value: l, label: l }))}
          multi={(filters.location ?? []).length > 1 ? filters.location : undefined}
        />
        <FilterSelect
          id={`${id}-phase`}
          label="Phase"
          value={single(filters.phase)}
          onChange={(v) => setList('phase', v)}
          options={HOST_PHASES.map((p) => ({ value: p, label: p }))}
          multi={(filters.phase ?? []).length > 1 ? filters.phase : undefined}
        />
        <FilterSelect
          id={`${id}-acquisition`}
          label="Acquisition"
          value={single(filters.acquisition)}
          onChange={(v) => setList('acquisition', v)}
          options={ACQUISITION_STATES.map((s) => ({ value: s, label: ACQUISITION_LABEL[s] }))}
          multi={(filters.acquisition ?? []).length > 1 ? filters.acquisition?.map(acquisitionLabel) : undefined}
        />
        <FilterSelect
          id={`${id}-disks`}
          label="Disks"
          value={single(filters.disks)}
          onChange={(v) => setList('disks', v)}
          options={DISKS_FILTERS.map((w) => ({ value: w, label: disksFilterLabel(w) }))}
          multi={(filters.disks ?? []).length > 1 ? filters.disks?.map(disksFilterLabel) : undefined}
        />
        <FilterSelect
          id={`${id}-rescue`}
          label="Rescue system"
          value={single(filters.rescue)}
          onChange={(v) => setList('rescue', v)}
          options={RESCUE_STATES.map((s) => ({ value: s, label: RESCUE_FILTER_LABEL[s] }))}
          multi={(filters.rescue ?? []).length > 1 ? filters.rescue?.map(rescueLabel) : undefined}
        />
        <FilterSelect
          id={`${id}-power`}
          label="Power"
          value={single(filters.power)}
          onChange={(v) => setList('power', v)}
          options={POWER_STATES.map((p) => ({ value: p, label: p }))}
          multi={(filters.power ?? []).length > 1 ? filters.power : undefined}
        />
        <SelectorInput value={filters.selector ?? ''} onChange={(selector) => set({ selector })} />
        <div className="ml-auto flex items-center gap-2">
          {active > 0 && (
            <Button variant="ghost" size="sm" icon={<FilterX className="size-3.5" />} onClick={() => onFiltersChange({})}>
              Clear filters
            </Button>
          )}
          <Menu label="Columns" icon={<Columns3 className="size-3.5" />} size="sm" align="end" data-testid="columns-menu">
            <MenuLabel>Show columns</MenuLabel>
            {Object.entries(COLUMN_LABELS).map(([colId, label]) => (
              <MenuCheckboxItem
                key={colId}
                checked={columnVisibility[colId] !== false}
                onCheckedChange={(checked) => onColumnVisibilityChange({ ...columnVisibility, [colId]: checked })}
              >
                {label}
              </MenuCheckboxItem>
            ))}
            <MenuSeparator />
            <MenuItem onSelect={() => onColumnVisibilityChange({ ...DEFAULT_VISIBILITY })}>Reset to default</MenuItem>
          </Menu>
        </div>
      </div>
      {active > 0 && <ActiveFilters filters={filters} onChange={onFiltersChange} />}
    </div>
  );
}

const CHIP_LABELS: Record<string, string> = {
  q: 'Search',
  account: 'Account',
  phase: 'Phase',
  provider: 'Provider',
  location: 'Location',
  power: 'Power',
  acquisition: 'Acquisition',
  disks: 'Disks',
  rescue: 'Rescue system',
  selector: 'Labels',
};

/** A value of a list filter as the chips name it. */
function chipText(key: ListFilterKey, value: string): string {
  if (key === 'provider') return providerLabel(value);
  if (key === 'disks') return disksFilterLabel(value);
  if (key === 'rescue') return rescueLabel(value);
  return key === 'acquisition' ? acquisitionLabel(value) : value;
}

/** The filters in use as removable chips. */
function ActiveFilters({ filters, onChange }: { filters: PageFilters; onChange: (f: PageFilters) => void }) {
  const chips: { key: keyof PageFilters; value: string; text: string }[] = [];
  for (const key of ['q', 'account', 'selector'] as const) {
    const v = filters[key];
    if (v) chips.push({ key, value: v, text: v });
  }
  for (const key of ['phase', 'provider', 'location', 'power', 'acquisition', 'disks', 'rescue'] as const) {
    for (const v of filters[key] ?? []) chips.push({ key, value: v, text: chipText(key, v) });
  }
  const remove = (key: keyof PageFilters, value: string) => {
    const next = { ...filters };
    const cur = next[key];
    if (Array.isArray(cur)) next[key] = cur.filter((v) => v !== value) as never;
    else delete next[key];
    onChange(next);
  };
  return (
    <ul className="flex flex-wrap items-center gap-1.5" aria-label="Active filters">
      {chips.map((c) => (
        <li key={`${c.key}=${c.value}`}>
          <span className="inline-flex items-center gap-1 rounded-full border border-accent/30 bg-accent-soft py-0.5 pr-1 pl-2 text-xs text-accent-text">
            <span className="text-muted">{CHIP_LABELS[c.key]}:</span>
            <span className={c.key === 'selector' ? 'font-mono' : undefined}>{c.text}</span>
            <button
              type="button"
              aria-label={`Remove filter ${CHIP_LABELS[c.key]} ${c.text}`}
              className="cursor-pointer rounded-full p-0.5 hover:bg-accent/15"
              onClick={() => remove(c.key, c.value)}
            >
              <X className="size-3" />
            </button>
          </span>
        </li>
      ))}
    </ul>
  );
}

function single(list: string[] | undefined): string {
  return list && list.length === 1 ? (list[0] ?? '') : '';
}

function FilterSelect({
  id,
  label,
  value,
  onChange,
  options,
  multi,
}: {
  id: string;
  label: string;
  value: string;
  onChange: (v: string) => void;
  options: { value: string; label: string }[];
  /** Several values from the URL, as they read: shown as one option. */
  multi?: string[] | undefined;
}) {
  return (
    <Select
      id={id}
      size="sm"
      aria-label={label}
      value={multi ? '__multi__' : value}
      onChange={(e) => onChange(e.target.value === '__multi__' ? value : e.target.value)}
      className={value || multi ? '[&_select]:border-accent [&_select]:text-accent-text' : undefined}
    >
      <option value="">{`${label}: all`}</option>
      {multi && <option value="__multi__">{`${label}: ${multi.join(', ')}`}</option>}
      {options.map((o) => (
        <option key={o.value} value={o.value}>
          {o.label}
        </option>
      ))}
    </Select>
  );
}

/** The search box: debounced into the URL; "/" focuses it. */
function SearchBox({ value, onChange }: { value: string; onChange: (q: string) => void }) {
  const ref = useRef<HTMLInputElement>(null);
  const [text, setText] = useState(value);
  const debounced = useDebounced(text, 300);
  const written = useRef(value);
  // A new function on every render of the toolbar: writing the search
  // back must not depend on it.
  const onChangeRef = useRef(onChange);
  useEffect(() => {
    onChangeRef.current = onChange;
  });

  // The URL changed elsewhere (clear filters, back button): follow it.
  useEffect(() => {
    if (value !== written.current) {
      written.current = value;
      setText(value);
    }
  }, [value]);

  // Only what the user typed goes into the URL: a debounced value still
  // catching up with one set above is not written back.
  useEffect(() => {
    if (debounced !== written.current) {
      written.current = debounced;
      onChangeRef.current(debounced);
    }
  }, [debounced]);

  useHotkey('/', (e) => {
    e.preventDefault();
    ref.current?.focus();
    ref.current?.select();
  });

  return (
    <div className="relative w-full sm:w-72">
      <Search className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-subtle" aria-hidden />
      <Input
        ref={ref}
        type="search"
        size="sm"
        aria-label="Search hosts"
        placeholder="Search name, IP, product, CPU…"
        className="pr-14 pl-8 [&::-webkit-search-cancel-button]:hidden"
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Escape' && text) {
            e.preventDefault();
            setText('');
          }
        }}
      />
      <span className="absolute top-1/2 right-2 flex -translate-y-1/2 items-center gap-1">
        {text ? (
          <button
            type="button"
            aria-label="Clear search"
            className="cursor-pointer rounded p-0.5 text-muted hover:text-fg"
            onClick={() => {
              setText('');
              ref.current?.focus();
            }}
          >
            <X className="size-3.5" />
          </button>
        ) : (
          <Kbd>/</Kbd>
        )}
      </span>
    </div>
  );
}

/** A Kubernetes label selector, applied on Enter or when leaving the field. */
function SelectorInput({ value, onChange }: { value: string; onChange: (s: string) => void }) {
  const [text, setText] = useState(value);
  const [prev, setPrev] = useState(value);
  if (value !== prev) {
    setPrev(value);
    setText(value);
  }
  const apply = () => {
    if (text.trim() !== value) onChange(text.trim());
  };
  return (
    <div className="relative w-full sm:w-56">
      <Tags className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-subtle" aria-hidden />
      <Input
        size="sm"
        mono
        aria-label="Label selector"
        placeholder="role=worker,env!=dev"
        title="A Kubernetes label selector; press Enter to apply"
        className={value ? 'border-accent pl-8' : 'pl-8'}
        value={text}
        onChange={(e) => setText(e.target.value)}
        onBlur={apply}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            e.preventDefault();
            apply();
          }
        }}
      />
    </div>
  );
}
