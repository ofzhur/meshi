// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { DISKS_WORDS, type DiskSurvey, type DiskThing } from '../api/types';
import { looked } from '../test/fixtures';
import { diskBars, diskSerial, disksVersion, disksWordHelp, disksWordLabel, formatUptime, holdsText, isCannotTell, lookedFrom, thingRows } from './disks';

function surveyOf(server: Parameters<typeof looked>[0]): DiskSurvey {
  return looked(server).answer.survey as DiskSurvey;
}

/** A disk's bar by the disk's name: the role, the name and what it takes of the bar in percent. */
function bar(survey: DiskSurvey, name: string): [string, string, number][] {
  const disk = survey.disks.find((d) => d.name === name)!;
  return (diskBars(survey).get(disk.key) ?? []).map((p) => [p.role, p.name, Math.round(p.share * 100)]);
}

/** A thing with the fields that do not matter empty. */
function thing(t: Partial<DiskThing> & Pick<DiskThing, 'key' | 'on' | 'role'>): DiskThing {
  return {
    kind: 'partition', name: t.key, id: null, holds: 'ext4', label: '', start: 0, size: 1e9, used: -1, at: [], mounted: false, written: -1, needs: [], folders: [], ...t,
  };
}

describe('the words', () => {
  it('are five, and none says that a disk is empty', () => {
    expect(DISKS_WORDS.map(disksWordLabel)).toEqual(['has data', 'cannot tell', 'old system only', 'looks empty', 'not looked at']);
    expect(disksWordHelp('blank')).toBe('No partitions, no file systems, and every place that was read holds zeros');
    for (const w of DISKS_WORDS) {
      expect(disksWordHelp(w)).not.toBe('');
      expect(`${disksWordLabel(w)} ${disksWordHelp(w)}`).not.toMatch(/survey|wipe|provision|fingerprint/i);
    }
  });

  it('shows a word of a newer meshi as it is', () => {
    expect(disksWordLabel('sealed')).toBe('sealed');
    expect(disksWordHelp('sealed')).toBe('');
  });

  it('says where a look was made from', () => {
    expect([lookedFrom('running'), lookedFrom('rescue'), lookedFrom('')]).toEqual(['while running', 'from the rescue system', '']);
  });
});

describe('disksVersion', () => {
  const { summary } = looked('keep');
  const says = (message: string) => ({ disks: { ...summary, free: { status: 'False', reason: 'KeepsData', message } } }) as const;

  it('changes with what the host says of an install, not with its reason alone: its server went to the rescue system, or left it', () => {
    const can = says('its data is to be kept: it can be installed, not claimed');
    expect(disksVersion(says('its data is to be kept, and an install cannot start in the rescue system: …'))).not.toBe(disksVersion(can));
    expect(disksVersion(says('its data is to be kept: it can be installed, not claimed'))).toBe(disksVersion(can));
    expect(disksVersion({ disks: null })).toBeNull();
  });
});

describe('formatUptime', () => {
  it.each([
    [18_523_400, '214 days'],
    [2 * 86_400, '2 days'],
    [86_400, '24 hours'],
    [5400, '90 minutes'],
    [60, '1 minute'],
    [20, ''],
    [0, ''],
  ])('%d seconds is %j', (seconds, want) => expect(formatUptime(seconds)).toBe(want));
});

describe('the bars of recorded servers', () => {
  it('follow arrays and volume groups down to the disks', () => {
    const s = surveyOf('data');
    expect(bar(s, 'nvme0n1')).toEqual([
      ['boot', '', 0],
      ['system', 'Debian 13', 100],
    ]);
    expect(bar(s, 'nvme1n1')).toEqual(bar(s, 'nvme0n1'));
    expect(bar(s, 'sda')).toEqual([
      ['data', 'pg', 12],
      ['data', 'backup', 25],
      ['data', 'media', 2],
      ['closed', 'vault', 1],
      ['data', 'vm1', 1],
      ['free', '', 58],
    ]);
  });

  it('show an array in full on its first disk, and name a volume group once', () => {
    const s = surveyOf('data');
    const bars = diskBars(s);
    const [first, second, hdd] = s.disks.map((d) => bars.get(d.key)!);
    expect(first!.map((p) => [p.mirrored, p.again, p.used])).toEqual([
      [true, false, 98304000],
      [true, false, 12000000000],
    ]);
    expect(second!.map((p) => [p.mirrored, p.again])).toEqual([
      [true, true],
      [true, true],
    ]);
    expect(hdd!.map((p) => p.group)).toEqual(['data', '', '', '', '', '']);
  });

  it('are in the order of the partitions', () => {
    expect(bar(surveyOf('old-system'), 'nvme0n1')).toEqual([
      ['boot', '', 0],
      ['swap', '', 1],
      ['system', 'Debian 12', 99],
    ]);
  });

  it('are of nothing on a disk that looks empty', () => {
    expect(bar(surveyOf('empty'), 'sda')).toEqual([]);
  });

  it('fill each disk and not more', () => {
    for (const server of ['data', 'old-system', 'mixed'] as const) {
      const s = surveyOf(server);
      for (const [key, pieces] of diskBars(s)) {
        const sum = pieces.reduce((n, p) => n + p.share, 0);
        const name = s.disks.find((d) => d.key === key)?.name;
        if (pieces.length > 0) expect(sum, `${server} ${name}`).toBeGreaterThan(0.98);
        expect(sum, `${server} ${name}`).toBeLessThan(1.001);
      }
    }
  });

  it('look through an opened container, and name a file system by its label', () => {
    const s = surveyOf('mixed');
    expect(bar(s, 'sdg')).toEqual([
      ['data', 'vault', 24],
      ['data', 'queue', 24],
      ['swap', '', 10],
      ['free', '', 41],
    ]);
    expect(bar(s, 'sdb')).toEqual([
      ['data', 'mail', 15],
      ['free', '', 85],
    ]);
  });
});

