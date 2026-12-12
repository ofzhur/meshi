// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import {
  formatBytes,
  formatCores,
  formatDiskSize,
  formatDuration,
  formatGoDuration,
  compactGoDuration,
  formatMemory,
  formatMoney,
  formatPrice,
  formatRelative,
  monthlyAmount,
  plural,
  summarizeDisks,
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
