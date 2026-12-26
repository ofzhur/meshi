// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Account, InspectionInput } from '../../api/types';
import { NO_KEY, RESCUE_FOR_NEW_ACCOUNTS } from '../../lib/rescueSetting';
import { acquisitionSetting, providerTypes } from '../../test/fixtures';
import {
  acquisitionFormOf,
  acquisitionPatch,
  addFormBody,
  asPreset,
  changedPreset,
  checkAddForm,
  checkInspection,
  checkPassword,
  checkRescue,
  emptyInspection,
  inspectionFormOf,
  inspectionInput,
  newAddForm,
  passwordGoesOut,
  registerKeyPatch,
  rescueLacks,
  startNamespace,
  writableNamespaces,
} from './accountForm';

const info = { defaultNamespace: 'default', namespaces: ['lab', 'default', 'team-b'] };

describe('namespaces for a new account', () => {
  it('offers every known namespace to a principal with accounts.write in all', () => {
    expect(writableNamespaces({ all: true, names: [] }, info)).toEqual(['default', 'lab', 'team-b']);
    expect(writableNamespaces({ all: true, names: [] }, { defaultNamespace: 'meshi', namespaces: [] })).toEqual(['meshi']);
  });

  it('offers only the namespaces where accounts.write is held', () => {
    expect(writableNamespaces({ all: false, names: ['lab'] }, info)).toEqual(['lab']);
  });

  it('starts in the namespace shown, else the default, else the first allowed', () => {
    const all = { all: true, names: [] };
    expect(startNamespace('lab', all, info)).toBe('lab');
    expect(startNamespace('', all, info)).toBe('default');
    const lab = { all: false, names: ['lab', 'team-b'] };
    expect(startNamespace('team-b', lab, info)).toBe('team-b');
    expect(startNamespace('default', lab, info)).toBe('lab');
    expect(startNamespace('', lab, info)).toBe('lab');
    expect(startNamespace('', { all: false, names: ['default', 'lab'] }, info)).toBe('default');
  });
});

