// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// End-to-end tests against hack/devserver: fake Hetzner APIs and meshi
// serving the UI embedded from dist/ (build it first: `make ui-build
// ui-e2e`). meshi keeps everything in a new SQLite database, or with
// DEV_STORE=kubernetes in a kube-apiserver from envtest, for which the make
// target sets KUBEBUILDER_ASSETS. The browsers come from
// PLAYWRIGHT_BROWSERS_PATH.
//
// Two suites, picked with E2E_SUITE:
//
//   token (default)  the inventory specs, in Chromium, against a dev server
//                    with the shared tokens only (port 18080), as a quick
//                    start runs meshi
//   auth             the sign-in specs (auth-*.spec.ts) against dev servers
//                    with sign-in sessions, local users and fake identity
//                    providers (e2e/env.ts), in the browsers of E2E_BROWSERS
//                    (comma-separated chromium, firefox and webkit; default
//                    chromium; install the others with npx playwright install)
//   all              both
//
//   make ui-e2e                                              # token
//   E2E_SUITE=auth make ui-e2e                               # auth, Chromium
//   E2E_SUITE=auth E2E_BROWSERS=chromium,firefox,webkit make ui-e2e
//   make ui-e2e DEV_STORE=kubernetes

import { defineConfig, devices, type PlaywrightTestConfig, type Project } from '@playwright/test';
import {
  ADMIN_TOKEN,
  AUTH_PORT,
  AUTH_URL,
  IDLE_MINUTES,
  IDLE_PORT,
  NONE_PORT,
  PORT,
  PROXY_AUTHORIZATION,
  PROXY_PERSON,
  PROXY_PORT,
  PROXY_URL,
  PROXY_USER_HEADER,
  TERMINAL_PORT,
  VIEWER_TOKEN,
  auditLogPath,
} from './e2e/env';

const baseURL = `http://127.0.0.1:${PORT}`;

const SUITES = ['token', 'auth', 'all'] as const;
const suite = process.env.E2E_SUITE || 'token';
if (!(SUITES as readonly string[]).includes(suite)) {
  throw new Error(`E2E_SUITE=${suite}: use ${SUITES.join(', ')}`);
}
const runToken = suite === 'token' || suite === 'all';
const runAuth = suite === 'auth' || suite === 'all';

const BROWSERS = {
  chromium: devices['Desktop Chrome'],
  firefox: devices['Desktop Firefox'],
  webkit: devices['Desktop Safari'],
};
const browsers = (process.env.E2E_BROWSERS || 'chromium')
  .split(',')
  .map((b) => b.trim())
  .filter((b) => b !== '');
browsers.forEach((b, i) => {
  // Own keys only: "toString" is in every object.
  if (!Object.hasOwn(BROWSERS, b)) throw new Error(`E2E_BROWSERS: unknown browser ${b}; use chromium, firefox or webkit`);
  // Two projects of one browser would sign in as the same users.
  if (browsers.indexOf(b) !== i) throw new Error(`E2E_BROWSERS: ${b} is named twice`);
});

// The sign-in specs; auth.spec.ts is the token suite's.
const AUTH_SPECS = /[/\\]auth-[^/\\]+\.spec\.ts$/;

// Where the dev servers' meshi keeps everything.
const STORE = process.env.DEV_STORE || 'sqlite';

// SIGTERM lets the dev server stop meshi and its store, and remove its
// temporary directory.
const gracefulShutdown = { signal: 'SIGTERM', timeout: 30_000 } as const;

// One web server of the config.
type WebServer = Extract<NonNullable<PlaywrightTestConfig['webServer']>, { command: string }>;

