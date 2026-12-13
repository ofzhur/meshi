// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The fake API answers as the real one when a user is disabled or
// enabled: the change needs a reason for the audit log (422 invalid
// without one), and other fields of a user change without one.

import { describe, expect, it } from 'vitest';
import { AdminApi } from '../api/admin';
import { ApiClient } from '../api/client';
import { addAdminUsers, adminHandlers, createMockAdmin } from './mockAdminApi';
import { createMockState, handlers } from './mockApi';
import { sessionMethods, signInAs } from './mockAuth';
import { server } from './server';

const BASE = 'http://localhost/api/v1';

function asAlice() {
  const state = createMockState();
  state.auth.methods = sessionMethods();
  addAdminUsers(state);
  signInAs(state.auth, 'alice');
  const admin = createMockAdmin();
  server.use(...handlers(state), ...adminHandlers(state, admin));
  return { admin, api: new AdminApi(new ApiClient({ token: null, baseUrl: BASE })) };
}

describe('the mock admin API', () => {
  it('answers 422 for PATCH of a user with disabled and no reason, and changes nothing', async () => {
    const { admin, api } = asAlice();
    const bob = () => admin.users.find((u) => u.name === 'bob')!;
    const before = bob().resourceVersion;

    await expect(api.patchUser('bob', { disabled: true })).rejects.toMatchObject({ status: 422, code: 'invalid' });
    await expect(api.patchUser('bob', { disabled: true, reason: '  ' })).rejects.toMatchObject({ status: 422, code: 'invalid' });
    await expect(api.patchUser('bob', { disabled: true, reason: 'x' })).rejects.toMatchObject({ status: 422, code: 'invalid' });
    // Enabling needs one too, even of a user who is enabled already.
    await expect(api.patchUser('bob', { disabled: false })).rejects.toMatchObject({ status: 422, code: 'invalid' });
    expect(bob()).toMatchObject({ disabled: false, state: 'Active', resourceVersion: before });

    await expect(api.patchUser('bob', { disabled: true, reason: 'TICKET-42: left the team' })).resolves.toMatchObject({
      name: 'bob',
      disabled: true,
      state: 'Disabled',
    });
  });

  it('changes the display name of a user without a reason', async () => {
    const { api } = asAlice();
    await expect(api.patchUser('bob', { displayName: 'Bob B. Example' })).resolves.toMatchObject({
      name: 'bob',
      displayName: 'Bob B. Example',
      disabled: false,
    });
  });
});
