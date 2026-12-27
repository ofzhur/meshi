<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# meshi UI

The web UI of meshi, the CAPSHI inventory: see the hosts of your ISP
accounts and operate them, sign in, and manage who may do what
([docs/ui.md](../docs/ui.md) is the tour). It talks only to the meshi API
([docs/api.md](../docs/api.md)) and is embedded into the meshi binary
(`ui/embed.go`), so it is served from the same origin as the API.

Vite, React 19, TypeScript (strict), TanStack Query and Table, React
Router and Tailwind CSS 4. The components are our own (`src/components/ui`).

## Develop

Node 22.12 or newer.

```sh
npm ci
make -C .. dev     # the API on :8080: meshi on a new SQLite database, fake Hetzner APIs
npm run dev        # the UI on :5173, /api, /auth/ and /healthz proxied to :8080
```

`MESHI_API=http://host:port npm run dev` proxies to another API.

`make dev` serves the shared tokens only, as `api.auth.signIn: token` does; the
banner prints them. For sign-in sessions (local users with two-factor
authentication, fake identity providers, role bindings), run
`make -C .. dev-auth`. Sessions belong to the dev server's `publicURL`,
`http://127.0.0.1:8080` by default; to use them through Vite, give the
dev server Vite's address:

```sh
make -C .. dev-auth DEV_FLAGS="--public-url http://localhost:5173"
npm run dev
```