const tokenServer: WebServer = {
  command: `go run ../hack/devserver --store ${STORE} --port ${PORT} --token ${ADMIN_TOKEN} --viewer-token ${VIEWER_TOKEN}`,
  // The banner comes once meshi answers, and says how to restart a server at
  // its fake ISP, and how to order one: make-ready.spec.ts reads where that is
  // from MESHI_E2E_RESCUE_ISP, and new-servers.spec.ts from MESHI_E2E_ARRIVAL_ISP.
  // The file that Talos needs there stands before both: talos.spec.ts has its path
  // from MESHI_E2E_TALOS_FILE.
  wait: { stdout: /the file\n\n {2}(?<meshi_e2e_talos_file>\S+)\n[\s\S]* -d type=hw (?<meshi_e2e_rescue_isp>http:\S+)\/reset\/[\s\S]*' (?<meshi_e2e_arrival_isp>http:\S+)\/servers\n/ },
  reuseExistingServer: false,
  timeout: 180_000,
  gracefulShutdown,
  stdout: 'pipe',
  stderr: 'pipe',
};

// A dev server of the sign-in suites. Its audit log goes to Playwright's
// output directory, which is emptied before the servers start. The
// servers start one after another; the first go run builds the dev
// server, the others find it in Go's build cache.
const devserver = (name: string, args: string): WebServer => ({
  name,
  command: `mkdir -p test-results/servers && exec go run ../hack/devserver --store ${STORE} ${args}`,
  reuseExistingServer: false,
  timeout: 300_000,
  gracefulShutdown,
  stderr: 'pipe',
});

const authServers: WebServer[] = [
  {
    ...devserver(
      'sessions',
      `--auth=all --port ${AUTH_PORT} --token ${ADMIN_TOKEN} --viewer-token ${VIEWER_TOKEN} --audit-log ${auditLogPath(AUTH_PORT)}`,
    ),
    // The banner comes once the users and bindings are made. It holds the
    // bootstrap user's one-time password: tests read it from
    // MESHI_E2E_BOOTSTRAP_PASSWORD, and the banner stays out of the log.
    // No url: Playwright would take the first answer of /healthz, before
    // the users are made.
    wait: { stdout: /one-time password (?<meshi_e2e_bootstrap_password>\S+) \(until/ },
    stdout: 'ignore',
  },
  {
    // Every session there ends after IDLE_MINUTES without activity, and no
    // shared token is set.
    ...devserver(
      'idle',
      `--auth=all --port ${IDLE_PORT} --token= --viewer-token= --auth-idle-timeout ${IDLE_MINUTES}m --audit-log ${auditLogPath(IDLE_PORT)}`,
    ),
    wait: { stdout: /Ctrl-C stops the dev server/ },
    stdout: 'ignore',
  },
  {
    ...devserver(
      'terminals',
      `--auth=all --terminals --port ${TERMINAL_PORT} --token ${ADMIN_TOKEN} --viewer-token ${VIEWER_TOKEN} --audit-log ${auditLogPath(TERMINAL_PORT)}`,
    ),
    wait: { stdout: /the file\n\n {2}(?<meshi_e2e_terminal_talos_file>\S+)\n[\s\S]*Ctrl-C stops the dev server/ },
    stdout: 'ignore',
  },
  {
    ...devserver(
      'none',
      `--auth=none --token= --port ${NONE_PORT} --proxy-user-header ${PROXY_USER_HEADER} --trusted-proxies 127.0.0.1/32 --audit-log ${auditLogPath(NONE_PORT)}`,
    ),
    wait: { stdout: /Ctrl-C stops the dev server/ },
    stdout: 'ignore',
  },
  {
    name: 'proxy',
    command: `exec node e2e/auth-proxy.mjs ${PROXY_PORT} ${NONE_PORT} ${PROXY_USER_HEADER} ${PROXY_PERSON} '${PROXY_AUTHORIZATION}'`,
    url: `${PROXY_URL}/healthz`,
    reuseExistingServer: false,
    timeout: 30_000,
    gracefulShutdown: { signal: 'SIGTERM', timeout: 5_000 },
    stdout: 'ignore',
    stderr: 'pipe',
  },
];

const projects: Project[] = [];
if (runToken) {
  projects.push({ name: 'chromium', testIgnore: AUTH_SPECS, use: { ...devices['Desktop Chrome'] } });
}
if (runAuth) {
  browsers.forEach((b, i) => {
    projects.push({
      name: `auth-${b}`,
      testMatch: AUTH_SPECS,
      use: { ...BROWSERS[b as keyof typeof BROWSERS], baseURL: AUTH_URL },
      // The bootstrap user's one-time password works once: the first
      // project signs in with it.
      metadata: { bootstrap: i === 0 },
    });
  });
}

export default defineConfig({
  testDir: './e2e',
  // The tests share one dev server and change its hosts: one at a time.
  // The sign-in specs also run one at a time (and serially within a
  // file): each project signs in as its own users, but the session
  // limits and TOTP steps of a user are one per server.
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
  projects,
  webServer: [...(runToken ? [tokenServer] : []), ...(runAuth ? authServers : [])],
});
