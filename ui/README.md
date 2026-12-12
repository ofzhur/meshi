<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# meshi UI

The web UI of meshi, the CAPSHI inventory: see the hosts of your ISP
accounts and operate them. It talks only to the meshi API
([docs/api.md](../docs/api.md)) and is embedded into the meshi binary
(`ui/embed.go`), so it is served from the same origin as the API.

Vite, React 19, TypeScript (strict), TanStack Query and Table, React
Router and Tailwind CSS 4. The components are our own (`src/components/ui`).

## Develop

Node 22.12 or newer.

```sh
npm ci
make -C .. dev     # the API on :8080: envtest, fake Hetzner APIs and meshi
npm run dev        # the UI on :5173, /api and /healthz proxied to :8080
```

`MESHI_API=http://host:port npm run dev` proxies to another API.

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
src/auth/        token sign-in; the token lives in sessionStorage
src/components/  shell, status badges, dialogs and the ui/ primitives
src/pages/       hosts list, host page, accounts
src/lib/         formatting, labels, filters and the list's page in the URL, theme
src/test/        fixtures, the mock API and render helpers for tests
e2e/             Playwright tests
```

Live updates: the UI reads `/api/v1/events` with `fetch` (the token goes
in a header) and applies the events to the query caches. While the
stream is down it polls every 15 seconds and reconnects with backoff.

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

and runs `e2e/` in Chromium. The browsers come from
`PLAYWRIGHT_BROWSERS_PATH`; install them with `npx playwright install
chromium` where none are present. The tests change the dev server's
hosts, so they run one at a time.

## Notes

- The page sets no inline scripts or styles: the API's Content Security
  Policy (`default-src 'self'`) holds.
- Memory is shown in GiB (1024-based), disks in GB/TB (1000-based), the
  way the providers sell them; hourly prices count 730 hours a month.
- `package-lock.json` was written with npm 11; `npm ci` works with npm 10.
