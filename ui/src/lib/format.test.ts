// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import {
  formatBytes,
  formatCores,
  formatDate,
  formatDiskSize,
  formatDuration,
  formatGoDuration,
  compactGoDuration,
  formatMemory,
  formatMoney,
  formatPrice,
  formatRelative,
  isDate,
  monthlyAmount,
  parseAmountInput,
  plural,
  summarizeDisks,
  todayDate,
  totalDiskBytes,
} from './format';

const GiB = 1024 ** 3;

describe('formatBytes', () => {
  it('formats memory 1024-based', () => {
    expect(formatMemory(64 * GiB)).toBe('64 GiB');
    expect(formatMemory(1.5 * GiB)).toBe('1.5 GiB');
    expect(formatMemory(1236950581248)).toBe('1.13 TiB');
    expect(formatMemory(512)).toBe('512 B');
  });

  it('formats disks 1000-based, as drives are sold', () => {
    expect(formatDiskSize(512e9)).toBe('512 GB');
    expect(formatDiskSize(1.92e12)).toBe('1.92 TB');
    expect(formatDiskSize(3.84e12)).toBe('3.84 TB');
    expect(formatDiskSize(16e12)).toBe('16 TB');
    expect(formatDiskSize(160e9)).toBe('160 GB');
  });

  it('shows a dash for nothing', () => {
    expect(formatBytes(null)).toBe('—');
    expect(formatBytes(undefined)).toBe('—');
    expect(formatBytes(-1)).toBe('—');
    expect(formatBytes(Number.NaN)).toBe('—');
  });
});

describe('summarizeDisks', () => {
  it('groups disks by size and type, largest first', () => {
    expect(
      summarizeDisks([
        { name: '', sizeBytes: 512e9, type: 'nvme', model: '', serial: '' },
        { name: '', sizeBytes: 4e12, type: 'hdd', model: '', serial: '' },
        { name: '', sizeBytes: 512e9, type: 'nvme', model: '', serial: '' },
      ]),
    ).toBe('1 × 4 TB HDD, 2 × 512 GB NVMe');
  });

  it('copes with no disks and no type', () => {
    expect(summarizeDisks([])).toBe('—');
    expect(summarizeDisks(null)).toBe('—');
    expect(summarizeDisks([{ name: 'sda', sizeBytes: 240e9, type: '', model: '', serial: '' }])).toBe('1 × 240 GB');
  });

  it('totals the capacity', () => {
    expect(totalDiskBytes([{ name: '', sizeBytes: 1e9, type: '', model: '', serial: '' }, { name: '', sizeBytes: 2e9, type: '', model: '', serial: '' }])).toBe(3e9);
    expect(totalDiskBytes(undefined)).toBe(0);
  });
});

describe('formatCores', () => {
  it('shows cores and threads of a dedicated server', () => {
    expect(formatCores({ model: 'x', cores: 6, threads: 12, type: '' })).toBe('6c / 12t');
  });
  it('leaves out threads that are not known', () => {
    expect(formatCores({ model: 'x', cores: 6, threads: 0, type: '' })).toBe('6 cores');
  });
  it('shows vCPUs of a cloud server', () => {
    expect(formatCores({ model: 'x', cores: 4, threads: 0, type: 'shared' }, 'cloud')).toBe('4 vCPU (shared)');
    expect(formatCores({ model: 'x', cores: 2, threads: 0, type: '' }, 'cloud')).toBe('2 vCPU');
  });
  it('shows a dash without a CPU', () => {
    expect(formatCores(null)).toBe('—');
  });
});

describe('prices', () => {
  it('formats a monthly price', () => {
    expect(formatPrice({ amount: 39, currency: 'EUR', period: 'month' })).toBe('€39.00/mo');
  });
  it('keeps the small digits of an hourly price', () => {
    expect(formatPrice({ amount: 0.0119, currency: 'EUR', period: 'hour' })).toBe('€0.0119/h');
  });
  it('formats other currencies and unknown codes', () => {
    expect(formatMoney(812.4, 'USD')).toBe('$812.40');
    expect(formatMoney(5, 'XXZ')).toMatch(/5/);
  });
  it('shows a price with all its decimals, up to six', () => {
    expect(formatPrice({ amount: 12.345, currency: 'EUR', period: 'month' })).toBe('€12.345/mo');
    expect(formatPrice({ amount: 0.000004, currency: 'EUR', period: 'hour' })).toBe('€0.000004/h');
    expect(formatPrice({ amount: 1200, currency: 'EUR', period: 'month' })).toBe('€1,200.00/mo');
    expect(formatPrice({ amount: 0.0238000001, currency: 'EUR', period: 'hour' })).toBe('€0.0238/h');
  });
  it('keeps totals at two decimals', () => {
    expect(formatMoney(12.345, 'EUR')).toBe('€12.35');
    expect(formatMoney(17.374000000000002, 'EUR')).toBe('€17.37');
  });
  it('counts 730 hours a month', () => {
    expect(monthlyAmount({ amount: 0.01, currency: 'EUR', period: 'hour' })).toBeCloseTo(7.3);
    expect(monthlyAmount({ amount: 39, currency: 'EUR', period: 'month' })).toBe(39);
    expect(monthlyAmount(null)).toBe(-1);
  });
  it('shows a dash for no price', () => {
    expect(formatPrice(null)).toBe('—');
  });
});

