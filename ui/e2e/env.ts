// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the end-to-end tests and hack/devserver agree on.

import { fileURLToPath } from 'node:url';

export const PORT = 18080;
export const ADMIN_TOKEN = 'e2e-admin-token-for-playwright-tests-only';
export const VIEWER_TOKEN = 'e2e-viewer-token-for-playwright-tests-only';
// The token the dev server's fake Hetzner Cloud API takes; accounts added
// in the UI talk to that fake.
export const CLOUD_TOKEN = 'e2e-cloud-token';

// The servers of the account existing-demo (hack/devserver/logins.go): each
// has a login of its own, which meshi does not know. On the port 22 of
// old-git-01 its Git service answers, with a host key of its own.
export const EXISTING_ACCOUNT = 'existing-demo';
export const OLD_WEB = {
  namespace: 'default',
  name: `${EXISTING_ACCOUNT}-2345701`,
  title: 'old-web-01',
  user: 'root',
  port: 22,
  password: 'Juniper-harvest-2026',
};
export const OLD_GIT = {
  namespace: 'default',
  name: `${EXISTING_ACCOUNT}-2345702`,
  title: 'old-git-01',
  user: 'admin',
  port: 2222,
  gitPort: 22,
  password: 'Walnut-compass-2026',
};

// The servers of the account takeover-demo (hack/devserver/takeover.go),
// which ran before meshi came: shop-web-01 has the account's key, and
// shop-db-01 lets in with its password only.
export const TAKEOVER_ACCOUNT = 'takeover-demo';
export const SHOP_WEB = { namespace: 'default', name: `${TAKEOVER_ACCOUNT}-2345711`, title: 'shop-web-01' };
export const SHOP_DB = {
  namespace: 'default',
  name: `${TAKEOVER_ACCOUNT}-2345712`,
  title: 'shop-db-01',
  password: 'Cobalt-orchard-2026',
};

// The servers of the account rescue-demo (hack/devserver/rescue.go), which
// restart, and start the ISP's rescue system. STUBBORN does not shut down when
// it is asked to. Nobody said for this account what Available is to mean: the UI
// asks.
export const RESCUE_ACCOUNT = 'rescue-demo';
export const SPARE = { namespace: 'default', name: `${RESCUE_ACCOUNT}-2345721`, title: 'rack-spare-01' };
export const STUBBORN = { namespace: 'default', name: `${RESCUE_ACCOUNT}-2345722`, title: 'rack-spare-02' };

// The fake ISP of these servers, as it says itself (webServer.wait in
// playwright.config.ts), and the login it takes: for somebody who restarts a
// server there, and not in meshi.
export const rescueISP = () => process.env.MESHI_E2E_RESCUE_ISP ?? '';
export const ROBOT_LOGIN = 'dev-robot-login';
export const ROBOT_PASSWORD = 'dev-robot-password';

// The machine configuration that Talos takes on the servers of rescue-demo, a
// file that each dev server writes and names in its banner: that of the token
// suite, and that of auth-terminal.spec.ts.
export const talosFile = () => process.env.MESHI_E2E_TALOS_FILE ?? '';
export const terminalTalosFile = () => process.env.MESHI_E2E_TERMINAL_TALOS_FILE ?? '';

// The account new-servers-demo (hack/devserver/arrival.go): meshi moves its new
// servers to the rescue system by itself. Its fake project, whose address comes
// from the banner too, takes orders: whoever has its token gets a server.
export const ARRIVAL_ACCOUNT = 'new-servers-demo';
export const ARRIVAL_TOKEN = 'dev-new-servers-token';
export const arrivalISP = () => process.env.MESHI_E2E_ARRIVAL_ISP ?? '';

