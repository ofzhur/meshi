// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import type { Account, DiskDecision, DiskItem, DisksAfterwards, HostDetail, HostDisks, HostInstall, Operation, SurveyDisk } from '../api/types';
import { installEntry, looked, ONE_STEP } from '../test/fixtures';
import { createMockState } from '../test/mockApi';
import {
  afterwardsText,
  changedMeanwhile,
  checkHostname,
  clockTime,
  defaultHostname,
  erasesOthers,
  goneSummary,
  INSTALL_GROUPS,
  INSTALL_STEPS,
  installAgainFrom,
  installCancelLabel,
  installCancelSentence,
  installEnd,
  installGroup,
  installKeeps,
  installLabel,
  installProblem,
  installProblems,
  installStaysThere,
  mayHaveWritten,
  mustDecideAgain,
  staysNames,
  systemTitle,
  WRITTEN_GROUP,
  writtenBefore,
} from './install';

const ID = '7q2t9k3x1m5a8';

function op(over: Partial<Operation> = {}): Operation {
  return {
    ...ONE_STEP,
    id: ID,
    action: 'install',
    state: 'Running',
    message: '',
    requestedBy: 'user:anna',
    requestedAt: '2026-12-17T20:30:00Z',
    startedAt: '2026-12-17T20:30:00Z',
    finishedAt: null,
    step: 'wait-image',
    stepIndex: 6,
    stepCount: 13,
    ...over,
  };
}

function decision(over: Partial<DiskDecision> = {}): DiskDecision {
  return {
    way: 'erase',
    allow: 'listed',
    free: false,
    source: 'Person',
    like: '',
    policy: '',
    by: 'user:anna',
    at: '2026-12-17T19:12:00Z',
    expires: null,
    note: '',
    disks: [],
    gone: [],
    stays: [],
    usedBy: '',
    hash: 'b'.repeat(64),
    survey: '',
    words: '',
    loses: true,
    lost: { count: 0, used: 0 },
    kept: 0,
    keepRoot: false,
    problem: '',
    ...over,
  };
}

function item(over: Partial<DiskItem>): DiskItem {
  return {
    key: '', kind: 'volume', role: 'data', system: false, name: '', disks: [], at: '', mounts: [], canErase: false, text: '', holds: 'ext4', closed: false,
    size: 0, used: -1, mounted: false, folders: [], count: 0, ...over,
  };
}

const disk = (key: string, use: 'system' | 'erase' = 'erase') => ({ key, use, text: '' });