describe('the inspection form', () => {
  const saved = { sshKeySecret: 'robot-main-ssh', passwordSet: true, passwordToNewHostKey: false, user: 'admin', port: 2222, auto: true, registerKey: false };

  it('starts from the saved settings without the key or the password', () => {
    const f = inspectionFormOf(saved);
    expect(f).toMatchObject({
      saved: true,
      keyMode: 'keep',
      keySaved: true,
      passwordMode: 'keep',
      passwordSaved: true,
      password: '',
      user: 'admin',
      port: '2222',
      registerKey: false,
    });
    expect(inspectionInput(f)).toEqual({ user: 'admin', port: 2222, auto: true, registerKey: false });
    expect(inspectionFormOf({ ...saved, sshKeySecret: '' })).toMatchObject({ keyMode: 'none', keySaved: false });
    expect(inspectionFormOf(null)).toEqual(emptyInspection());
  });

  it('starts new settings on, not automatic, with a key meshi makes: the key left out of the request', () => {
    const f = emptyInspection();
    expect(f).toMatchObject({ enabled: true, saved: false, keyMode: 'generate', passwordMode: 'set', auto: false });
    expect(checkInspection(f)).toEqual({});
    expect(inspectionInput(f)).toEqual({ user: 'root', port: 22, auto: false, registerKey: true });
  });

  it('sends null for a key or password taken away, and the opt-in only with a password', () => {
    const f = { ...inspectionFormOf(saved), keyMode: 'none' as const, passwordToNewHostKey: true };
    expect(inspectionInput(f)).toEqual({ user: 'admin', port: 2222, auto: true, sshPrivateKey: null, passwordToNewHostKey: true });
    expect(inspectionInput({ ...f, keyMode: 'keep', passwordMode: 'remove' })).toEqual({ user: 'admin', port: 2222, auto: true, password: null, registerKey: false });
    // New settings without a key say so: left out, meshi would make one.
    const add = { ...emptyInspection(), keyMode: 'none' as const, password: 'pw', passwordToNewHostKey: true };
    expect(inspectionInput(add)).toEqual({ user: 'root', port: 22, auto: false, sshPrivateKey: null, password: 'pw', passwordToNewHostKey: true });
    // Saved settings without a key have none to take away.
    expect(inspectionInput(inspectionFormOf({ ...saved, sshKeySecret: '' }))).toEqual({ user: 'admin', port: 2222, auto: true });
  });

  it('shows and sends the opt-in for the password with a password only: one typed later is asked about anew', () => {
    const f = inspectionFormOf({ ...saved, passwordSet: false, passwordToNewHostKey: true });
    expect(f.passwordToNewHostKey).toBe(false);
    expect(inspectionInput({ ...f, passwordToNewHostKey: true })).toEqual({ user: 'admin', port: 2222, auto: true, registerKey: false });
    expect(passwordGoesOut({ ...f, passwordToNewHostKey: true })).toBe(false);
    expect(passwordGoesOut({ ...f, passwordToNewHostKey: true, password: 'pw' })).toBe(true);
  });

  it('keeps the first key of an account at the ISP, a later one as it is saved, and says nothing without a key', () => {
    // New settings, and an account with a password only.
    expect(emptyInspection().registerKey).toBe(true);
    const first = inspectionFormOf({ ...saved, sshKeySecret: '' });
    expect(first.registerKey).toBe(true);
    expect(inspectionInput(first)).not.toHaveProperty('registerKey');
    expect(inspectionInput({ ...first, keyMode: 'existing', existingSecret: 'ops-key' })).toMatchObject({ registerKey: true });
    // A key that is there: what is saved, also when another one replaces it.
    for (const registerKey of [true, false]) {
      const f = inspectionFormOf({ ...saved, registerKey });
      expect(inspectionInput(f)).toMatchObject({ registerKey });
      expect(inspectionInput({ ...f, keyMode: 'paste', sshPrivateKey: 'key' })).toMatchObject({ registerKey });
      expect(inspectionInput({ ...f, keyMode: 'none' })).not.toHaveProperty('registerKey');
    }
  });

  it('turns the registration on with the other settings as they are', () => {
    expect(registerKeyPatch({ ...saved, passwordToNewHostKey: true })).toEqual({
      inspection: { user: 'admin', port: 2222, auto: true, passwordToNewHostKey: true, registerKey: true },
    });
  });

  it('needs a key or a password, and a new password where one replaces the saved one', () => {
    const add = { ...emptyInspection(), keyMode: 'none' as const };
    expect(checkInspection(add)).toEqual({ inspection: 'give a key, a password or both: meshi logs in with one of them' });
    expect(checkInspection({ ...add, password: 'pw' })).toEqual({});
    const edit = { ...inspectionFormOf(saved), passwordMode: 'set' as const };
    expect(checkInspection(edit)).toEqual({ 'inspection.password': 'enter the new password' });
    expect(checkInspection({ ...edit, passwordMode: 'remove' })).toEqual({});
    expect(checkInspection({ ...edit, passwordMode: 'remove', keyMode: 'none' })).toHaveProperty('inspection');
  });

  it('checks a password as the API does, without naming it', () => {
    expect(checkPassword('correct horse battery staple')).toBeNull();
    expect(checkPassword(' spaces at the ends ')).toBeNull();
    expect(checkPassword('line\nbreak')).toBe('must not hold control characters (line breaks, tabs)');
    expect(checkPassword('\ttab')).toBe('must not hold control characters (line breaks, tabs)');
    expect(checkPassword('x'.repeat(1024))).toBeNull();
    expect(checkPassword('x'.repeat(1025))).toBe('must be at most 1024 bytes, not 1025');
    // bytes, not characters
    expect(checkPassword('é'.repeat(513))).toBe('must be at most 1024 bytes, not 1026');
  });
});

