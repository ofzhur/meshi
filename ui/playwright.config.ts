// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// End-to-end tests against hack/devserver: a kube-apiserver from envtest,
// fake Hetzner APIs and meshi serving the UI embedded from dist/ (build it
// first: `make ui-build ui-e2e`; the make target sets KUBEBUILDER_ASSETS).
// The browsers come from PLAYWRIGHT_BROWSERS_PATH.

import { defineConfig, devices } from '@playwright/test';
import { ADMIN_TOKEN, PORT, VIEWER_TOKEN } from './e2e/env';

const baseURL = `http://127.0.0.1:${PORT}`;

export default defineConfig({
  testDir: './e2e',
  // The tests share one dev server and change its hosts: one at a time.
  fullyParallel: false,
  workers: 1,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  timeout: 60_000,
  expect: { timeout: 15_000 },
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  use: {
    baseURL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: {
    command: `go run ../hack/devserver --port ${PORT} --token ${ADMIN_TOKEN} --viewer-token ${VIEWER_TOKEN}`,
    url: `${baseURL}/healthz`,
    reuseExistingServer: false,
    timeout: 180_000,
    // SIGTERM lets the dev server stop meshi, envtest's kube-apiserver and
    // etcd, and remove its temporary directory.
    gracefulShutdown: { signal: 'SIGTERM', timeout: 30_000 },
    stdout: 'pipe',
    stderr: 'pipe',
  },
});