describe('the steps of an install', () => {
  it('groups every step once, in their order, with the line before the installer', () => {
    expect(INSTALL_GROUPS.flatMap((g) => g.steps)).toEqual([...INSTALL_STEPS]);
    expect(INSTALL_GROUPS.map((g) => g.label)).toEqual(['looked again', 'rescue system', 'checking the disks', 'installing', 'starting', 'looking after']);
    expect(INSTALL_GROUPS[WRITTEN_GROUP]?.steps).toEqual(['run-installer']);
    expect(installGroup('hold')).toBe(0);
    expect(installGroup('take-decision')).toBe(2);
    expect(installGroup('verify')).toBe(4);
    expect(installGroup('leave-rescue')).toBe(-1);
  });

  it('may have written once the installer started, and while a cleanup that leaves the server in the rescue system runs', () => {
    expect(mayHaveWritten(op({ step: 'take-decision' }))).toBe(false);
    expect(mayHaveWritten(op({ step: 'run-installer' }))).toBe(true);
    expect(mayHaveWritten(op({ step: 'reboot' }))).toBe(true);
    // a cleanup of leave-rescue alone is the one where the disks may have been written
    expect(mayHaveWritten(op({ step: 'leave-rescue', stepIndex: 1, stepCount: 1, cleanup: true }))).toBe(true);
    // one that goes on to start the old system, or to put the hold back, runs where nothing was written:
    // an installer that stopped before it wrote, also after the host got the install's entry
    expect(mayHaveWritten(op({ step: 'leave-rescue', stepIndex: 1, stepCount: 3, cleanup: true }))).toBe(false);
    expect(mayHaveWritten(op({ step: 'boot-back', stepIndex: 2, stepCount: 3, cleanup: true }))).toBe(false);
    expect(mayHaveWritten(op({ step: 'restore-hold', stepIndex: 3, stepCount: 3, cleanup: true }))).toBe(false);
    expect(mayHaveWritten(op({ step: 'restore-hold', stepIndex: 1, stepCount: 1, cleanup: true }))).toBe(false);
    expect(mayHaveWritten(op({ action: 'reboot', step: '' }))).toBe(false);
  });

  it('says what Cancel does on each side of the line', () => {
    expect(installCancelLabel(op(), false)).toBe('Cancel: the old system starts again…');
    expect(installCancelSentence(op(), false)).toBe('Nothing has been written yet: the old system starts again.');
    expect(installCancelLabel(op({ step: 'run-installer' }), false)).toBe('Cancel…');
    expect(installCancelSentence(op({ step: 'run-installer' }), false)).toBe(
      'The disks are half-written: the server stays in the rescue system until you install again or release it.',
    );
  });

  it('promises no old system before the line where an earlier install wrote', () => {
    expect(installCancelLabel(op(), true)).toBe('Cancel…');
    expect(installCancelSentence(op(), true)).toBe(
      'An earlier install wrote to the disks: the server stays in the rescue system until you install again or release it.',
    );
    expect(installCancelSentence(op({ step: 'run-installer' }), true)).toMatch(/^The disks are half-written/);
  });

  it('knows whether the server stays in a rescue system: after the look also of one that keeps the data and went into it from there', () => {
    const at = (runs: string) => ({ rescue: { state: 'NotThere', runs } }) as Pick<HostDetail, 'rescue'>;
    const steps = ['', 'hold', 'check', 'look', 'load-image', 'wait-image', 'check-disks', 'take-decision'];
    const stays = (runs: string, keeps: boolean) => steps.filter((step) => installStaysThere(at(runs), op({ step }), keeps));
    expect(stays('Unknown', true)).toEqual(['load-image', 'wait-image', 'check-disks', 'take-decision']);
    expect(stays('Unknown', false)).toEqual(steps);
    for (const keeps of [true, false]) {
      expect(stays('Rescue', keeps)).toEqual(steps);
      expect(stays('Leaving', keeps)).toEqual([]);
      expect(installStaysThere({ rescue: null }, op({ step: 'wait-image' }), keeps)).toBe(false);
    }
  });

  it('promises no old system where the server was in the rescue system before, or may have been', () => {
    const stays = 'Nothing has been written yet. The server was in the rescue system before, or may have been: meshi does not start it from its disks.';
    expect(installCancelLabel(op(), false, true)).toBe('Cancel…');
    expect(installCancelSentence(op(), false, false, true)).toBe(stays);
    expect(installCancelSentence(op(), false, false, true, true)).toBe(
      'Nothing has been written yet: the server stays in the rescue system. meshi does not start it from its disks.',
    );
    // What was written counts first.
    expect(installCancelSentence(op(), true, false, true)).toMatch(/^An earlier install wrote to the disks/);
    expect(installCancelSentence(op(), true, false, true, true)).toMatch(/^An earlier install wrote to the disks/);
    expect(installCancelSentence(op({ step: 'run-installer' }), false, false, true)).toMatch(/^The disks are half-written/);
  });

  it('sees an earlier write in what an install writes to, or in the earlier installs', () => {
    const halfMessage =
      'Writing had begun: the image could not be fetched to its end. The old system is gone. It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release';
    const half = installEntry({ operationID: 'op-1', state: 'Failed', message: halfMessage });
    const refused = installEntry({ operationID: 'op-2', state: 'Failed', message: 'run-installer failed: the installer stopped before anything was written to the disks' });
    const good = installEntry({ operationID: 'op-0' });
    const written = { operationID: 'op-1', at: null, disks: [] };
    expect(writtenBefore({ installs: [] }, ID, null)).toBe(false);
    expect(writtenBefore({ installs: [] }, ID, written)).toBe(true);
    // what this install writes to is its own
    expect(writtenBefore({ installs: [] }, ID, { ...written, operationID: ID })).toBe(false);
    expect(writtenBefore({ installs: [half] }, ID, { ...written, operationID: ID })).toBe(true);
    // one that wrote nothing in between changes nothing; one that went through does
    expect(writtenBefore({ installs: [half, refused] }, ID, null)).toBe(true);
    expect(writtenBefore({ installs: [half, good] }, ID, null)).toBe(false);
    expect(writtenBefore({ installs: [good, refused] }, ID, null)).toBe(false);
    // one whose end was not recorded, and a message that may have lost its end, may have written
    expect(writtenBefore({ installs: [installEntry({ operationID: 'op-1', state: 'Running' })] }, ID, null)).toBe(true);
    expect(writtenBefore({ installs: [installEntry({ operationID: 'op-1', state: 'Failed', message: 'x'.repeat(1024) })] }, ID, null)).toBe(true);
    // the dialog asks before there is an operation
    expect(writtenBefore({ installs: [half] }, '', null)).toBe(true);
    expect(writtenBefore({ installs: [] }, '', written)).toBe(true);
  });

  it('takes what an install that went through wrote for its new system, as the host controller does', () => {
    // it ended while it looked afterwards: written still names it
    const written = { operationID: 'op-0', at: null, disks: [] };
    expect(writtenBefore({ installs: [installEntry({ operationID: 'op-0' })] }, ID, written)).toBe(false);
    expect(writtenBefore({ installs: [installEntry({ operationID: 'op-0' })] }, '', written)).toBe(false);
    expect(writtenBefore({ installs: [installEntry({ operationID: 'op-0', state: 'Failed' })] }, ID, written)).toBe(true);
  });

  it('shows times of day in UTC', () => {
    expect(clockTime('2026-12-17T20:41:09Z')).toBe('20:41');
    expect(clockTime(null)).toBe('');
  });
});