describe('what Available means in a new account', () => {
  const type = (name: string) => providerTypes.find((t) => t.name === name)!;
  const form = (name: string, required: boolean) => {
    const f = newAddForm(type(name), 'default', true);
    return { ...f, name: 'new', credentials: { ...f.credentials, token: 't' }, acquisition: { ...f.acquisition, required, preset: false } };
  };

  it('is that its servers wait in the rescue system, unless this meshi does not have hosts examined', () => {
    expect(RESCUE_FOR_NEW_ACCOUNTS).toBe(true);
    expect(newAddForm(type('hetzner-cloud'), 'default', true).acquisition).toEqual({ required: true, acquire: true, newServers: true, trust: false, preset: true });
    expect(newAddForm(type('hetzner-cloud'), 'default', false).acquisition).toEqual({ required: false, acquire: false, newServers: true, trust: false, preset: false });
  });

  it('follows the key as long as nobody gave another answer', () => {
    const preset = newAddForm(type('hetzner-robot'), 'default', true).acquisition;
    expect(asPreset(preset, true).required).toBe(true);
    const without = asPreset(preset, false);
    expect(without).toMatchObject({ required: false, acquire: true });
    // the other box changes nothing of that, and neither does a key that comes later
    const other = changedPreset(without, { ...without, acquire: false });
    expect(asPreset(other, true)).toMatchObject({ required: true, acquire: false });
    // an answer does
    const no = changedPreset(asPreset(preset, true), { ...preset, required: false });
    expect(asPreset(no, true).required).toBe(false);
    const yes = changedPreset(no, { ...no, required: true });
    expect(asPreset(yes, false).required).toBe(true);
  });

  it("leaves the question open for an account without a key, and is in nobody's way there", () => {
    const f = { ...newAddForm(type('hetzner-robot'), 'default', true), name: 'new' };
    const none = { ...f, credMode: 'existing' as const, existingSecret: 's', inspection: { ...f.inspection, enabled: false } };
    expect(checkAddForm(none, type('hetzner-robot'))).toEqual({});
    expect(addFormBody(none, type('hetzner-robot')).acquisition).toEqual({ enabled: true });
  });

  it('is sent as the form shows it, with the trust that it takes on Hetzner Cloud', () => {
    expect(addFormBody(form('hetzner-cloud', false), type('hetzner-cloud')).acquisition).toEqual({ enabled: true, rescue: { required: false } });
    expect(addFormBody(form('hetzner-cloud', true), type('hetzner-cloud')).acquisition).toEqual({
      enabled: true,
      rescue: { required: true, newServers: true, trustFirstHostKey: true },
    });
    expect(addFormBody(form('hetzner-robot', true), type('hetzner-robot')).acquisition).toEqual({ enabled: true, rescue: { required: true, newServers: true } });
  });

  it('takes the acquisition along, which its own box does not show then', () => {
    const f = form('hetzner-robot', true);
    f.acquisition.acquire = false;
    expect(addFormBody(f, type('hetzner-robot')).acquisition).toMatchObject({ enabled: true });
  });

  it('needs a key: without one nobody could say yes, so the question stays open', () => {
    const f = form('hetzner-cloud', true);
    f.inspection = { ...f.inspection, keyMode: 'none', password: 'pw' };
    expect(checkAddForm(f, type('hetzner-cloud'))).toEqual({ 'acquisition.rescue.required': NO_KEY });
    f.acquisition.required = false;
    expect(checkAddForm(f, type('hetzner-cloud'))).toEqual({});
    expect(addFormBody(f, type('hetzner-cloud')).acquisition).toEqual({ enabled: true });
    // No SSH settings at all: no key either.
    const off = { ...form('hetzner-robot', true), credentials: { user: 'u', password: 'p' } };
    off.inspection = { ...off.inspection, enabled: false };
    expect(checkAddForm(off, type('hetzner-robot'))).toMatchObject({ 'acquisition.rescue.required': NO_KEY });
  });

  it('names what the ISP cannot do before the key', () => {
    expect(rescueLacks('no rescue system', false)).toBe('no rescue system');
    expect(rescueLacks('', true)).toBe('');
    expect(checkRescue({ required: false, acquire: true, newServers: true, trust: false }, NO_KEY)).toEqual({});
  });
});

