// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest';
import { ApiClient, ApiError, hostsQuery, parseFieldErrors, toApiError } from './client';

describe('parseFieldErrors', () => {
  it('splits the problems of a 422 by field', () => {
    expect(
      parseFieldErrors(
        'name: is required; credentials.token: is required for provider type hetzner-cloud; syncInterval: must be at least 1m0s, not 10s',
      ),
    ).toEqual({
      name: 'is required',
      'credentials.token': 'is required for provider type hetzner-cloud',
      syncInterval: 'must be at least 1m0s, not 10s',
    });
  });

  it('keeps colons and semicolons inside a problem', () => {
    expect(parseFieldErrors('name: "Bad" is not a DNS-1123 subdomain: a lowercase RFC 1123 subdomain; x')).toEqual({
      name: '"Bad" is not a DNS-1123 subdomain: a lowercase RFC 1123 subdomain; x',
    });
  });

  it('joins problems of the same field', () => {
    expect(parseFieldErrors('hostLabels: key "a b": bad; hostLabels: value of "c": bad')).toEqual({
      hostLabels: 'key "a b": bad; value of "c": bad',
    });
  });

  it('gives nothing for a message without fields', () => {
    expect(parseFieldErrors('something went wrong')).toEqual({});
  });
});

describe('toApiError', () => {
  it('reads the API error object', () => {
    const e = toApiError(404, 'Not Found', '{"error":{"code":"not_found","message":"meshihost default/x not found"}}');
    expect(e.status).toBe(404);
    expect(e.code).toBe('not_found');
    expect(e.message).toBe('meshihost default/x not found');
  });

  it('falls back to the status for other answers', () => {
    expect(toApiError(502, 'Bad Gateway', '<html>proxy</html>').message).toBe('HTTP 502: Bad Gateway');
    expect(toApiError(503, '', 'upstream down').message).toBe('HTTP 503: upstream down');
  });

  it('has field errors for 422 only', () => {
    expect(new ApiError(422, 'invalid', 'name: is required').fieldErrors).toEqual({ name: 'is required' });
    expect(new ApiError(409, 'conflict', 'name: exists').fieldErrors).toEqual({});
  });
});

describe('hostsQuery', () => {
  it('writes only the filters with values, lists comma-separated', () => {
    expect(
      hostsQuery({
        namespace: 'default',
        phase: ['Available', 'Maintenance'],
        provider: [],
        q: ' fsn1 ',
        selector: 'role=worker,env!=dev',
      }),
    ).toBe('?namespace=default&phase=Available%2CMaintenance&q=fsn1&selector=role%3Dworker%2Cenv%21%3Ddev');
    expect(hostsQuery({})).toBe('');
  });
});

describe('ApiClient', () => {
  it('sends the bearer token and JSON, and reads the answer', async () => {
    const fetchImpl = vi.fn((_u: RequestInfo | URL, _i?: RequestInit) =>
      Promise.resolve(new Response('{"operation":{"id":"1","state":"Pending"}}', { status: 202 })),
    );
    const c = new ApiClient({ token: 'tok', fetchImpl: fetchImpl });
    const out = await c.hostAction('default', 'robot-main-1', { action: 'reboot' });
    expect(out.operation.state).toBe('Pending');
    const [url, init] = fetchImpl.mock.calls[0] ?? [];
    expect(url).toBe('/api/v1/hosts/default/robot-main-1/actions');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe('{"action":"reboot"}');
    expect((init?.headers as Record<string, string>).Authorization).toBe('Bearer tok');
  });

  it('sends no Authorization without a token', async () => {
    const fetchImpl = vi.fn((_u: RequestInfo | URL, _i?: RequestInit) => Promise.resolve(new Response('{}', { status: 200 })));
    await new ApiClient({ token: null, fetchImpl: fetchImpl }).info();
    expect((fetchImpl.mock.calls[0]?.[1]?.headers as Record<string, string>).Authorization).toBeUndefined();
  });

  it('calls onUnauthorized on a 401 and throws the error', async () => {
    const onUnauthorized = vi.fn();
    const fetchImpl = () =>
      Promise.resolve(new Response('{"error":{"code":"unauthorized","message":"missing or unknown bearer token"}}', { status: 401 }));
    const c = new ApiClient({ token: 'old', onUnauthorized, fetchImpl: fetchImpl });
    await expect(c.summary()).rejects.toMatchObject({ status: 401, code: 'unauthorized' });
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });

  it('turns a network failure into an ApiError with status 0', async () => {
    const fetchImpl = () => Promise.reject(new TypeError('Failed to fetch'));
    const c = new ApiClient({ token: 't', fetchImpl: fetchImpl });
    await expect(c.info()).rejects.toMatchObject({ status: 0, message: expect.stringMatching(/cannot reach/) as unknown });
  });

  it('answers undefined for 204', async () => {
    const fetchImpl = () => Promise.resolve(new Response(null, { status: 204 }));
    const c = new ApiClient({ token: 't', fetchImpl: fetchImpl });
    await expect(c.deleteHost('default', 'x')).resolves.toBeUndefined();
  });

  it('escapes path segments', async () => {
    const fetchImpl = vi.fn((_u: RequestInfo | URL, _i?: RequestInit) => Promise.resolve(new Response('{}', { status: 200 })));
    const c = new ApiClient({ token: 't', fetchImpl: fetchImpl });
    await c.getHost('a b', 'c/d');
    expect(fetchImpl.mock.calls[0]?.[0]).toBe('/api/v1/hosts/a%20b/c%2Fd');
  });
});