and open <http://localhost:5173>. The proxy keeps the browser's `Host`
header, so meshi sets the session cookie for Vite's address.
`go run ../hack/devserver totp <user>` prints a local user's current
code; [development](../docs/development.md#the-local-dev-stack) has the
users and the other flags.

| Command             | What it does                                         |
| ------------------- | ---------------------------------------------------- |
| `npm run lint`      | ESLint, no warnings allowed                          |
| `npm run typecheck` | `tsc -b`                                             |
| `npm test`          | Vitest with Testing Library; the API is mocked (MSW) |
| `npm run build`     | Type-check and build into `dist/` (embedded by Go)   |
| `npm run e2e`       | Playwright against `hack/devserver` (see below)      |

`dist/` is not committed except `dist/.gitkeep`, which the build keeps so
that Go compiles without a built UI (`make build` then serves no UI).

## Layout

```
src/api/         API client, types, query hooks, the event stream (SSE)
src/auth/        sign-in: the token (in sessionStorage without sessions), providers, local
                 users with their steps, the idle limit, the user menu's dialogs
src/components/  shell, status badges, dialogs and the ui/ primitives
src/pages/       hosts list, host page, a terminal's page (terminal/), accounts, OS profiles (profiles/),
                 administration (admin/)
src/terminal/    a terminal on a host, without React: its messages, the screen (xterm.js, only here), pastes
src/lib/         formatting, labels, filters and the list's page in the URL, theme,
                 the ISPs and products by account type (providers.ts; every
                 supported type needs an entry, ui/providers_test.go checks),
                 the project's link and author (project.ts)
src/test/        fixtures, the mock API and render helpers for tests
e2e/             Playwright tests
```

Live updates: the UI reads `/api/v1/events` with `fetch` (the token goes
in a header; with a session, the cookie) and applies the events to the
query caches. While the stream is down it polls every 15 seconds and
reconnects with backoff, waiting at least the `Retry-After` of a `429`
or `503`.

What the UI offers follows the permissions per namespace that
`GET /api/v1/session` returns (`src/auth/auth-context.ts`, `can`). The
API checks every request again: the UI only leaves out what would be
refused. Every request carries `X-Meshi-CSRF: 1` (`src/api/client.ts`),
which meshi asks of changes that come without a bearer token. On an http
address a local user's requests also carry `X-Meshi-Page`, a value that the
tabs of the page give each other (`src/auth/page.ts`).

For what lets somebody in or gives a right meshi wants the second factor
again, and answers `403 second_factor_required`. No page has to know that:
the client then asks `src/auth/factor.ts`, which opens the dialog
(`src/auth/FactorDialog.tsx`), and sends the request again with the ticket
that the answer gave. When the person cancels, the page gets an error like
any other. Only the sentence of the question knows the routes (`purposeOf`):
add a new one there. The mock API asks for it with `asksAgain`.

The API shows an operation request in a host's `lastOperation` only once
the host controller takes it up. Until then the UI shows the operation
it requested as `Pending`, for at most ten minutes (`src/api/queries.ts`,
`withRequestedOperation`); the mock API in `src/test/mockApi.ts` keeps
requests apart the same way (`takeUpOperation` plays the controller).

## End-to-end tests

```sh
make -C .. ui-build ui-e2e
```

The dev server embeds `dist/` when it is compiled, so build the UI first.
Playwright then starts it with the port and tokens of `e2e/env.ts`,

```sh
go run ../hack/devserver --port 18080 \
  --token e2e-admin-token-for-playwright-tests-only \
  --viewer-token e2e-viewer-token-for-playwright-tests-only
```

and runs the inventory specs of `e2e/` in Chromium. The dev server keeps
everything in a new SQLite database; `make -C .. ui-e2e
DEV_STORE=kubernetes` runs the same tests with a Kubernetes API server
from envtest. The browsers come from `PLAYWRIGHT_BROWSERS_PATH`; install
them with `npx playwright install chromium` where none are present. The
tests change the dev server's hosts, so they run one at a time.
`e2e/login.spec.ts` logs in to the dev server's own SSH servers, with the
logins in `e2e/env.ts`; each of its tests puts their hosts back.
`e2e/phone.spec.ts`, and `e2e/auth-phone.spec.ts` with sign-in sessions,
open the pages in a window of 390 pixels: none may scroll sideways, only a
table in it. Add a new page there. A terminal's page has that test in
`e2e/auth-terminal.spec.ts`, in both directions.

That is the `token` suite, meshi with the shared tokens alone. `E2E_SUITE`
picks another:

```sh
E2E_SUITE=auth make -C .. ui-e2e                                   # the sign-in specs, Chromium
E2E_SUITE=auth E2E_BROWSERS=chromium,firefox,webkit make -C .. ui-e2e
E2E_SUITE=all make -C .. ui-e2e                                    # both suites
```

The `auth` suite runs `e2e/auth-*.spec.ts` (sessions of a token, local
users with TOTP and recovery codes, a lost phone, several tabs over
http, the fake OIDC and GitHub providers, the idle sign-out, the administration pages, namespaces, CSRF,
terminals on hosts, and auth mode none behind a proxy) against five servers that Playwright starts:

| Port | Server |
|---|---|
| 18081 | `--auth=all`: sign-in sessions, local users, fake identity providers |
| 18084 | `--auth=all --auth-idle-timeout 2m`, for the idle sign-out; without shared tokens |
| 18085 | `--auth=all --terminals`, for `e2e/auth-terminal.spec.ts`: while terminals are on, not everybody may change who has access |
| 18083 | `--auth=none --proxy-user-header X-Forwarded-User --trusted-proxies 127.0.0.1/32` |
| 18082 | `e2e/auth-proxy.mjs`, a proxy in front of 18083 that names the person |

Each browser of `E2E_BROWSERS` is a project `auth-<browser>` with its
own users (`alice-chromium`, `new-firefox`, …); only the first project
signs in as the bootstrap user, whose one-time password the specs read
from the server's banner. TOTP codes come from `e2e/totp.ts`. The
servers' audit logs are in `test-results/servers/audit-<port>.log`,
which some specs read to check what was recorded. The [full
checks](../docs/development.md#ci) run the `token` suite in Chromium and
the `auth` suite once per browser.

## A terminal on a host

`src/terminal/` keeps to the messages of [the API](../docs/api.md#a-terminal-on-a-host),
and `src/pages/terminal/` is the page. Its files are loaded with its route only, xterm.js
as a file of its own (`vite.config.ts`). What a server and a paste may do is decided in
`src/terminal/screen.ts`, the only file that imports the library; `screen.test.ts` runs the
library's own parser on what a server could try. One thing there the library does not
promise: `limitMarks` reaches into it. After an update of xterm.js run these,
and `tries` in the dev server's shell in a browser
([development](../docs/development.md#terminals-in-the-dev-stack)). In the other tests
`src/test/mockTerminal.ts` plays meshi's end of the WebSocket.

## Notes

- The page sets no inline scripts or styles: the API's Content Security
  Policy (`default-src 'self'`) holds.
- Memory is shown in GiB (1024-based), disks in GB/TB (1000-based), the
  way the providers sell them; hourly prices count 730 hours a month.
- `package-lock.json` was written with npm 11; `npm ci` works with npm 10.
