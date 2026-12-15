// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { CPU, Disk, Hardware, Price } from '../api/types';

/** Trims trailing zeros of a fixed-point number: 1.50 -> 1.5, 2.00 -> 2. */
function trimNumber(v: number, decimals: number): string {
  const s = v.toFixed(decimals);
  return s.includes('.') ? s.replace(/\.?0+$/, '') : s;
}

/**
 * Formats a byte count. Binary (1024-based, KiB..PiB) is right for memory;
 * decimal (1000-based, kB..PB) for disks, as they are sold.
 */
export function formatBytes(bytes: number | null | undefined, mode: 'binary' | 'decimal' = 'binary'): string {
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes) || bytes < 0) return '—';
  const base = mode === 'binary' ? 1024 : 1000;
  const units = mode === 'binary' ? ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'] : ['B', 'kB', 'MB', 'GB', 'TB', 'PB'];
  if (bytes < base) return `${bytes} B`;
  let v = bytes;
  let i = 0;
  while (v >= base && i < units.length - 1) {
    v /= base;
    i++;
  }
  // Up to two decimals below 10, one below 100, none above.
  const decimals = v < 10 ? 2 : v < 100 ? 1 : 0;
  return `${trimNumber(v, decimals)} ${units[i]}`;
}

/** Memory as sold: 1024-based. */
export const formatMemory = (bytes: number | null | undefined): string => formatBytes(bytes, 'binary');

/** Disk capacity as sold: 1000-based. */
export const formatDiskSize = (bytes: number | null | undefined): string => formatBytes(bytes, 'decimal');

const DISK_TYPES: Record<string, string> = { nvme: 'NVMe', ssd: 'SSD', hdd: 'HDD' };

/** Display name of a disk type: nvme -> NVMe. */
export function diskTypeLabel(type: string): string {
  return DISK_TYPES[type.toLowerCase()] ?? type.toUpperCase();
}

/** Summarizes disks by size and type: "2 × 512 GB NVMe, 1 × 4 TB HDD". */
export function summarizeDisks(disks: Disk[] | null | undefined): string {
  if (!disks || disks.length === 0) return '—';
  const groups = new Map<string, { count: number; size: number; type: string }>();
  for (const d of disks) {
    const key = `${d.sizeBytes}/${d.type}`;
    const g = groups.get(key);
    if (g) g.count++;
    else groups.set(key, { count: 1, size: d.sizeBytes, type: d.type });
  }
  return [...groups.values()]
    .sort((a, b) => b.size - a.size)
    .map((g) => `${g.count} × ${formatDiskSize(g.size)}${g.type ? ` ${diskTypeLabel(g.type)}` : ''}`)
    .join(', ');
}

/** Sum of the disks' capacities in bytes. */
export function totalDiskBytes(disks: Disk[] | null | undefined): number {
  return (disks ?? []).reduce((sum, d) => sum + d.sizeBytes, 0);
}

/** Cores and threads: "6c / 12t", "4 vCPU (shared)". threads is 0 when unknown. */
export function formatCores(cpu: CPU | null | undefined, kind?: string): string {
  if (!cpu || cpu.cores <= 0) return '—';
  if (kind === 'cloud' || cpu.type) {
    return `${cpu.cores} vCPU${cpu.type ? ` (${cpu.type})` : ''}`;
  }
  return cpu.threads > 0 ? `${cpu.cores}c / ${cpu.threads}t` : `${cpu.cores} cores`;
}

/** A sortable number for a host's CPU: threads, else cores. */
export function cpuWeight(hw: Hardware | null | undefined): number {
  if (!hw) return -1;
  return hw.cpu.threads > 0 ? hw.cpu.threads : hw.cpu.cores;
}

/**
 * Formats money in its currency: "€39.00". It shows at least two
 * decimals and at most maxDecimals; without them, at most two, or four
 * below 0.1.
 */
export function formatMoney(amount: number, currency: string, maxDecimals?: number): string {
  const max = maxDecimals ?? (amount !== 0 && Math.abs(amount) < 0.1 ? 4 : 2);
  try {
    return new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: currency || 'EUR',
      minimumFractionDigits: 2,
      maximumFractionDigits: Math.max(2, max),
    }).format(amount);
  } catch {
    // An unknown currency code.
    return `${trimNumber(amount, Math.max(2, max))} ${currency}`;
  }
}

/** The most decimals a price set by hand may have, as the API takes it. */
export const MAX_PRICE_DECIMALS = 6;

/** The decimals of an amount as it is, at least 2 and at most MAX_PRICE_DECIMALS. */
function amountDecimals(amount: number): number {
  const s = String(amount);
  if (s.includes('e')) return MAX_PRICE_DECIMALS;
  return Math.min(MAX_PRICE_DECIMALS, Math.max(2, (s.split('.')[1] ?? '').length));
}

const PERIODS: Record<string, string> = { month: 'mo', hour: 'h' };

/** A price's amount, currency and period, wherever it comes from. */
export type PriceLike = Pick<Price, 'amount' | 'currency' | 'period'>;

/**
 * A price with its period, with all its decimals up to six: "€39.00/mo",
 * "€0.0119/h", "€12.345/mo".
 */
export function formatPrice(price: PriceLike | null | undefined): string {
  if (!price) return '—';
  const period = PERIODS[price.period] ?? price.period;
  return `${formatMoney(price.amount, price.currency, amountDecimals(price.amount))}${period ? `/${period}` : ''}`;
}

/** Hours a month has for prices by the hour, as the API counts them. */
export const HOURS_PER_MONTH = 730;

/** A price per month, for sorting and totals. */
export function monthlyAmount(price: PriceLike | null | undefined): number {
  if (!price) return -1;
  return price.period === 'hour' ? price.amount * HOURS_PER_MONTH : price.amount;
}