describe('the patch of what Available means in an account', () => {
  type Saved = Pick<Account, 'type' | 'inspection' | 'acquisition'>;
  const inspection = { sshKeySecret: 'k', passwordSet: false, passwordToNewHostKey: false, user: 'root', port: 22, auto: false, registerKey: true };
  const account = (over: Partial<Saved> = {}): Saved => ({ type: 'hetzner-robot', inspection, acquisition: acquisitionSetting(), ...over });
  /** The patch after a change to the form of a saved account. */
  const patch = (saved: Saved, change: Partial<ReturnType<typeof acquisitionFormOf>>, next?: InspectionInput | null, key = true) =>
    acquisitionPatch({ ...acquisitionFormOf(saved), ...change }, saved, next, key);

  it('says nothing where nothing changed, also of a question that nobody answered', () => {
    for (const rescue of [{}, { required: false }, { required: true }]) {
      const enabled = rescue.required === true;
      expect(patch(account({ acquisition: acquisitionSetting({ enabled }, rescue) }), {})).toEqual({});
    }
    // An older meshi's answer.
    expect(patch(account({ acquisition: null }), {})).toEqual({});
    expect(patch(account({ acquisition: { enabled: true, enabledSince: null, notAcquired: 0 } }), {})).toEqual({});
  });

  it('turns it on with the acquisition, and off without touching that', () => {
    expect(patch(account(), { required: true })).toEqual({ acquisition: { enabled: true, rescue: { required: true } } });
    const on = account({ acquisition: acquisitionSetting({ enabled: true }, { required: true }) });
    expect(patch(on, { required: false })).toEqual({ acquisition: { enabled: true, rescue: { required: false } } });
    expect(patch(on, { required: false, acquire: false })).toEqual({ acquisition: { enabled: false, rescue: { required: false } } });
  });

  it('changes the acquisition alone where only that changed', () => {
    expect(patch(account(), { acquire: true })).toEqual({ acquisition: { enabled: true } });
  });

  const cloud = (over: Partial<Saved> = {}) => account({ type: 'hetzner-cloud', ...over });

  it('has a Hetzner Cloud account trust the first host key with it, and leaves that on afterwards', () => {
    expect(patch(cloud(), { required: true })).toEqual({ acquisition: { enabled: true, rescue: { required: true, trustFirstHostKey: true } } });
    const on = cloud({ acquisition: acquisitionSetting({ enabled: true }, { required: true, trustFirstHostKey: true }) });
    expect(patch(on, { required: false })).toEqual({ acquisition: { enabled: true, rescue: { required: false } } });
    expect(patch(on, { required: false, trust: false })).toEqual({ acquisition: { enabled: true, rescue: { required: false, trustFirstHostKey: false } } });
  });

  it('goes by the older setting where that is what trusts, and turns that off with the box', () => {
    const old = cloud({ inspection: { ...inspection, passwordToNewHostKey: true } });
    expect(acquisitionFormOf(old).trust).toBe(true);
    expect(patch(old, {})).toEqual({});
    expect(patch(old, { required: true })).toEqual({ acquisition: { enabled: true, rescue: { required: true } } });
    expect(patch(old, { trust: false })).toEqual({
      inspection: { user: 'root', port: 22, auto: false, passwordToNewHostKey: false, registerKey: true },
    });
    // A save of the SSH settings leaves it out: the newer one takes its place, so that nothing is lost.
    expect(patch(old, {}, { user: 'root', port: 22, auto: true, registerKey: true })).toEqual({
      acquisition: { enabled: false, rescue: { trustFirstHostKey: true } },
    });
    // With a password the box for the password stands for the older setting.
    expect(acquisitionFormOf(cloud({ inspection: { ...inspection, passwordSet: true, passwordToNewHostKey: true } })).trust).toBe(false);
  });
});
