// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClient } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { hosts, ONE_STEP } from '../test/fixtures';
import { ApiError } from './client';
import { listShowsPhase, recordOperation, shouldRetry, toHost, withRequestedOperation } from './queries';
import type { Host, Operation } from './types';

function host(): Host {
  const h = hosts().find((x) => x.name === 'robot-main-2345678');
  if (!h) throw new Error('no robot-main-2345678 in the fixtures');
  return toHost(h);
}

function op(id: string, state: Operation['state'], requestedAt: string): Operation {
  return { ...ONE_STEP, id, action: 'reboot', state, message: '', requestedBy: 'admin', requestedAt, startedAt: null, finishedAt: null };
}

const earlier = op('op-1', 'Succeeded', '2026-12-12T09:00:00Z');
const ours = op('op-2', 'Pending', '2026-12-12T10:00:00Z');

describe('withRequestedOperation', () => {
  afterEach(() => vi.restoreAllMocks());

  it('puts the requested operation in place of the previous one until an answer has it', () => {
    const qc = new QueryClient();
    recordOperation(qc, host(), ours);
    expect(withRequestedOperation(qc, { ...host(), lastOperation: null }).lastOperation).toEqual(ours);
    expect(withRequestedOperation(qc, { ...host(), lastOperation: earlier }).lastOperation).toEqual(ours);
    const running = { ...ours, state: 'Running' as const };
    expect(withRequestedOperation(qc, { ...host(), lastOperation: running }).lastOperation).toEqual(running);
    // Once the API showed it, the API's word counts, also when it shows the previous one again.
    expect(withRequestedOperation(qc, { ...host(), lastOperation: earlier }).lastOperation).toEqual(earlier);
  });

  it('gives way to a newer operation', () => {
    const qc = new QueryClient();
    recordOperation(qc, host(), ours);
    const newer = op('op-3', 'Running', '2026-12-12T10:05:00Z');
    expect(withRequestedOperation(qc, { ...host(), lastOperation: newer }).lastOperation).toEqual(newer);
  });

  it('gives up after half a minute, for a request the API never shows (removed at once)', () => {
    // The API shows a request from the moment it wrote it: only a read
    // from before that, or from a cache a moment behind, lacks it.
    const qc = new QueryClient();
    const now = Date.now();
    vi.spyOn(Date, 'now').mockReturnValue(now);
    recordOperation(qc, host(), ours);
    vi.spyOn(Date, 'now').mockReturnValue(now + 25_000);
    expect(withRequestedOperation(qc, { ...host(), lastOperation: earlier }).lastOperation).toEqual(ours);
    vi.spyOn(Date, 'now').mockReturnValue(now + 31_000);
    expect(withRequestedOperation(qc, { ...host(), lastOperation: earlier }).lastOperation).toEqual(earlier);
  });

  it('belongs to one query client and one host', () => {
    const qc = new QueryClient();
    recordOperation(qc, host(), ours);
    expect(withRequestedOperation(new QueryClient(), host()).lastOperation).toBeNull();
    const other = { ...host(), name: 'robot-main-2345679' };
    expect(withRequestedOperation(qc, other).lastOperation).toBeNull();
  });
});

describe('shouldRetry', () => {
  it('retries server errors and lost connections twice, but not client errors', () => {
    expect(shouldRetry(0, new ApiError(500, 'internal', 'x'))).toBe(true);
    expect(shouldRetry(1, new ApiError(0, 'network', 'x'))).toBe(true);
    expect(shouldRetry(2, new ApiError(502, 'error', 'x'))).toBe(false);
    expect(shouldRetry(0, new ApiError(404, 'not_found', 'x'))).toBe(false);
    expect(shouldRetry(0, new ApiError(401, 'session_ended', 'x'))).toBe(false);
  });

  it('leaves a 503 auth_unavailable to the retry after Retry-After', () => {
    expect(shouldRetry(0, new ApiError(503, 'auth_unavailable', 'x', { retryAfter: 30 }))).toBe(false);
    expect(shouldRetry(0, new ApiError(503, 'unavailable', 'x'))).toBe(true);
  });
});

describe('listShowsPhase', () => {
  it('leaves archived hosts out of a list unless its phase filter names Archived', () => {
    expect(listShowsPhase(undefined, 'Available')).toBe(true);
    expect(listShowsPhase({ namespace: '' }, 'Archived')).toBe(false);
    expect(listShowsPhase({ namespace: '', phase: ['Archived'] }, 'Archived')).toBe(true);
    expect(listShowsPhase({ namespace: '', phase: ['Archived'] }, 'Missing')).toBe(false);
    expect(listShowsPhase({ namespace: '', phase: ['Missing', 'Available'] }, 'Missing')).toBe(true);
  });
});