describe('the button', () => {
  it('says how many disks the decision erases, and Install where nothing anybody saw is', () => {
    expect(installLabel(null)).toBe('Install');
    expect(installLabel(decision({ disks: [disk('a', 'system'), disk('b'), disk('c'), disk('d')] }))).toBe('Erase 4 disks and install');
    expect(installLabel(decision({ way: 'disks', disks: [disk('a', 'system'), disk('b', 'system')] }))).toBe('Erase 2 disks and install');
    expect(installLabel(decision({ way: 'disks', disks: [disk('a', 'system')] }))).toBe('Erase 1 disk and install');
    expect(installLabel(decision({ allow: 'ifBlank', disks: [] }))).toBe('Install');
    expect(installLabel(decision({ allow: 'ifOldSystem', disks: [] }))).toBe('Erase the disks and install');
    expect(installLabel(decision({ allow: 'anything', disks: [] }))).toBe('Erase the disks and install');
  });
});

describe('the host name', () => {
  it('takes labels of a-z, 0-9 and "-" joined by dots', () => {
    expect(checkHostname('web-01')).toBeNull();
    expect(checkHostname('web-01.example.com')).toBeNull();
    expect(checkHostname('')).toBe('is required');
    expect(checkHostname('web-01.example.com.')).toBe('must not end with a dot');
    expect(checkHostname('web..example.com')).toMatch(/empty part/);
    expect(checkHostname('Web-01')).toMatch(/a-z, 0-9/);
    expect(checkHostname('-web')).toMatch(/starts or ends with "-"/);
    expect(checkHostname('web_01')).toMatch(/a-z, 0-9/);
    expect(checkHostname('a'.repeat(64))).toMatch(/longer than 63/);
    expect(checkHostname(`${'a'.repeat(63)}.`.repeat(4) + 'com')).toMatch(/at most 253/);
  });

  it("starts from the server's name where it passes", () => {
    expect(defaultHostname({ serverName: 'worker-07' })).toBe('worker-07');
    expect(defaultHostname({ serverName: 'Worker 07' })).toBe('');
  });
});

describe('the system', () => {
  it("names a profile's os as people do", () => {
    expect(systemTitle('debian-13')).toBe('Debian 13');
    expect(systemTitle('ubuntu-26.04')).toBe('Ubuntu 26.04');
    expect(systemTitle('archlinux')).toBe('Arch Linux');
    expect(systemTitle('rocky-10')).toBe('Rocky 10');
    expect(systemTitle('Something else')).toBe('Something else');
  });
});

