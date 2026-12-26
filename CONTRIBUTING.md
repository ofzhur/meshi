<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Contributing

Issues and pull requests are welcome. For a larger change (a new
provider type, a new field in `MeshiAccount` or `MeshiHost`, a new API
endpoint, work on step 2's provisioning) open an issue first, so that
the shape is agreed on before the code is written. The
[design](docs/design.md) says how meshi is built, the
[roadmap](docs/roadmap.md) where it is going.

## Issues

A good bug report says what you did, what you expected and what
happened, with:

- meshi's version (the UI's footer, `GET /api/v1/info`, or the image tag);
- the account and the host as YAML (`kubectl get macct,mhost -o yaml`),
  their conditions and events;
- meshi's log around the time of the problem.

[Troubleshooting](docs/troubleshooting.md#asking-for-help) shows how to
collect these. Replace credentials, tokens, SSH keys and real server
names, IDs and addresses with made-up ones before you post.

Vulnerabilities do not go into issues: see [SECURITY.md](SECURITY.md).

## Building and testing

You need:

- Go, the version `go.mod` names (with `GOTOOLCHAIN=auto` an older Go
  fetches it);
- Node.js 22.12 or later with npm, for the web UI;
- Docker, for the container image and for the tests of the packages and
  of Docker Compose only.

The `Makefile` has the targets; `make help` lists them:

```sh
make build         # bin/meshi, with the UI that ui/dist holds
make test          # the Go tests, those that need a store on each: envtest, SQLite, and PostgreSQL where there is a server
make test-envtest  # all Go tests, with envtest as the store
make test-sqlite   # the Go tests that need a store, with SQLite as the store, without envtest
make test-postgres # the same with PostgreSQL; MESHI_TEST_POSTGRES names a server for it
make test-short    # the Go unit tests only, without envtest
make envtest       # download kube-apiserver and etcd for envtest into bin/k8s
make fmt           # gofmt the Go code
make vet           # go vet
make generate      # deepcopy code, CRDs and RBAC from the types and markers; the CRDs into the chart
make ui-deps       # install the UI's dependencies (npm ci)
make ui-build      # build the UI into ui/dist, which the binary embeds
make ui-test       # lint, type-check and unit-test the UI
make ui-e2e        # the UI's Playwright tests against the dev server
make dev           # meshi on your machine against fake Hetzner APIs, on SQLite (DEV_STORE=kubernetes: envtest)
make docker-build  # the container image
make packages      # the deb and rpm packages into dist/
make package-test  # install, upgrade, run and remove the packages in containers
make compose-test  # run the files in deploy/compose with the image of your tree
```

- **Go tests.** Unit tests live next to the code. The integration
  tests run on three stores: a real kube-apiserver and etcd (envtest),
  which `make test` downloads into `bin/k8s` on first use, setting
  `KUBEBUILDER_ASSETS`, SQLite, which needs nothing, and PostgreSQL, for
  which `MESHI_TEST_POSTGRES` names a server. Without
  `KUBEBUILDER_ASSETS`, or with `-short`, the envtest suites are
  skipped ([three stores](docs/development.md#three-stores)).
- **No ISP accounts needed.** The Hetzner Robot and Cloud APIs are
  faked (`internal/fakehetzner`), and the SSH inspection's parsers are
  tested on recorded outputs. No test talks to a real ISP.
- **UI tests.** `make ui-test` runs ESLint, the TypeScript check and
  the Vitest and Testing Library tests; `make ui-e2e` builds meshi and
  runs the Playwright tests against the local dev stack. Run `make
  ui-deps` once first. [UI development](ui/README.md) has the details.
- **The local dev stack.** `make dev` runs meshi with a new SQLite
  database and fake Hetzner APIs on your machine. It needs no cluster
  and no envtest; `make dev DEV_STORE=kubernetes` runs it with a
  Kubernetes API server from envtest instead.
- **The UI in the binary.** `make build` embeds whatever `ui/dist`
  holds; run `make ui-deps ui-build` first for a binary that serves the
  UI.
- **Generated files.** After changing the types in `api/v1alpha1` or a
  kubebuilder marker, run `make generate` and commit what it changed:
  the deepcopy code, `config/crd/bases`, `config/rbac` and the chart's
  copy of the CRDs. Do not edit generated files by hand. A changed CRD
  also needs [a decision about the version of the stored
  objects](docs/design.md#versions); a test says so.

- **The packages and Docker Compose.** After a change in `packaging/` or
  `deploy/compose/`, run `make package-test` or `make compose-test`, and
  look at the commands in [the
  installation](docs/install.md#without-kubernetes): the tests use them.

[Development](docs/development.md) covers the toolchain, the dev stack,
the end-to-end and Helm tests, the packages, and releasing.

Before you push, run `make fmt vet test` for Go changes and `make
ui-test` for UI changes.

## Pull requests

- **One topic per pull request.** It is squashed on merge, so the
  title becomes the commit message: say what changed and why, in a
  sentence.
- **New behaviour comes with a test**: a unit test next to the code,
  an integration test on each store for controller behaviour, a Vitest
  test for a UI component, a Playwright test for a flow through the UI.
- **Documentation changes with the code.** A change that users see
  updates its documentation in the same pull request: a new field in
  `docs/reference.md`, a new endpoint in `docs/api.md` and
  `internal/apiserver/openapi.yaml`, a new chart value in
  `charts/meshi/README.md`, a new flag in `docs/design.md`, and the
  guide that describes the behaviour. [Where documentation
  lives](docs/README.md#where-documentation-lives) says which file
  holds what.
- **Follow the design.** Use the shared helpers in
  `api/v1alpha1/meta.go` (label and annotation keys, host names, the
  operation request, the phase) instead of repeating them. Nothing that
  changes a server runs in an HTTP handler: the API writes a request
  into the object, and the host controller runs it. meshi never does
  anything destructive by itself.
- **Go code** is `gofmt`ed and `go vet` clean, and its errors say what
  failed and on what.
- **Open it as a draft while you still push to it.** CI runs
  on a pull request once it is ready for review, the checks, the Go tests
  and the packages, and skips one that changes only documentation; the
  longer checks run on request ([CI](docs/development.md#ci)).

## File headers

Every source file starts with the project's header, in the file's
comment syntax. JSON files have none. Keep the header as it is when
you change a file, and put it at the top of every new one.

Go (a `//go:build` line, where there is one, comes before it):

```go
// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller
```

TypeScript and JavaScript:

```ts
// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useState } from 'react';
```

YAML, the Makefile and shell scripts:

```yaml
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0

apiVersion: v1
```

Markdown and HTML (in HTML, after the `<!doctype html>` line):

```markdown
<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Title
```

CSS takes the same lines in a `/* ... */` block. Generated Go code gets
the header from `hack/boilerplate.go.txt` through `make generate`.

## Commits and authorship

- Commits are authored by you, under your own name and e-mail address,
  as git's `user.name` and `user.email` set them.
- No AI attribution: no `Co-Authored-By` trailers, "generated with"
  lines or links that name an AI tool or assistant, in commit messages,
  pull request descriptions or files. You answer for what you submit,
  whichever tools helped you write it.
- A commit message says what changed and why; the first line is a
  short sentence.

## Test data

- **No real credentials, server names, IDs or addresses** in code,
  tests, fixtures, documentation or screenshots. The examples in the
  docs use the accounts `robot-main` and `cloud-main` and hosts such as
  `robot-main-2345678`; follow them.
- **Addresses from the documentation ranges:** 192.0.2.0/24,
  198.51.100.0/24 and 203.0.113.0/24 for IPv4, 2001:db8::/32 for IPv6,
  `00:00:5e:00:53:xx` for MAC addresses, `example.com` and
  `example.org` for domain names.
- **Credentials are placeholders**: a Robot login like `#ws+AbCdEfGh`,
  `<web service password>`, `<Hetzner Cloud API token>`. Keys for tests
  are generated by the test, never committed from a real machine.
- **Recorded outputs** for the inspection's parsers
  (`internal/inspect/inspecttest/recordings`) are scrubbed before they
  are committed: serial numbers, MAC addresses, host names and
  addresses replaced with made-up ones.
- **Screenshots** of the UI are taken from the local dev stack
  (`make dev`), never from a real account.
- **New fixtures go into the fakes.** A test that needs another server
  or another answer from Hetzner extends `internal/fakehetzner`.

## License

meshi is licensed under the [Apache License 2.0](LICENSE). By
contributing you agree that your contribution is licensed under it,
like the rest of meshi.
