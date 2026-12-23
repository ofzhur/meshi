// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The state of the login dialog (LoginDialog.tsx): its form, its checks and
// its request, what the server's host key means, and what the button says.

import type { HostKeyAnswer, HostLogin, HostLoginInput, LoginAuth } from '../../api/types';
import { checkPassword, checkPrivateKey } from '../accounts/accountForm';

export interface LoginForm {
  auth: LoginAuth;
  user: string;
  port: string;
  /** Write-only: never filled from the host. */
  password: string;
  sshPrivateKey: string;
}

/** The form of a host: its own login, else a password for root on port 22, as an ISP hands a server over. */
export function loginFormOf(login: HostLogin | null): LoginForm {
  return { auth: login?.auth ?? 'Password', user: login?.user ?? 'root', port: String(login?.port ?? 22), password: '', sshPrivateKey: '' };
}

/** The port that was typed; null for what is no port. */
export function portOf(text: string): number | null {
  const port = /^\d{1,5}$/.test(text.trim()) ? Number(text.trim()) : 0;
  return port >= 1 && port <= 65535 ? port : null;
}

/** The problem of a user name; null for one the API takes. */
function checkUser(user: string): string | null {
  if (!user) return 'enter the user to log in as';
  if ([...user].length > 64) return 'must be at most 64 characters';
  // eslint-disable-next-line no-control-regex
  return /[\s\u0000-\u001f\u007f-\u009f]/.test(user) ? 'is not a login name' : null;
}

/** The form's problems by the API's field names, in the order of the form. */
export function checkLoginForm(f: LoginForm): Record<string, string> {
  const problems: [string, string | null][] = [
    ['user', checkUser(f.user.trim())],
    ['port', portOf(f.port) === null ? 'must be between 1 and 65535' : null],
    ['password', f.auth !== 'Password' ? null : f.password ? checkPassword(f.password) : 'enter the password'],
    ['sshPrivateKey', f.auth !== 'Key' ? null : checkPrivateKey(f.sshPrivateKey)],
  ];
  return Object.fromEntries(problems.filter((p): p is [string, string] => p[1] !== null));
}

/** The request of a checked form for a host key; "" for none, which a password cannot do without. */
export function loginInput(f: LoginForm, hostKey: string): HostLoginInput {
  return {
    auth: f.auth,
    user: f.user.trim(),
    port: portOf(f.port) ?? 22,
    // As typed: spaces at its ends are part of it.
    ...(f.auth === 'Password' ? { password: f.password } : {}),
    ...(f.auth === 'Key' ? { sshPrivateKey: f.sshPrivateKey.trim() + '\n' } : {}),
    ...(hostKey ? { hostKey } : {}),
  };
}

/**
 * What the dialog knows of the server's host key: being read, not read,
 * read and known to nobody (new), the one meshi knows (known), or another
 * than that (changed).
 */
export type KeyView =
  | { state: 'reading' }
  | { state: 'unread'; problem: string }
  | { state: 'new' | 'known' | 'changed'; hostKey: string; keyType: string; known: string };

export function keyViewOf(answer: HostKeyAnswer): KeyView {
  const { hostKey, keyType, known, problem } = answer;
  if (!hostKey) return { state: 'unread', problem: problem || 'the server did not show one' };
  return { state: !known ? 'new' : known === hostKey ? 'known' : 'changed', hostKey, keyType, known };
}

export interface SaveButton {
  label: string;
  off: boolean;
  /** Whether meshi is asked to log in once the login is saved: the label says so. */
  logsIn: boolean;
  /** Why it is off, where the text about the host key does not say so. */
  reason?: string;
}

/**
 * The button that saves, which is also the consent to the host key it is
 * pressed for. trusted says whether the person ticked that another key
 * than the known one is right; canOperate whether they may have meshi log
 * in (hosts.operate).
 */
export function saveButton(view: KeyView, auth: LoginAuth, trusted: boolean, canOperate: boolean): SaveButton {
  const trust = { label: `Trust this key and ${canOperate ? 'log in' : 'save'}`, logsIn: canOperate };
  const save = { label: canOperate ? 'Save and log in' : 'Save', logsIn: canOperate };
  switch (view.state) {
    case 'reading':
      return { ...save, off: true };
    case 'unread':
      // A server that shows no key lets nobody in now either: the login is only stored.
      return auth === 'Password' ? { ...save, off: true, reason: "A password needs the server's host key" } : { label: 'Save', off: false, logsIn: false };
    case 'new':
      return { ...trust, off: false };
    case 'known':
      return { ...save, off: false };
    case 'changed':
      return { ...trust, off: !trusted };
  }
}