describe('what is gone', () => {
  // As the API lists them for fsn-worker-02 of the dev server, erased: the arrays' partitions carry Debian 13, the disk
  // sda the volume group, and each item has ump's sentence.
  const carrier = (name: string, kind: string, what: string, system: boolean) =>
    item({ kind, role: 'carrier', system, name, holds: '', text: `${name}: a part of ${what}` });
  const data = [
    ...['nvme0n1p1 on S4GENA0M100001', 'nvme0n1p2 on S4GENA0M100001', 'nvme1n1p1 on S4GENA0M100002', 'nvme1n1p2 on S4GENA0M100002'].map((n) =>
      carrier(n, 'partition', 'an array', true),
    ),
    carrier('sda on V1G0AAAA', 'whole-disk', 'a volume group', false),
    item({ name: 'data/pg', used: 280e9, text: 'data/pg: xfs at /var/lib/postgresql, 280 GB used' }),
    item({ name: 'data/backup', used: 450e9, text: 'data/backup: ext4 at /srv/backup, 450 GB used' }),
    item({ name: 'data/media', used: 9_610_596_992, text: 'data/media: ext4, 9.6 GB used' }),
    item({ name: 'data/vault', role: 'closed', closed: true, text: 'data/vault: encrypted, locked: cannot tell what is in it' }),
    item({ name: 'data/vm1', used: 19_805_296_960, text: 'data/vm1: ext4, 20 GB used' }),
    item({ kind: 'array', role: 'boot', system: true, name: 'md0', used: 98_304_000, text: 'md0: a boot partition at /boot' }),
    item({ kind: 'array', role: 'system', system: true, name: 'md1', used: 12e9, text: 'Debian 13 on md1, 12 GB used' }),
  ];
  // hel-ci-01: an old system alone, on partitions that ump names with their disk
  const oldSystem = [
    item({ kind: 'partition', role: 'boot', system: true, name: 'nvme0n1p1 on S4GENA0M200001', text: 'nvme0n1p1 on S4GENA0M200001: a boot partition at /boot/efi' }),
    item({ kind: 'partition', role: 'system', system: true, name: 'nvme0n1p3 on S4GENA0M200001', used: 3_100_000_256, text: 'Debian 12 on nvme0n1p3 on S4GENA0M200001, 3.1 GB used' }),
  ];

  it('counts the data by kind with its size, leaves out what carries it, and names the systems by the look', () => {
    expect(goneSummary(data, looked('data').answer.survey)).toEqual({ data: '5 volumes, about 759 GB', systems: ['Debian 13'] });
    expect(goneSummary(oldSystem, looked('old-system').answer.survey)).toEqual({ data: '', systems: ['Debian 12'] });
    expect(goneSummary([], null)).toEqual({ data: '', systems: [] });
  });

  it("names a system by its root's name where the look does not name it, never by ump's sentence", () => {
    expect(goneSummary(oldSystem, null)).toEqual({ data: '', systems: ['nvme0n1p3 on S4GENA0M200001'] });
    expect(goneSummary(oldSystem, looked('data').answer.survey).systems).toEqual(['nvme0n1p3 on S4GENA0M200001']);
  });

  it('counts what is gone where it is neither a system nor data', () => {
    expect(goneSummary(oldSystem.slice(0, 1), null)).toEqual({ data: '1 thing', systems: [] });
    // more than a look lists: one item stands for them
    expect(goneSummary([item({ kind: '', role: '', count: 40, text: 'a pool with 40 volumes. All of them would be lost' })], null)).toEqual({
      data: '40 things',
      systems: [],
    });
  });

  it('keeps by name what holds something of its own', () => {
    expect(staysNames(data.slice(4, 7))).toEqual(['data/pg', 'data/backup']);
    expect(staysNames([item({ kind: 'volume', role: 'empty', name: 'fast/vm2' }), item({ kind: 'volume', role: 'swap', name: 'data/swap' })])).toEqual([]);
  });
});

describe('whether the disks changed while the dialog was open', () => {
  const answer = (d: DiskDecision | null, reason = 'Decided', word = 'has-data'): HostDisks =>
    ({ decision: d, condition: { status: 'False', reason, message: '' }, survey: { word } }) as unknown as HostDisks;
  it('compares the decision that was seen with the one that is there', () => {
    const seen = decision();
    expect(changedMeanwhile(answer(seen), seen)).toBe('');
    expect(changedMeanwhile(answer(decision({ hash: 'c'.repeat(64), by: 'user:bob' })), seen)).toBe('bob decided something else meanwhile.');
    expect(changedMeanwhile(answer(null), seen)).toBe('The decision was taken back meanwhile.');
    expect(changedMeanwhile(answer(seen, 'Changed'), seen)).toBe('A new look found what the decision does not cover.');
    expect(changedMeanwhile(answer(seen, 'RunOut'), seen)).toBe('The decision ran out meanwhile.');
    expect(changedMeanwhile(null, seen)).toBe('');
  });

  it('notices on disks that looked empty a decision or a new look', () => {
    expect(changedMeanwhile(answer(null, 'Blank', 'blank'), null)).toBe('');
    expect(changedMeanwhile(answer(decision(), 'Decided', 'blank'), null)).toBe('anna decided about its disks meanwhile.');
    expect(changedMeanwhile(answer(null, 'Undecided', 'has-data'), null)).toBe('A new look found something on its disks.');
  });
});