describe('a bar', () => {
  const base = surveyOf('empty');
  const disk = base.disks[0]!;
  const on = (things: DiskThing[]): DiskSurvey => ({ ...base, things });

  it('puts the smallest of many pieces together, with the free space last', () => {
    let start = 0;
    const things = Array.from({ length: 20 }, (_, i) => {
      const size = 1e11 - i * 1e9;
      start += size;
      return thing({ key: `t${i}`, on: [disk.key], role: 'data', start: start - size, size, label: `l${i}` });
    });
    const pieces = diskBars(on(things)).get(disk.key)!;
    expect(pieces).toHaveLength(8);
    expect(pieces.at(-1)?.role).toBe('free');
    const more = pieces.at(-2)!;
    expect([more.role, more.count]).toEqual(['more', 14]);
    expect(pieces.reduce((n, p) => n + p.share, 0)).toBeCloseTo(1);
  });

  it('ends when a server says that two things lie on each other', () => {
    const things = [
      thing({ key: 't1', on: [disk.key, 't2'], role: 'carrier', size: disk.size }),
      thing({ key: 't2', on: ['t1'], role: 'carrier', size: disk.size }),
    ];
    expect(diskBars(on(things)).get(disk.key)!.map((p) => p.key)).toEqual(['t2']);
    expect(thingRows(on(things)).map((r) => r.disks.map((d) => d.name))).toEqual([['sda'], ['sda']]);
  });

  it('takes sizes that are not known', () => {
    const things = [
      thing({ key: 't1', on: [disk.key], role: 'carrier', size: disk.size }),
      thing({ key: 't2', on: ['t1'], role: 'closed', size: -1 }),
      thing({ key: 't3', on: ['t1'], role: 'closed', size: 0 }),
    ];
    expect(bar(on(things), 'sda')).toEqual([
      ['closed', 't2', 50],
      ['closed', 't3', 50],
    ]);
    const unknown = { ...on([thing({ key: 't1', on: [disk.key], role: 'data', size: 0 })]), disks: [{ ...disk, size: 0 }] };
    expect(bar(unknown, 'sda')).toEqual([['data', 't1', 100]]);
  });
});

describe('the table', () => {
  it('names the disks below arrays and volumes, and what a thing is a part of', () => {
    const rows = thingRows(surveyOf('data')).map((r) => [r.thing.name, r.disks.map((d) => d.name).join(), r.partOf]);
    expect(rows).toContainEqual(['nvme0n1p2', 'nvme0n1', 'md1']);
    expect(rows).toContainEqual(['md1', 'nvme0n1,nvme1n1', '']);
    expect(rows).toContainEqual(['sda', 'sda', 'data']);
    expect(rows).toContainEqual(['data/pg', 'sda', '']);
    expect(rows).toHaveLength(12);
  });

  it('tells an array below a volume group from the group, and names what is needed', () => {
    const rows = new Map(thingRows(surveyOf('mixed')).map((r) => [r.thing.name, r]));
    expect(rows.get('sda')?.partOf).toBe('data');
    expect(rows.get('md127')?.partOf).toBe('vgmail');
    expect(rows.get('vgmail/mail')?.disks.map((d) => d.name)).toEqual(['sda', 'sdb']);
    expect(rows.get('sdg2')?.needs).toEqual(['vda1']);
  });

  it('says in words what is no file system', () => {
    expect([holdsText('LVM2_member'), holdsText('bytes'), holdsText(''), holdsText('ext4')]).toEqual([
      'part of a volume group',
      'bytes nobody knows',
      'nothing',
      null,
    ]);
  });
});

describe('a disk', () => {
  it('goes by its serial number, in capitals as on its label', () => {
    expect(surveyOf('data').disks.map(diskSerial)).toEqual(['S4GENA0M100001', 'S4GENA0M100002', 'V1G0AAAA']);
    const disk = surveyOf('data').disks[0]!;
    expect(diskSerial({ ...disk, id: { kind: 'wwid-naa', value: 'naa.5000cca0000000a1' } })).toBe('naa.5000cca0000000a1');
    expect(diskSerial({ ...disk, id: null })).toBe('');
  });
});

it('tells what could not be told from what is only odd', () => {
  const codes = surveyOf('mixed').notes.map((n) => [n.code, isCannotTell(n)]);
  expect(codes).toEqual([
    ['twice', false],
    ['bytes', true],
    ['tool', true],
    ['unread', true],
    ['aside', false],
  ]);
});
