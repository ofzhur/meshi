// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { setupServer } from 'msw/node';

/** The MSW server of every test (started in setup.ts); tests add handlers with server.use(). */
export const server = setupServer();