describe('how an install ended', () => {
  const after = (result: DisksAfterwards['result'], missing: string[] = []): DisksAfterwards => ({ operationID: ID, at: null, result, missing });
  const failed = (message: string) => op({ state: 'Failed', message, step: '', stepIndex: 0, stepCount: 0 });

  it('by its state, its entry, its message and the look afterwards', () => {
    const written = { installs: [installEntry({ operationID: ID, state: 'Failed' })] };
    expect(installEnd(op(), written, null)).toBeNull();
    expect(installEnd(op({ action: 'reboot', state: 'Failed' }), written, null)).toBeNull();
    expect(installEnd(failed('Nothing was written and worker-07 was not restarted.'), { installs: [] }, null)).toBe('not-installed');
    expect(
      installEnd(
        failed(
          'Writing had begun: the image could not be fetched to its end. The old system is gone. It waits in the rescue system; cleanup: done; the disks may be half-written: install again, or release',
        ),
        written,
        null,
      ),
    ).toBe('half-written');
    expect(
      installEnd(
        failed('The new system is installed, but worker-07 started the old one from V1G0CCCC. Nothing is lost; cleanup: done; the disks may be half-written: install again, or release'),
        written,
        null,
      ),
    ).toBe('old-system');
    // the entry comes before the installer starts: one that stopped before it wrote wrote nothing
    expect(installEnd(failed('run-installer failed: the installer stopped before anything was written to the disks; cleanup: done'), written, null)).toBe(
      'not-installed',
    );
    expect(installEnd(failed('run-installer failed: could not fetch install.sh; cleanup: done'), written, null)).toBe('not-installed');
    // a message so long that its end may be cut: it cannot tell that nothing was written
    expect(installEnd(failed(`run-installer failed: ${'x'.repeat(4096)}`), written, null)).toBe('half-written');
    const good = { installs: [installEntry({ operationID: ID })] };
    expect(installEnd(op({ state: 'Succeeded' }), good, after('Passed'))).toBe('installed');
    const vm1 = ['data/vm1 was to stay, and it is not there'];
    expect(installEnd(op({ state: 'Succeeded' }), good, after('Failed', vm1))).toBe('missing');
    // a look after another installation says nothing of this one
    expect(installEnd(op({ state: 'Succeeded' }), good, { ...after('Failed', vm1), operationID: 'other' })).toBe('installed');
    // cancelled while it looked afterwards: the new system answered, and its entry says that it is installed
    const looking = failed('look-after of install failed: cancelled by user:anna; cleanup: done');
    expect(installEnd(looking, good, null)).toBe('installed');
    expect(installEnd(looking, good, after('Failed', vm1))).toBe('missing');
  });

  it('fills in, to install again, the install that may have half-written the disks', () => {
    const note = '; cleanup: done; the disks may be half-written: install again, or release';
    const own = installEntry({ operationID: ID, state: 'Failed', message: `Writing had begun${note}` });
    const earlier = installEntry({ operationID: 'op-1', state: 'Failed', message: `Writing had begun${note}` });
    const half = failed(`Writing had begun${note}`);
    expect(installAgainFrom(half, { installs: [earlier, own] }, installEnd(half, { installs: [earlier, own] }, null))).toBe(own);
    // ended before its installer, with no entry of its own: the earlier one
    const before = failed(`wait-image of install failed: cancelled by user:anna${note}`);
    expect(installEnd(before, { installs: [earlier] }, null)).toBe('not-installed');
    expect(installAgainFrom(before, { installs: [earlier] }, 'not-installed')).toBe(earlier);
    // nothing written by anybody: the person starts afresh
    const clean = failed('wait-image of install failed: cancelled by user:anna; cleanup: done');
    expect(installAgainFrom(clean, { installs: [earlier] }, 'not-installed')).toBeUndefined();
    const refused = failed('run-installer failed: the installer stopped before anything was written to the disks; cleanup: done');
    const entry = installEntry({ operationID: ID, state: 'Failed', message: refused.message });
    expect(installAgainFrom(refused, { installs: [entry] }, 'not-installed')).toBeUndefined();
  });

  it("counts an operation's message as cut by its bytes, as the host controller cuts it after the note", () => {
    const written = { installs: [installEntry({ operationID: ID, state: 'Failed' })] };
    const refused = (n: number, c = 'x') =>
      `run-installer failed: the installer stopped before anything was written to the disks (exit status 2): ${c.repeat(n)}; the server stays in UMP's rescue system; cleanup: done`;
    const bytes = (m: string) => new TextEncoder().encode(m).length;
    // longer than a host's entry keeps, far shorter than an operation's message: it says that nothing was written
    const long = refused(1100);
    expect([...long].length).toBeGreaterThan(1024);
    expect(installEnd(failed(long), written, null)).toBe('not-installed');
    // 4096 bytes less the note's 58: the note would still fit
    const fits = refused(4038 - bytes(refused(0)));
    expect(bytes(fits)).toBe(4038);
    expect(installEnd(failed(fits), written, null)).toBe('not-installed');
    // one byte more, and the note may have been cut away
    expect(installEnd(failed(`${fits}x`), written, null)).toBe('half-written');
    // characters of several bytes count as such
    const wide = refused(2000, 'ü');
    expect([...wide].length).toBeLessThan(4038);
    expect(bytes(wide)).toBeGreaterThan(4038);
    expect(installEnd(failed(wide), written, null)).toBe('half-written');
    // the host's entry of the same install is cut at 1024 characters, and cannot tell: the next install stays on the safe side
    const entry = installEntry({ operationID: ID, state: 'Failed', message: [...long].slice(0, 1024).join('') });
    expect(writtenBefore({ installs: [entry] }, 'op-2', null)).toBe(true);
  });

  it('says what the look afterwards found, in words', () => {
    const kept = installEntry({ operationID: ID, way: 'disks' });
    const erased = installEntry({ operationID: ID, way: 'erase' });
    const none = { text: '', missing: [] };
    expect(afterwardsText(after('Passed'), kept)).toEqual({ text: 'Everything that was to stay is there.', missing: [] });
    expect(afterwardsText(after('Passed'), erased)).toEqual(none);
    // ump's sentences, which name what the server has: the page puts each in a <bdi>
    const missing = ['data/vm1 was to stay, and it is not there', '"backup" on V1G0CCCC was to stay, and it is not there'];
    expect(afterwardsText(after('Failed', missing), kept)).toEqual({ text: 'Not mounted or not there:', missing });
    // why nobody could look stands in the message: the new system let nobody in, the look failed, or the decision was removed
    expect(afterwardsText(after('NotLooked'), kept)).toEqual({ text: 'Nobody could look whether what was to stay is there; the message says why.', missing: [] });
    expect(afterwardsText(after('NotLooked'), erased)).toEqual(none);
    expect(afterwardsText(null, kept)).toEqual(none);
    expect(afterwardsText(after('Passed'), undefined)).toEqual(none);
  });
});