// The servers of the account terminal-demo, which only a dev server with
// --terminals has (hack/devserver/terminals.go). Each browser project has one of
// its own for what changes a server. The others have a shell, no SSH at all, a
// cluster that claimed it, and a key that gets no terminal.
export const TERMINAL_ACCOUNT = 'terminal-demo';
const shellServer = (number: number, title: string, address: string) => ({
  namespace: 'default',
  name: `${TERMINAL_ACCOUNT}-${number}`,
  title,
  address,
});
export const SHELL_WEB = shellServer(2345731, 'shell-web-01', '192.0.2.71');
export const SHELL_TALOS = shellServer(2345732, 'shell-talos-01', '192.0.2.72');
export const SHELL_NODE = shellServer(2345733, 'shell-node-01', '192.0.2.73');
export const SHELL_STRICT = shellServer(2345734, 'shell-strict-01', '192.0.2.74');
export const shellOf = (browser: string) => {
  const i = ['chromium', 'firefox', 'webkit'].indexOf(browser);
  return shellServer(2345741 + i, `shell-${browser}`, `192.0.2.${81 + i}`);
};

// The sign-in suites (E2E_SUITE=auth, the auth-*.spec.ts files) run
// against dev servers of their own:
//
//   AUTH_PORT   --auth=all: sign-in sessions, local users, fake identity
//               providers, the shared tokens above
//   IDLE_PORT   --auth=all with an idle limit of IDLE_MINUTES, for
//               auth-idle.spec.ts (it shortens every session there), and
//               without shared tokens, for auth-factor.spec.ts
//   TERMINAL_PORT  --auth=all --terminals, for auth-terminal.spec.ts: while
//               terminals are on, nobody without a second factor changes who
//               has access, and the other specs do
//   NONE_PORT   --auth=none with a proxy user header, behind the test
//               proxy on PROXY_PORT (e2e/auth-proxy.mjs), for
//               auth-proxy.spec.ts
export const AUTH_PORT = 18081;
export const PROXY_PORT = 18082;
export const NONE_PORT = 18083;
export const IDLE_PORT = 18084;
export const IDLE_MINUTES = 2;
export const TERMINAL_PORT = 18085;

export const AUTH_URL = `http://127.0.0.1:${AUTH_PORT}`;
export const IDLE_URL = `http://127.0.0.1:${IDLE_PORT}`;
export const TERMINAL_URL = `http://127.0.0.1:${TERMINAL_PORT}`;
export const PROXY_URL = `http://127.0.0.1:${PROXY_PORT}`;

// The header in which the test proxy names the person, the name, and
// the Authorization header it adds to every request (as an
// authenticating proxy that passes its own token on would).
export const PROXY_USER_HEADER = 'X-Forwarded-User';
export const PROXY_PERSON = 'e2e-proxy-person';
export const PROXY_AUTHORIZATION = 'Bearer e2e-proxy-injected-credential';

// The audit logs of the sign-in suites' dev servers, under Playwright's
// output directory (removed before each run, before the servers start).
// The path is relative to ui/, where the web servers run; inUI makes such
// a path absolute, for the tests, wherever Playwright was started.
export const auditLogPath = (port: number) => `test-results/servers/audit-${port}.log`;
export const inUI = (path: string) => fileURLToPath(new URL(`../${path}`, import.meta.url));

// The local users of --auth=all (hack/devserver/auth.go). Each browser
// project signs in as its own users, so that projects share no lockout
// counter and no session limit: alice-<browser> (user-admin and admin in
// all namespaces), locked-<browser> (a viewer, for the lockout) and
// new-<browser> (a viewer with a temporary password and no TOTP yet).
// Their TOTP seeds come from their names (devSeed in e2e/totp.ts).
export const ALICE_PASSWORD = 'Orchard-lantern-2026';
export const LOCKED_PASSWORD = 'Copper-willow-2026';
export const TEMPORARY_PASSWORD = 'Temporary-cobalt-2026';
// olivia: operator in the namespace default, viewer in team-b.
export const OLIVIA_PASSWORD = 'Granite-meadow-2026';

// The namespaces of --auth=all: default with the demo accounts, and
// team-b with the account cloud-team-b and its hosts.
export const TEAM_NAMESPACE = 'team-b';
export const TEAM_HOST = 'team-b-app-1';

// The bootstrap user's one-time password, read from the banner of the
// AUTH_PORT dev server by playwright.config.ts (webServer.wait).
export const BOOTSTRAP_USER = 'admin';
export const bootstrapPassword = () => process.env.MESHI_E2E_BOOTSTRAP_PASSWORD ?? '';
