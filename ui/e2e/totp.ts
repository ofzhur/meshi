// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// TOTP codes for the sign-in suites, as an authenticator app computes
// them (RFC 6238: HMAC-SHA1, 6 digits, 30-second steps), and the dev
// server's seeds.
//
// meshi takes a code of the step before or after the current one too,
// but never a step at or before the last one it took for the user
// (replay protection). freshCode remembers the steps it handed out, per
// server and seed, in a file under Playwright's output directory, so a
// retry in a new worker does not send a step again; when no step is left
// in the window it waits for the next step.

import { createHash, createHmac } from 'node:crypto';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname } from 'node:path';
import { inUI } from './env';

export const PERIOD_MS = 30_000;
export const DIGITS = 6;

const ALPHABET = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';

/** Base32 (RFC 4648, no padding) as authenticator apps take it; spaces are ignored. */
export function decodeBase32(text: string): Buffer {
  const s = text.replace(/[\s=]/g, '').toUpperCase();
  const out: number[] = [];
  let bits = 0;
  let value = 0;
  for (const c of s) {
    const i = ALPHABET.indexOf(c);
    if (i < 0) throw new Error('the TOTP secret is not base32');
    value = (value << 5) | i;
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      out.push((value >> bits) & 0xff);
    }
  }
  return Buffer.from(out);
}

export function encodeBase32(data: Uint8Array): string {
  let out = '';
  let bits = 0;
  let value = 0;
  for (const b of data) {
    value = (value << 8) | b;
    bits += 8;
    while (bits >= 5) {
      bits -= 5;
      out += ALPHABET[(value >> bits) & 31];
    }
  }
  if (bits > 0) out += ALPHABET[(value << (5 - bits)) & 31];
  return out;
}

/** The step of a time in ms since the epoch. */
export function stepAt(ms: number): number {
  return Math.floor(ms / PERIOD_MS);
}

/** The code of a step for a base32 secret. */
export function codeAt(secret: string, step: number): string {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(step));
  const mac = createHmac('sha1', decodeBase32(secret)).update(counter).digest();
  const offset = mac[mac.length - 1]! & 0x0f;
  const n = (mac.readUInt32BE(offset) & 0x7fffffff) % 10 ** DIGITS;
  return String(n).padStart(DIGITS, '0');
}

/**
 * The TOTP secret of a local user of hack/devserver --auth=all: base32
 * of the first 20 bytes of SHA-256("meshi dev server totp\0" + name).
 */
export function devSeed(name: string): string {
  const sum = createHash('sha256').update(`meshi dev server totp\x00${name}`).digest();
  return encodeBase32(sum.subarray(0, 20));
}

// The steps handed out, by server and a hash of the secret.
const STEPS_FILE = inUI('test-results/servers/totp-steps.json');

function readSteps(): Record<string, number> {
  try {
    return JSON.parse(readFileSync(STEPS_FILE, 'utf8')) as Record<string, number>;
  } catch {
    return {};
  }
}

function writeSteps(steps: Record<string, number>): void {
  mkdirSync(dirname(STEPS_FILE), { recursive: true });
  writeFileSync(STEPS_FILE, JSON.stringify(steps));
}

/**
 * A code that meshi at server has not taken yet for this secret: the
 * current step, or the next one when the current one went out already;
 * when both did, it waits for the next step. localhost and 127.0.0.1 with
 * one port are one server.
 */
export async function freshCode(server: string, secret: string): Promise<string> {
  const key = `${new URL(server).port} ${createHash('sha256').update(secret.replace(/\s+/g, '')).digest('hex').slice(0, 16)}`;
  for (;;) {
    const steps = readSteps();
    const now = Date.now();
    const cur = stepAt(now);
    const step = Math.max(cur, (steps[key] ?? 0) + 1);
    if (step <= cur + 1) {
      steps[key] = step;
      writeSteps(steps);
      return codeAt(secret, step);
    }
    await new Promise((resolve) => setTimeout(resolve, (cur + 1) * PERIOD_MS - now + 200));
  }
}