describe('why a host takes no install', () => {
  const state = createMockState();
  const host = state.hosts.find((h) => h.name === 'robot-main-2345678') as HostDetail;
  const robot = state.accounts.find((a) => a.name === 'robot-main') as Account;
  const held = (reason: string) => ({ reason, operationID: 'r1', by: 'user:bob', at: '2026-12-12T10:00:00Z', note: '' });
  const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };
  const cloud = { ...robot, type: 'hetzner-cloud' };
  const cases: { name: string; host?: Partial<HostDetail>; account?: Account; canWriteAccount?: boolean; want: RegExp | null }[] = [
    { name: 'nothing in the way', account: robot, want: null },
    { name: 'the account not read yet', want: null },
    { name: 'an operation running', host: { lastOperation: op() }, account: robot, want: /^An operation is running on this host$/ },
    { name: 'claimed', host: { phase: 'Claimed', consumer }, account: robot, want: /^Never on a claimed host, also not with force$/ },
    { name: 'claimed, and missing', host: { phase: 'Missing', consumer }, account: robot, want: /^Never on a claimed host, also not with force$/ },
    { name: 'missing', host: { phase: 'Missing' }, account: robot, want: /does not list the server/ },
    { name: 'left alone', host: { phase: 'Held', hold: held('InUse') }, account: robot, want: /^bob left worker-07 alone on 12 Dec(?: 2026)?: it is in use\. Release it first$/ },
    { name: 'held after an install: installed again', host: { phase: 'Held', hold: held('Install') }, account: robot, want: null },
    { name: 'details not read', host: { phase: 'Pending', detailsUpdated: null }, account: robot, want: /details are not read yet/ },
    { name: 'waiting for its acquisition', host: { phase: 'Pending', acquisition: { state: 'waiting', message: '', arrival: '' } }, account: robot, want: /^Acquire it or accept it first/ },
    { name: 'Pending for its disks alone', host: { phase: 'Pending' }, account: robot, want: null },
    { name: 'no rescue system', host: { accountCapabilities: ['inventory', 'power'] }, account: robot, want: /no rescue system meshi can start/ },
    { name: 'a paused account', account: { ...robot, paused: true }, want: /paused/ },
    { name: 'no SSH key', account: { ...robot, inspection: null }, want: /no SSH key/ },
    { name: 'Hetzner Cloud', account: cloud, want: /: turn on "Trust a rescue system's first host key" in the account's settings$/ },
    { name: 'Hetzner Cloud, for an operator', account: cloud, canWriteAccount: false, want: /: an admin can turn on "Trust a rescue system's first host key" in the account's settings$/ },
    { name: 'Hetzner Cloud, allowed', account: { ...cloud, inspection: { ...cloud.inspection!, passwordToNewHostKey: true } }, want: null },
    { name: 'no IPv4 address', host: { ipv4: '' }, account: robot, want: /no IPv4 address/ },
  ];
  for (const c of cases) {
    it(c.name, () => {
      const got = installProblem({ ...host, ...c.host }, c.account, c.canWriteAccount ?? true);
      if (c.want) expect(got).toMatch(c.want);
      else expect(got).toBeNull();
    });
  }
});

describe('an install that keeps the data', () => {
  // the messages as the host controller words them
  const begun = 'Writing had begun: mkfs.ext4 failed. The old root is gone. "system" (1 volume) and "data" (2 volumes) were not touched; cleanup: done; ';
  const HALF = begun + 'the new system may be half-written: install again, or release; the server stays in the rescue system';
  const STARTED =
    'Writing may have begun: the rescue system does not let the installation in. The old root may be gone. "data" (2 volumes) was not touched; cleanup: done; the new system may be half-written: install again, or release; the server was started from its disks meanwhile, and its system runs';
  const LOST = begun + 'the new system may be half-written: decide about its disks again, disk by disk, or release';
  const failed = (message: string) => op({ state: 'Failed', step: '', stepIndex: 0, stepCount: 0, message });

  it('is known by its entry, and before the installer starts by the decision it takes', () => {
    expect(installKeeps({ installs: [] }, op(), decision({ way: 'keep' }))).toBe(true);
    expect(installKeeps({ installs: [] }, op(), decision())).toBe(false);
    expect(installKeeps({ installs: [] }, op(), null)).toBe(false);
    // somebody decided something else after it had ended
    expect(installKeeps({ installs: [installEntry({ operationID: ID, way: 'keep' })] }, op(), decision())).toBe(true);
    expect(installKeeps({ installs: [installEntry({ operationID: ID, way: 'disks' })] }, op(), decision({ way: 'keep' }))).toBe(false);
  });

  it('has a button that says so, whatever disks it writes to', () => {
    expect(installLabel(decision({ way: 'keep', disks: [disk('a', 'system'), disk('b', 'system')] }))).toBe('Replace the system, keep the data');
  });

  it('says what Cancel leaves, and that a server that hangs is not reset', () => {
    expect(installCancelSentence(op({ step: 'look' }), false, true)).toBe(
      'Nothing has been written yet: the old system starts again. A server that hangs while it shuts down is not reset: the message says so then.',
    );
    expect(installCancelSentence(op({ step: 'run-installer' }), false, true)).toBe(
      'The new system may be half-written, and what was to stay is not touched: the server stays in the rescue system until you install again, decide about its disks again, or release it.',
    );
  });

  it('does not say after an earlier install that wrote that the server is in the rescue system, as long as it may be shut down', () => {
    const inRescue = 'An earlier install wrote to the disks: the server stays in the rescue system until you install again or release it.';
    for (const step of ['', 'look', 'enter-provider-rescue']) {
      expect(installCancelSentence(op({ step }), true, true)).toBe(
        'An earlier install wrote to the disks. The server stays as it is, and may stay shut down where this install shut it down: the message says so then.',
      );
      // an install that erases shuts nothing down
      expect(installCancelSentence(op({ step }), true)).toBe(inRescue);
    }
    for (const step of ['load-image', 'check-disks', 'take-decision']) {
      expect(installCancelSentence(op({ step }), true, true)).toBe(inRescue);
    }
    expect(installCancelSentence(op({ step: 'run-installer' }), true, true)).toMatch(/^The new system may be half-written/);
  });

  it('keeps the note of half-written disks where the message goes on about the server', () => {
    const down = 'cancelled: the request was removed while install ran; cleanup: done; the new system may be half-written: install again, or release; the server may be shut down: switch it off at its provider before you install again';
    const installs = [installEntry({ operationID: 'op-0', state: 'Failed', way: 'keep', message: HALF })];
    expect(installEnd(failed(down), { installs }, null)).toBe('not-installed');
    expect(installAgainFrom(failed(down), { installs }, 'not-installed')).toBe(installs[0]);
    const written =
      'cancelled: the request was removed while install ran; cleanup: done; the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release; the server may be shut down: look at it at its provider, and reset it there if nothing runs';
    expect(mustDecideAgain(failed(written))).toBe(true);
    const waits =
      'cancelled: the request was removed while install ran; cleanup: done; the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release; the server stays in the rescue system: a reset starts the new system';
    expect(installEnd(failed(waits), { installs: [installEntry({ operationID: ID, state: 'Failed', way: 'keep', message: waits })] }, null)).toBe('not-seen');
    expect(mustDecideAgain(failed(waits))).toBe(true);
  });

  it('ended half-written by the words for the new system alone, and by a message cut before them', () => {
    const installs = [installEntry({ operationID: ID, state: 'Failed', way: 'keep', message: HALF })];
    expect(installEnd(failed(HALF), { installs }, null)).toBe('half-written');
    expect(installEnd(failed(LOST), { installs }, null)).toBe('half-written');
    expect(installEnd(failed(STARTED), { installs }, null)).toBe('half-written');
    expect(installEnd(failed('run-installer failed: the installer stopped before anything was written to the disks; cleanup: done'), { installs }, null)).toBe('not-installed');
    expect(writtenBefore({ installs }, 'op-2', null)).toBe(true);
    // the note of an install that keeps the data is longer: what may have lost it is shorter
    const longest = '; the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release';
    const cut = 'x'.repeat(4096 - longest.length + 1);
    expect(installEnd(failed(cut), { installs }, null)).toBe('half-written');
    expect(installEnd(failed(cut), { installs: [installEntry({ operationID: ID, state: 'Failed' })] }, null)).toBe('not-installed');
  });

  it('is written completely where it ended after its installer: another decision replaces the new system', () => {
    const done =
      'cancelled: the request was removed while install ran; cleanup: done; the new system is written completely, but meshi did not see it run: look at the server; to install again, decide about its disks again; or release';
    const installs = [installEntry({ operationID: ID, state: 'Failed', way: 'keep', message: done })];
    expect(installEnd(failed(done), { installs }, null)).toBe('not-seen');
    expect(mustDecideAgain(failed(done))).toBe(true);
    expect(installAgainFrom(failed(done), { installs }, 'not-seen')).toBe(installs[0]);
    expect(writtenBefore({ installs }, 'op-2', null)).toBe(true);
  });

  it('needs another decision where the installer no longer knows the old system', () => {
    expect(mustDecideAgain(failed(LOST))).toBe(true);
    expect(mustDecideAgain(failed(HALF))).toBe(false);
    expect(mustDecideAgain({ ...failed(LOST), action: 'reboot' })).toBe(false);
  });
});

describe('an install of Talos', () => {
  const NOTE = 'the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release';
  const failed = (message: string) => op({ state: 'Failed', step: '', stepIndex: 0, stepCount: 0, message });

  it('is written completely where nobody saw it run, and can be installed again with the same decision', () => {
    for (const end of ['', '; the server stays in the rescue system: a reset starts the new system']) {
      const message = `verify of install failed: nothing answers on port 50000; cleanup: done; ${NOTE}${end}`;
      const installs = [installEntry({ operationID: ID, state: 'Failed', profile: 'talos-1.15', system: '', message })];
      expect(installEnd(failed(message), { installs }, null)).toBe('not-seen');
      expect(mustDecideAgain(failed(message))).toBe(false);
      expect(installAgainFrom(failed(message), { installs }, 'not-seen')).toBe(installs[0]);
      expect(writtenBefore({ installs }, 'op-2', null)).toBe(true);
    }
  });

  it('says why nobody could look at its disks afterwards, where something was to stay', () => {
    const afterwards: DisksAfterwards = { operationID: ID, at: null, result: 'NotLooked', missing: [] };
    const talos = (way: HostInstall['way']) => installEntry({ operationID: ID, system: 'Talos (v1.15.0)', way });
    expect(afterwardsText(afterwards, talos('disks')).text).toBe('Talos has no SSH: nobody could look whether what was to stay is there.');
    expect(afterwardsText(afterwards, talos('erase')).text).toBe('');
  });

  it('erases the other disks with the way erase, as far as that touches them', () => {
    const disk = (over: Partial<SurveyDisk> = {}) => ({ ...looked('empty').answer.survey!.disks[0]!, kind: 'nvme' as const, readOnly: false, ...over });
    const erased = { key: 'd', use: 'system' as const, text: '' };
    const listed = (n: number) => decision({ disks: Array.from({ length: n }, () => erased) });
    expect(erasesOthers(listed(2), null)).toBe(true);
    expect(erasesOthers(listed(1), { disks: [disk(), disk({ kind: 'usb' })] })).toBe(false);
    expect(erasesOthers({ ...listed(2), way: 'disks' }, null)).toBe(false);
    // decided without a look, or not at all: what the look saw, if there was one
    const blind = decision({ allow: 'anything' });
    for (const chosen of [null, blind]) {
      expect(erasesOthers(chosen, null)).toBe(true);
      expect(erasesOthers(chosen, { disks: [disk(), disk()] })).toBe(true);
      expect(erasesOthers(chosen, { disks: [disk()] })).toBe(false);
      expect(erasesOthers(chosen, { disks: [disk(), disk({ kind: 'usb' }), disk({ readOnly: true }), disk({ kind: 'volume' })] })).toBe(false);
    }
  });

  it("says a refusal's problems by field, and leaves ump's sentence about a file whole", () => {
    const problems = (message: string, status = 422) => installProblems(new ApiError(status, 'invalid', message));
    const ump = 'the machine configuration: machine.type is neither controlplane nor worker (line 3); cluster.name: is fine; machine: too';
    expect(problems(`machineConfig: ${ump}`)).toEqual({ machineConfig: ump });
    expect(problems('params.hostname: is required; params.networkFromConfig: "no" is not true')).toEqual({
      'params.hostname': 'is required',
      'params.networkFromConfig': '"no" is not true',
    });
    expect(problems('something is wrong: machineConfig: this names no field first')).toEqual({});
    expect(problems('machineConfig: only a 422 names fields', 409)).toEqual({});
  });
});