describe('formatRelative', () => {
  const now = Date.parse('2026-12-12T10:00:00Z');
  it('says just now for recent times', () => {
    expect(formatRelative('2026-12-12T09:59:40Z', now)).toBe('just now');
  });
  it('counts minutes, hours and days ago', () => {
    expect(formatRelative('2026-12-12T09:57:00Z', now)).toBe('3 minutes ago');
    expect(formatRelative('2026-12-12T08:00:00Z', now)).toBe('2 hours ago');
    expect(formatRelative('2026-12-11T10:00:00Z', now)).toBe('yesterday');
    expect(formatRelative('2026-12-01T09:00:00Z', now)).toBe('2 weeks ago');
  });
  it('handles the future', () => {
    expect(formatRelative('2026-12-12T10:05:00Z', now)).toBe('in 5 minutes');
  });
  it('shows a dash for no time or a bad one', () => {
    expect(formatRelative(null, now)).toBe('—');
    expect(formatRelative('not a time', now)).toBe('—');
  });
});

describe('durations', () => {
  it('measures an operation', () => {
    expect(formatDuration('2026-12-12T10:01:01Z', '2026-12-12T10:01:04Z')).toBe('3s');
    expect(formatDuration('2026-12-12T10:00:00Z', '2026-12-12T10:02:05Z')).toBe('2m 5s');
    expect(formatDuration('2026-12-12T10:00:00Z', '2026-12-12T11:04:00Z')).toBe('1h 4m');
    expect(formatDuration(null, '2026-12-12T10:00:00Z')).toBe('');
  });
  it('makes Go durations readable', () => {
    expect(formatGoDuration('15m0s')).toBe('15m');
    expect(formatGoDuration('1h30m0s')).toBe('1h 30m');
    expect(formatGoDuration('45s')).toBe('45s');
    expect(formatGoDuration('weird')).toBe('weird');
    expect(formatGoDuration('')).toBe('—');
  });
  it('compacts Go durations for form fields', () => {
    expect(compactGoDuration('15m0s')).toBe('15m');
    expect(compactGoDuration('1h30m0s')).toBe('1h30m');
    expect(compactGoDuration('1m30s')).toBe('1m30s');
    expect(compactGoDuration('2h0m0s')).toBe('2h');
    expect(compactGoDuration('weird')).toBe('weird');
    expect(compactGoDuration('')).toBe('');
  });
});

describe('plural', () => {
  it('picks the form by count', () => {
    expect(plural(1, 'host')).toBe('1 host');
    expect(plural(3, 'host')).toBe('3 hosts');
    expect(plural(2, 'host is', 'hosts are')).toBe('2 hosts are');
  });
});

describe('parseAmountInput', () => {
  it('reads amounts as people type them', () => {
    expect(parseAmountInput('39.90')).toEqual({ amount: 39.9 });
    expect(parseAmountInput(' 49 ')).toEqual({ amount: 49 });
    expect(parseAmountInput('39,90')).toEqual({ amount: 39.9 });
    expect(parseAmountInput('0')).toEqual({ amount: 0 });
    expect(parseAmountInput('0.000001')).toEqual({ amount: 0.000001 });
    expect(parseAmountInput('999999999.999999')).toEqual({ amount: 999999999.999999 });
    expect(parseAmountInput('0,012')).toEqual({ amount: 0.012 });
  });

  it('refuses thousands separators, which could be decimals', () => {
    for (const t of ['1,200', '2,500', ' 12,345 ', '1,234,567']) {
      expect(parseAmountInput(t), t).toEqual({
        problem: 'Use a point for decimals and no thousands separator, such as 1200 or 1.2',
      });
    }
  });

  it('says what is wrong with the rest', () => {
    expect(parseAmountInput('')).toEqual({ problem: 'Enter an amount' });
    expect(parseAmountInput('  ')).toEqual({ problem: 'Enter an amount' });
    expect(parseAmountInput('-1')).toEqual({ problem: 'Not negative' });
    expect(parseAmountInput('- 1')).toEqual({ problem: 'Not negative' });
    for (const t of ['ten', '1e3', '1.', '.5', '1.2.3', '€39', '39 EUR', '1 000', 'Infinity', 'NaN']) {
      expect(parseAmountInput(t), t).toEqual({ problem: 'Enter a number, such as 39.90' });
    }
    expect(parseAmountInput('1.1234567')).toEqual({ problem: 'At most 6 decimals' });
    expect(parseAmountInput('1000000000')).toEqual({ problem: 'Less than 1,000,000,000' });
  });
});

describe('dates', () => {
  it('takes dates that exist, as YYYY-MM-DD', () => {
    expect(isDate('2024-02-29')).toBe(true);
    expect(isDate('2026-12-15')).toBe(true);
    for (const t of ['2023-02-29', '2024-13-01', '2024-1-01', '2024-01-01T00:00:00Z', '01.03.2024', '', 'today']) {
      expect(isDate(t), t).toBe(false);
    }
  });

  it("knows today in the user's time zone", () => {
    expect(todayDate(new Date(2026, 11, 5, 23, 59))).toBe('2026-12-05');
    expect(todayDate(new Date(2027, 0, 1, 0, 0))).toBe('2027-01-01');
  });

  it('shows a date for reading, whatever the time zone', () => {
    expect(formatDate('2024-03-01')).toBe('Mar 1, 2024');
    expect(formatDate('2023-06-15')).toBe('Jun 15, 2023');
    expect(formatDate(null)).toBe('—');
    expect(formatDate('')).toBe('—');
    expect(formatDate('soon')).toBe('soon');
  });
});