/** Digits grouped by thousands with commas, "1,200": no decimal comma. */
const THOUSANDS = /^[1-9]\d{0,2}(,\d{3})+$/;

/**
 * Reads an amount a person typed: "39.90", "39,90", " 49 ". Returns the
 * number, or a problem: empty, thousands separators ("1,200" could be
 * 1200 or 1.2), not a number, negative, too many decimals, too large
 * (the API takes less than 1,000,000,000).
 */
export function parseAmountInput(text: string): { amount: number } | { problem: string } {
  if (THOUSANDS.test(text.trim())) {
    return { problem: 'Use a point for decimals and no thousands separator, such as 1200 or 1.2' };
  }
  const t = text.trim().replace(',', '.');
  if (t === '') return { problem: 'Enter an amount' };
  if (/^-\s*\d/.test(t)) return { problem: 'Not negative' };
  if (!/^\d+(\.\d+)?$/.test(t)) return { problem: 'Enter a number, such as 39.90' };
  const decimals = t.split('.')[1] ?? '';
  if (decimals.length > MAX_PRICE_DECIMALS) return { problem: `At most ${MAX_PRICE_DECIMALS} decimals` };
  const amount = Number(t);
  if (!Number.isFinite(amount) || amount >= 1e9) return { problem: 'Less than 1,000,000,000' };
  return { amount };
}

/** Says whether text is a date as the API takes it: YYYY-MM-DD, a day that exists. */
export function isDate(text: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(text)) return false;
  const d = new Date(`${text}T00:00:00Z`);
  return !Number.isNaN(d.getTime()) && d.toISOString().slice(0, 10) === text;
}

/** Today in the user's time zone, YYYY-MM-DD: the latest date a since may be. */
export function todayDate(now: Date = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}`;
}

const dateFormat = new Intl.DateTimeFormat('en-US', { year: 'numeric', month: 'short', day: 'numeric', timeZone: 'UTC' });

/** A date (YYYY-MM-DD) for reading: "Mar 1, 2024"; "—" for none, the text itself when it is no date. */
export function formatDate(date: string | null | undefined): string {
  if (!date) return '—';
  if (!isDate(date)) return date;
  return dateFormat.format(new Date(`${date}T00:00:00Z`));
}

const UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ['year', 365 * 24 * 3600],
  ['month', 30 * 24 * 3600],
  ['week', 7 * 24 * 3600],
  ['day', 24 * 3600],
  ['hour', 3600],
  ['minute', 60],
];

const rtf = new Intl.RelativeTimeFormat('en', { numeric: 'auto', style: 'long' });

/** "3 minutes ago", "in 2 hours", "just now"; "—" for no time. */
export function formatRelative(time: string | null | undefined, now: number = Date.now()): string {
  if (!time) return '—';
  const t = Date.parse(time);
  if (Number.isNaN(t)) return '—';
  const diff = Math.round((t - now) / 1000);
  const abs = Math.abs(diff);
  if (abs < 45) return 'just now';
  for (const [unit, secs] of UNITS) {
    if (abs >= secs) return rtf.format(Math.round(diff / secs), unit);
  }
  return rtf.format(Math.round(diff / 60), 'minute');
}

/** An absolute time in the user's locale with the zone: for titles. */
export function formatDateTime(time: string | null | undefined): string {
  if (!time) return '—';
  const t = new Date(time);
  if (Number.isNaN(t.getTime())) return '—';
  return t.toLocaleString(undefined, {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    timeZoneName: 'short',
  });
}

/** A duration between two times: "3s", "2m 5s", "1h 4m". */
export function formatDuration(from: string | null | undefined, to: string | null | undefined): string {
  if (!from || !to) return '';
  const ms = Date.parse(to) - Date.parse(from);
  if (!Number.isFinite(ms) || ms < 0) return '';
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m ${s % 60}s`;
  return `${Math.floor(m / 60)}h ${m % 60}m`;
}

/**
 * Makes a Go duration readable: "15m0s" -> "15m", "1h30m0s" -> "1h 30m".
 * Unparseable input comes back as it is.
 */
export function formatGoDuration(d: string): string {
  if (!d) return '—';
  const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/.exec(d);
  if (!m || (!m[1] && !m[2] && !m[3])) return d;
  const parts: string[] = [];
  if (m[1] && m[1] !== '0') parts.push(`${m[1]}h`);
  if (m[2] && m[2] !== '0') parts.push(`${m[2]}m`);
  if (m[3] && Number(m[3]) !== 0) parts.push(`${m[3]}s`);
  return parts.length ? parts.join(' ') : '0s';
}

/**
 * A Go duration as a person writes it, still a valid Go duration:
 * "15m0s" -> "15m", "1h30m0s" -> "1h30m". For form fields that start
 * with the stored value. Anything it does not recognise comes back
 * unchanged.
 */
export function compactGoDuration(d: string): string {
  const m = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+(?:\.\d+)?)s)?$/.exec(d);
  if (!d || !m || (!m[1] && !m[2] && !m[3])) return d;
  const parts: string[] = [];
  if (m[1] && m[1] !== '0') parts.push(`${m[1]}h`);
  if (m[2] && m[2] !== '0') parts.push(`${m[2]}m`);
  if (m[3] && Number(m[3]) !== 0) parts.push(`${m[3]}s`);
  return parts.length ? parts.join('') : '0s';
}

/** A count with its noun: "1 host", "3 hosts". */
export function plural(n: number, singular: string, pluralForm = `${singular}s`): string {
  return `${n} ${n === 1 ? singular : pluralForm}`;
}

/** Thousands separators: 12345 -> "12,345". */
export function formatNumber(n: number): string {
  return new Intl.NumberFormat('en-US').format(n);
}
