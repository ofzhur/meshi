// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest';
import {
  ApiClient,
  ApiError,
  endsSession,
  hostsQuery,
  isAuthUnavailable,
  parseFieldErrors,
  parseRetryAfter,
  retryAfterMs,
  toApiError,
} from './client';

type Call = [RequestInfo | URL, RequestInit | undefined];

/** A fetch that answers every request with answer() and records the calls. */
function recorder(answer: () => Response = () => new Response('{}', { status: 200 })) {
  const calls: Call[] = [];
  const fetchImpl = vi.fn((u: RequestInfo | URL, i?: RequestInit) => {
    calls.push([u, i]);
    return Promise.resolve(answer());
  });
  return { calls, fetchImpl };
}

const headersOf = (c: Call | undefined) => (c?.[1]?.headers ?? {}) as Record<string, string>;

const errorAnswer = (status: number, error: Record<string, unknown>, headers: Record<string, string> = {}) => () =>
  new Response(JSON.stringify({ error }), { status, headers });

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

  it('reads the reason, the permission and namespace, the policy rules and Retry-After', () => {
    const ended = toApiError(
      401,
      '',
      '{"error":{"code":"session_ended","reason":"idle","message":"You were signed out after 15 minutes without activity."}}',
    );
    expect(ended).toMatchObject({ code: 'session_ended', reason: 'idle', retryAfter: null });
    const denied = toApiError(403, '', '{"error":{"code":"forbidden","message":"no","permission":"hosts.operate","namespace":"team-a"}}');
    expect(denied).toMatchObject({ permission: 'hosts.operate', namespace: 'team-a', reason: '' });
    const policy = toApiError(
      422,
      '',
      '{"error":{"code":"password_policy","message":"breaks rules","rules":[{"rule":"too_short","message":"shorter than 15 characters"},{"rule":7}]}}',
    );
    expect(policy.rules).toEqual([{ rule: 'too_short', message: 'shorter than 15 characters' }]);
    const busy = toApiError(503, '', '{"error":{"code":"auth_unavailable","message":"later"}}', new Headers({ 'Retry-After': '30' }));
    expect(busy.retryAfter).toBe(30);
    expect(toApiError(429, 'Too Many Requests', 'slow down', new Headers({ 'Retry-After': '5' })).retryAfter).toBe(5);
  });

  it('has field errors for 422 only', () => {
    expect(new ApiError(422, 'invalid', 'name: is required').fieldErrors).toEqual({ name: 'is required' });
    expect(new ApiError(409, 'conflict', 'name: exists').fieldErrors).toEqual({});
  });
});

describe('Retry-After', () => {
  it('reads seconds and HTTP dates', () => {
    const now = Date.parse('2026-12-12T10:00:00Z');
    expect(parseRetryAfter('30', now)).toBe(30);
    expect(parseRetryAfter(' 0 ', now)).toBe(0);
    expect(parseRetryAfter('Sat, 12 Dec 2026 10:00:45 GMT', now)).toBe(45);
    expect(parseRetryAfter('Sat, 12 Dec 2026 09:00:00 GMT', now)).toBe(0);
    expect(parseRetryAfter(null, now)).toBeNull();
    expect(parseRetryAfter('soon', now)).toBeNull();
  });

  it('waits between a second and five minutes', () => {
    const after = (s: number | null) => new ApiError(503, 'auth_unavailable', 'x', { retryAfter: s });
    expect(retryAfterMs(after(30))).toBe(30_000);
    expect(retryAfterMs(after(0))).toBe(1000);
    expect(retryAfterMs(after(86_400))).toBe(300_000);
    expect(retryAfterMs(after(null))).toBe(30_000);
    expect(retryAfterMs(new Error('x'), 5000)).toBe(5000);
  });
});

describe('endsSession and isAuthUnavailable', () => {
  it('end the session for a 401 about the request, not for a refused sign-in', () => {
    for (const code of ['unauthorized', 'invalid_token', 'invalid_session', 'session_ended']) {
      expect(endsSession(new ApiError(401, code, 'x'))).toBe(true);
    }
    for (const code of ['invalid_credentials', 'user_disabled', 'user_inactive']) {
      expect(endsSession(new ApiError(401, code, 'x'))).toBe(false);
    }
    expect(endsSession(new ApiError(403, 'forbidden', 'x'))).toBe(false);
    expect(endsSession(new Error('x'))).toBe(false);
  });

  it('tell auth_unavailable from other 503s', () => {
    expect(isAuthUnavailable(new ApiError(503, 'auth_unavailable', 'x'))).toBe(true);
    expect(isAuthUnavailable(new ApiError(503, 'unavailable', 'x'))).toBe(false);
    expect(isAuthUnavailable(new ApiError(401, 'auth_unavailable', 'x'))).toBe(false);
  });
});

