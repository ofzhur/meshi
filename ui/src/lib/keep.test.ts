// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { DiskItem, SurveyNote } from '../api/types';
import { itemWords, keepImpossible, keepNotes, keepPreselected, keepWish, mountedAt, showsStaying } from './keep';

function item(over: Partial<DiskItem>): DiskItem {
  return {
    key: '',
    kind: 'volume',
    role: 'data',
    system: false,
    name: '',
    disks: ['d1'],
    at: '',
    mounts: [],
    canErase: false,
    text: '',
    holds: 'ext4',
    closed: false,
    size: 0,
    used: -1,
    mounted: false,
    folders: [],
    count: 0,
    ...over,
  };
}

const note = (code: string, key: string, text: string): SurveyNote => ({ code, key, text });

describe('whether the data can be kept', () => {
  it('names the volumes to format in one order, so that a wish is asked once', () => {
    expect(keepWish({ root: '', keepRoot: false, format: ['t9', 't8'] })).toEqual({ way: 'keep', allow: 'listed', keep: { root: '', keepRoot: false, format: ['t8', 't9'] } });
  });

  it("is impossible for ump's reason, but not for what the person can answer", () => {
    const problem = (field: string, text: string) => ({ problems: [{ field, key: '', text }] });
    expect(keepImpossible({ problems: [] })).toBe('');
    expect(keepImpossible(problem('way', 'no old system was found'))).toBe('no old system was found');
    expect(keepImpossible(problem('keep.root', 'two old systems: pick the one to replace'))).toBe('');
    expect(keepImpossible(problem('keep.format[0]', 'data/vault is encrypted or not active: ump does not format it'))).toBe('');
    // the old system's files can stay where the root cannot be formatted
    expect(
      keepImpossible(
        problem('way', "the old root is a btrfs over 2 disks: it cannot be formatted on one of them. Keep the old system's files, or choose disk by disk"),
      ),
    ).toBe('');
  });

  it('is chosen by itself only where something looks like data, or cannot be told', () => {
    const plan = { problems: [], kept: 3 };
    expect(keepPreselected({ word: 'has-data' }, plan)).toBe(true);
    expect(keepPreselected({ word: 'cannot-tell' }, plan)).toBe(true);
    expect(keepPreselected({ word: 'old-system' }, plan)).toBe(false);
    expect(keepPreselected({ word: 'has-data' }, { ...plan, kept: 0 })).toBe(false);
    expect(keepPreselected({ word: 'has-data' }, { ...plan, problems: [{ field: 'keep.root', key: '', text: 'two old systems: pick the one to replace' }] })).toBe(false);
  });
});

describe('the lines of the columns', () => {
  it("have the name once, beside ump's words or in them", () => {
    expect(itemWords({ name: 'data/pg', text: 'data/pg: xfs at /var/lib/postgresql, 280 GB used' })).toEqual({ name: 'data/pg', text: 'xfs at /var/lib/postgresql, 280 GB used' });
    expect(itemWords({ name: 'md1', text: 'Debian 13 on md1, 12 GB used' })).toEqual({ name: '', text: 'Debian 13 on md1, 12 GB used' });
    expect(itemWords({ name: 'md1', text: 'something else' })).toEqual({ name: 'md1', text: 'something else' });
    expect(itemWords({ name: '', text: '12 more' })).toEqual({ name: '', text: '12 more' });
  });

  it('leave out what only carries something listed beside it', () => {
    expect(showsStaying(item({ role: 'data' }))).toBe(true);
    expect(showsStaying(item({ role: 'system' }))).toBe(true);
    expect(showsStaying(item({ role: 'carrier', holds: 'LVM2_member' }))).toBe(false);
    expect(showsStaying(item({ role: 'carrier', holds: 'crypto_LUKS', closed: true }))).toBe(true);
    expect(showsStaying(item({ role: 'swap' }))).toBe(false);
    expect(showsStaying(item({ role: 'boot', holds: 'bytes' }))).toBe(false);
    expect(showsStaying(item({ role: 'boot', holds: 'vfat' }))).toBe(true);
    expect(showsStaying(item({ role: 'empty', count: 12 }))).toBe(true);
  });

  it("say where the new system has what stays, where ump's words do not", () => {
    expect(mountedAt({ text: 'data/pg: xfs at /srv, 280 GB used', mounts: [{ at: '/srv', was: '', needs: '' }] })).toEqual([]);
    expect(mountedAt({ text: 'data/pg: xfs at /srv/pg, 280 GB used', mounts: [{ at: '/srv', was: '', needs: '' }] })).toEqual(['at /srv']);
    expect(mountedAt({ text: 'data/var: ext4 at /var, 2 GB used', mounts: [{ at: '/var.old', was: '/var', needs: '' }] })).toEqual(['was at /var, found at /var.old']);
    expect(mountedAt({ text: 'data/vault: encrypted, locked', mounts: [{ at: '/srv/vault', was: '', needs: 'unlock' }] })).toEqual(['at /srv/vault once somebody opens it']);
    expect(mountedAt({ text: 'data/media: ext4', mounts: [] })).toEqual([]);
  });
});

describe('the footnotes', () => {
  const root = item({ key: 't1', role: 'system', name: 'md1', folders: ['/srv'] });
  const lost = item({ key: 't5', name: 'vm.img', disks: [] });
  const pg = item({ key: 't2', name: 'data/pg' });
  const variable = item({ key: 't3', name: 'data/var', mounts: [{ at: '/var.old', was: '/var', needs: '' }] });
  const vault = item({ key: 't4', role: 'closed', closed: true, name: 'data/vault' });

  it("stand at what ump's warnings are about, and leave out what the lists say", () => {
    const got = keepNotes(
      [root, lost],
      [pg, variable, vault],
      [
        note('no-backup', '', 'Keeping data is no backup'),
        note('lost', 't1', '/srv (96 MB) is on the old root and is lost with it'),
        note('room', 't1', "The old system's files stay in the root, and the new system needs its own size"),
        note('moved', 't3', '/var is on a volume of its own: it stays and is found at /var.old'),
        note('disk', 't5', 'Nobody can tell where vm.img lies: it is lost if that is replaced or formatted'),
        note('not-mounted', 't2', 'data/pg is mounted at /mnt now, and the old fstab does not say so'),
        note('old-system', 't9', 'Another old system stays on sdb1 (Debian 11). The server may start that one'),
      ],
    );
    expect(got.gone).toEqual([[], [1]]);
    expect(got.stays).toEqual([[2], [], [3]]);
    expect(got.notes).toEqual([
      'Nobody can tell where vm.img lies: it is lost if that is replaced or formatted',
      'data/pg is mounted at /mnt now, and the old fstab does not say so',
      'It stays locked. The new system does not open it.',
    ]);
    // what is about nothing shown stands by itself
    expect(got.general).toEqual(['Keeping data is no backup', 'Another old system stays on sdb1 (Debian 11). The server may start that one']);
  });

  it('say a folder is lost where the list of what goes does not', () => {
    expect(keepNotes([{ ...root, folders: [] }], [], [note('lost', 't1', '/srv (96 MB) is on the old root and is lost with it')]).notes).toEqual([
      '/srv (96 MB) is on the old root and is lost with it',
    ]);
  });

  it('note the locked things of a saved decision, one text for all of them', () => {
    const got = keepNotes([], [{ ...vault, key: '' }, { ...pg, key: '' }, { ...vault, key: '', name: 'data/safe' }], []);
    expect(got).toEqual({ gone: [], stays: [[1], [], [1]], notes: ['It stays locked. The new system does not open it.'], general: [] });
  });
});
