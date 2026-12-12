// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Codes of two-factor authentication: what a code field takes, and the
// file of recovery codes.

/** A code as typed: spaces and dashes dropped ("123 456" -> "123456"). */
export function cleanCode(s: string): string {
  return s.replace(/[\s-]/g, '');
}

/** Says whether s is the 6 digits of an authenticator app's code. */
export function isTotpCode(s: string): boolean {
  return /^\d{6}$/.test(s);
}

/** The secret in groups of four, for typing it in: "JBSW Y3DP EHPK 3PXP". */
export function groupSecret(secret: string): string {
  return (
    secret
      .replace(/\s+/g, '')
      .match(/.{1,4}/g)
      ?.join(' ') ?? ''
  );
}

/** The text of the recovery codes' file. */
export function recoveryCodesFile(codes: readonly string[], account: string | null, host: string): string {
  const who = account ? ` for ${account}` : '';
  return [
    `meshi recovery codes${who} (${host})`,
    'Each code signs you in once, in place of a code from your authenticator app.',
    '',
    ...codes,
    '',
  ].join('\n');
}

/** Saves text as a file in the browser's downloads. */
export function downloadText(name: string, text: string): void {
  const a = document.createElement('a');
  const blobURL = typeof URL.createObjectURL === 'function';
  const url = blobURL
    ? URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }))
    : `data:text/plain;charset=utf-8,${encodeURIComponent(text)}`;
  a.href = url;
  a.download = name;
  a.rel = 'noopener';
  document.body.appendChild(a);
  a.click();
  a.remove();
  if (blobURL) setTimeout(() => URL.revokeObjectURL(url), 0);
}
