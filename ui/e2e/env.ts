// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the end-to-end tests and hack/devserver agree on.

export const PORT = 18080;
export const ADMIN_TOKEN = 'e2e-admin-token-for-playwright-tests-only';
export const VIEWER_TOKEN = 'e2e-viewer-token-for-playwright-tests-only';
// The token the dev server's fake Hetzner Cloud API takes; accounts added
// in the UI talk to that fake.
export const CLOUD_TOKEN = 'e2e-cloud-token';