describe('hostsQuery', () => {
  it('writes only the filters with values, lists comma-separated', () => {
    expect(
      hostsQuery({
        namespace: 'default',
        phase: ['Available', 'Maintenance'],
        provider: [],
        disks: ['blank', 'old-system'],
        q: ' fsn1 ',
        selector: 'role=worker,env!=dev',
      }),
    ).toBe('?namespace=default&phase=Available%2CMaintenance&disks=blank%2Cold-system&q=fsn1&selector=role%3Dworker%2Cenv%21%3Ddev');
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

  it('sends X-Meshi-CSRF and the cookie on every request, with and without a token', async () => {
    for (const token of ['tok', null]) {
      const { calls, fetchImpl } = recorder(() => new Response(null, { status: 204 }));
      const c = new ApiClient({ token, fetchImpl });
      await c.info();
      await c.patchHost('default', 'x', { maintenance: true });
      await c.deleteAccount('default', 'a');
      await c.syncAccount('default', 'a');
      await c.loginPassword('alice', 'secret');
      await c.logout();
      await c.sessionActivity();
      expect(calls).toHaveLength(7);
      for (const call of calls) {
        expect(headersOf(call)['X-Meshi-CSRF']).toBe('1');
        expect(call[1]?.credentials).toBe('same-origin');
        expect(headersOf(call).Authorization).toBe(token ? `Bearer ${token}` : undefined);
      }
      expect(c.authHeaders('/events')).toEqual(token ? { 'X-Meshi-CSRF': '1', Authorization: `Bearer ${token}` } : { 'X-Meshi-CSRF': '1' });
    }
  });

  it('keeps the page value of an answer without content, and sends it without a token only', async () => {
    const page = { valueFor: vi.fn(() => 'value-1'), keep: vi.fn(), another: vi.fn() };
    const { calls, fetchImpl } = recorder(() => new Response(null, { status: 204, headers: { 'X-Meshi-Page': 'value-2' } }));
    await new ApiClient({ token: null, page, fetchImpl }).changePassword({ currentPassword: 'a', newPassword: 'b' });
    expect(headersOf(calls[0])['X-Meshi-Page']).toBe('value-1');
    expect(page.keep).toHaveBeenCalledExactlyOnceWith('/session/password', 'value-2', undefined);
    expect(new ApiClient({ token: 't', page, fetchImpl }).authHeaders('/events')).toEqual({ 'X-Meshi-CSRF': '1', Authorization: 'Bearer t' });
  });

  it('sends a request again once with the page value of another tab', async () => {
    const onUnauthorized = vi.fn();
    const refused = errorAnswer(401, { code: 'page_value_required', message: 'no' });
    const values = ['old', 'new', 'newer'];
    const page = {
      valueFor: vi.fn(() => values[0] ?? null),
      keep: vi.fn(),
      another: vi.fn(() => {
        values.shift();
        return Promise.resolve(values[0] ?? null);
      }),
    };
    const { calls, fetchImpl } = recorder(() => (values[0] === 'new' ? new Response(null, { status: 204 }) : refused()));
    const c = new ApiClient({ token: null, page, onUnauthorized, fetchImpl });
    await c.deleteAccount('default', 'a');
    expect(calls.map((x) => headersOf(x)['X-Meshi-Page'])).toEqual(['old', 'new']);
    expect(page.another).toHaveBeenCalledExactlyOnceWith('/accounts/default/a', 'old');
    expect(onUnauthorized).not.toHaveBeenCalled();

    // Refused again: the session is over for this tab.
    values.splice(0, values.length, 'old', 'other');
    await expect(c.deleteAccount('default', 'a')).rejects.toMatchObject({ code: 'page_value_required' });
    expect(calls).toHaveLength(4);
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });

  it('passes the 401 to onUnauthorized, but not the refusal of a password', async () => {
    const onUnauthorized = vi.fn();
    const ended = new ApiClient({
      token: null,
      onUnauthorized,
      fetchImpl: recorder(errorAnswer(401, { code: 'session_ended', reason: 'idle', message: 'idle' })).fetchImpl,
    });
    await expect(ended.listHosts({})).rejects.toMatchObject({ status: 401, reason: 'idle' });
    expect(onUnauthorized).toHaveBeenCalledOnce();
    expect(onUnauthorized.mock.calls[0]?.[0]).toMatchObject({ code: 'session_ended', reason: 'idle' });

    const wrong = new ApiClient({
      token: null,
      onUnauthorized,
      fetchImpl: recorder(errorAnswer(401, { code: 'invalid_credentials', message: 'no' })).fetchImpl,
    });
    await expect(wrong.changePassword({ currentPassword: 'a', newPassword: 'b' })).rejects.toMatchObject({ code: 'invalid_credentials' });
    expect(onUnauthorized).toHaveBeenCalledOnce();
  });

  it('calls onUnavailable on a 503 auth_unavailable, keeps quiet otherwise, and onAnswer on success', async () => {
    const onUnauthorized = vi.fn();
    const onUnavailable = vi.fn();
    const onAnswer = vi.fn();
    let answer = errorAnswer(503, { code: 'auth_unavailable', message: 'later' }, { 'Retry-After': '30' });
    const c = new ApiClient({ token: null, onUnauthorized, onUnavailable, onAnswer, fetchImpl: () => Promise.resolve(answer()) });
    await expect(c.summary()).rejects.toMatchObject({ status: 503, code: 'auth_unavailable', retryAfter: 30 });
    expect(onUnavailable).toHaveBeenCalledOnce();
    expect(onUnauthorized).not.toHaveBeenCalled();
    expect(onAnswer).not.toHaveBeenCalled();

    answer = errorAnswer(503, { code: 'unavailable', message: 'the cache is not ready' });
    await expect(c.summary()).rejects.toMatchObject({ code: 'unavailable' });
    expect(onUnavailable).toHaveBeenCalledOnce();

    answer = () => new Response('{}', { status: 200 });
    await c.summary();
    answer = () => new Response(null, { status: 204 });
    await c.sessionActivity();
    expect(onAnswer).toHaveBeenCalledTimes(2);
  });

  it('reports errors of other requests to the same callbacks', () => {
    const onUnauthorized = vi.fn();
    const onUnavailable = vi.fn();
    const c = new ApiClient({ token: null, onUnauthorized, onUnavailable });
    c.report(new ApiError(401, 'session_ended', 'x', { reason: 'revoked' }));
    c.report(new ApiError(503, 'auth_unavailable', 'x'));
    c.report(new ApiError(429, 'too_many_streams', 'x'));
    c.report(new Error('x'));
    expect(onUnauthorized).toHaveBeenCalledOnce();
    expect(onUnavailable).toHaveBeenCalledOnce();
  });

  it('answers null for the methods and the session of a server without them', async () => {
    const c = new ApiClient({ token: 't', fetchImpl: recorder(errorAnswer(404, { code: 'not_found', message: 'no route' })).fetchImpl });
    await expect(c.authMethods()).resolves.toBeNull();
    await expect(c.session()).resolves.toBeNull();
    const broken = new ApiClient({ token: 't', fetchImpl: recorder(errorAnswer(500, { code: 'internal', message: 'boom' })).fetchImpl });
    await expect(broken.session()).rejects.toMatchObject({ status: 500 });
  });

  it('sends the sign-in and session routes their bodies', async () => {
    const { calls, fetchImpl } = recorder();
    const c = new ApiClient({ token: null, fetchImpl });
    await c.authMethods();
    await c.loginToken('tok');
    await c.loginPassword('alice', 'pw');
    await c.loginMfa({ code: '123456' });
    await c.loginMfa({ recoveryCode: 'rc-1' });
    await c.startMfaEnrollment();
    await c.confirmMfaEnrollment('123456');
    await c.changeExpiredPassword('a new password 1');
    await c.logout();
    await c.session();
    await c.sessionActivity();
    await c.changePassword({ currentPassword: 'old', newPassword: 'new', code: '1' });
    await c.startTotp('pw');
    await c.startTotp('pw', '123456');
    await c.confirmTotp('654321');
    await c.newRecoveryCodes('pw', '123456');
    await c.listSessions();
    await c.listSessions('bob jones');
    await c.endSession('s-01');
    expect(calls.map(([u, i]) => `${i?.method} ${u as string} ${typeof i?.body === 'string' ? i.body : ''}`.trim())).toEqual([
      'GET /api/v1/auth/methods',
      'POST /api/v1/auth/login/token {"token":"tok"}',
      'POST /api/v1/auth/login/password {"username":"alice","password":"pw"}',
      'POST /api/v1/auth/login/mfa {"code":"123456"}',
      'POST /api/v1/auth/login/mfa {"recoveryCode":"rc-1"}',
      'POST /api/v1/auth/login/mfa-enrollment',
      'POST /api/v1/auth/login/mfa-enrollment/confirm {"code":"123456"}',
      'POST /api/v1/auth/login/password-change {"newPassword":"a new password 1"}',
      'POST /api/v1/auth/logout',
      'GET /api/v1/session',
      'POST /api/v1/session/activity',
      'POST /api/v1/session/password {"currentPassword":"old","newPassword":"new","code":"1"}',
      'POST /api/v1/session/mfa/totp {"password":"pw"}',
      'POST /api/v1/session/mfa/totp {"password":"pw","code":"123456"}',
      'POST /api/v1/session/mfa/totp/confirm {"code":"654321"}',
      'POST /api/v1/session/mfa/recovery-codes {"password":"pw","code":"123456"}',
      'GET /api/v1/sessions',
      'GET /api/v1/sessions?user=bob%20jones',
      'DELETE /api/v1/sessions/s-01',
    ]);
  });

  it('escapes path segments', async () => {
    const fetchImpl = vi.fn((_u: RequestInfo | URL, _i?: RequestInit) => Promise.resolve(new Response('{}', { status: 200 })));
    const c = new ApiClient({ token: 't', fetchImpl: fetchImpl });
    await c.getHost('a b', 'c/d');
    expect(fetchImpl.mock.calls[0]?.[0]).toBe('/api/v1/hosts/a%20b/c%2Fd');
  });
});
