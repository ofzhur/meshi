<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Development

How to build meshi, run it on your machine, test it and release it.
[CONTRIBUTING](../CONTRIBUTING.md) has the rules for pull requests;
[design](design.md) the architecture.

## Toolchain

| Tool | Version | For |
|---|---|---|
| Go | the one `go.mod` names (`GOTOOLCHAIN=auto` fetches it) | meshi, its tests, the dev stack |
| Node.js and npm | 22.12 or later | the web UI |
| Docker with Buildx | 23 or later | the image, `make kind-test` |
| Helm | 3.8 or later, or 4 | the chart; `make` builds one into `bin/` if none is on `PATH` |
| kubeconform, helm-docs | | chart checks and docs; `make` builds them into `bin/` likewise |
| kind | 0.30 or later | `make kind-test` only |

Everything `make` downloads goes into `bin/` (ignored by git):
envtest's `kube-apiserver` and `etcd` under `bin/k8s/`, and the chart
tools.

### ump next to meshi

meshi talks to ISPs through [ump](https://github.com/ofzhur/ump)'s
provider layer (`github.com/ofzhur/ump/pkg/provider`). While both are
developed together, `go.mod` replaces the module with a checkout next to
meshi's:

```
replace github.com/ofzhur/ump => ../ump
```

so check both out side by side:

```console
$ git clone https://github.com/ofzhur/ump.git
$ git clone https://github.com/ofzhur/meshi.git
$ cd meshi
```

CI does the same (`.github/actions/checkout-ump`; the repository variable
`UMP_REF` picks ump's branch). Before a release the replace goes and
`go.mod` requires a released ump ([releasing](#releasing)).

## Make targets

`make help` lists them all.

| Target | What it does |
|---|---|
| `make build` | `bin/meshi`, with whatever `ui/dist` holds (run `make ui-deps ui-build` first for a binary with the UI) |
| `make test` | the Go tests with the race detector, the envtest suites included (downloads envtest first) |
| `make test-short` | the Go unit tests only |
| `make envtest` | download `kube-apiserver` and `etcd` for envtest into `bin/k8s/<version>` |
| `make fmt`, `make vet` | `gofmt -w`, `go vet ./...` |
| `make generate` | deepcopy code, CRDs and RBAC from the types and markers; copies the CRDs into the chart |
| `make ui-deps` | `npm ci` in `ui/` |
| `make ui-build` | build the UI into `ui/dist`, which the binary embeds |
| `make ui-test` | ESLint, the TypeScript check, Vitest |
| `make ui-e2e` | Playwright against the dev stack |
| `make dev` | the dev stack: meshi with a local API server and fake Hetzner APIs |
| `make docker-build` | the image `IMG` (default `ghcr.io/ofzhur/meshi:<git describe>`), from a `go.mod` without the ump replace |
| `make docker-build-dev` | the image, with the ump checkout in `UMP_DIR` (`../ump`) as the build context `ump` |
| `make chart-check` | lint the chart, validate what it renders, check the refusals and that its CRDs are current |
| `make chart-docs` | write `charts/meshi/README.md` from `values.yaml` and `README.md.gotmpl` |
| `make kind-test` | build the image, install the chart into kind, `helm test`, upgrade, uninstall |
| `make chart-package` | package the chart into `out/` |
| `make release-manifests` | clusterctl's `infrastructure-components.yaml` and `metadata.yaml` into `out/` |

Variables: `VERSION` (default `git describe`) is stamped into the
binary and the image; `IMG` names the image; `HELM`, `KUBECONFORM`,
`HELM_DOCS`, `KIND` override the tools; `KUBERNETES_VERSION` is the
version manifests are validated against.

## The local dev stack

```console
$ make dev
```

runs `hack/devserver`: a Kubernetes API server and etcd from envtest
(no cluster, no kubelet), the fake Hetzner Robot and Cloud APIs of
`internal/fakehetzner` with made-up servers, and meshi's controllers,
API and UI against them, on <http://localhost:8080>. It seeds two
accounts in the namespace `default`, `robot-demo` and `cloud-demo`,
syncing every minute, and prints the admin and viewer tokens
(`dev-admin-token-for-local-development-only`,
`dev-viewer-token-for-local-development-only`), a kubeconfig for
`kubectl get macct,mhost`, and the fakes' URLs and credentials. Accounts
you add in the UI talk to the fakes: a Hetzner Cloud account with the
fake's token (`e2e-cloud-token`) lists the fake project's servers, one
with any other token fails its sync as a wrong token does. Nothing
reaches a real ISP.

`go run ./hack/devserver -h` lists its flags: `--port` (8080),
`--address` (127.0.0.1), `--token`, `--viewer-token`, `--ui-dir` (serve
a build from disk), `-v` (the providers' calls) and `--no-meshi` (the
API server, the fakes and the demo accounts only, to run `go run
./cmd/meshi --kubeconfig <its kubeconfig>` or the image yourself, in a
debugger for instance). It needs envtest's
binaries in `KUBEBUILDER_ASSETS` or `bin/k8s/<version>` (`make
envtest`). envtest runs no garbage collector, so the dev server deletes
the hosts and Secrets of a deleted account itself, as a cluster would.
Ctrl-C stops it and removes its temporary directory.

The dev server embeds `ui/dist` as it was when it was compiled: build
the UI first for the UI as it is now, or work on the UI with Vite's dev
server (next section). The SSH inspection cannot run there (the fakes'
addresses are documentation addresses that nothing answers on).

## Working on the UI

```console
$ make ui-deps
$ make dev                      # the API on :8080
$ cd ui && npm run dev          # the UI on :5173
```

Vite serves the UI on <http://localhost:5173> with hot reloading and
proxies `/api` and `/healthz` to `http://localhost:8080`;
`MESHI_API=http://host:port npm run dev` proxies to another meshi (a
port-forward to a cluster's, for instance). `meshi --ui-dir ui/dist`
serves a build from disk instead of the embedded one. [UI
development](../ui/README.md) has the UI's stack, layout and tests.

## Tests

- **Go unit tests** next to the code (`make test-short`): conversions,
  names, phases, parsers on recorded outputs, handlers on
  controller-runtime's fake client, auth.
- **Integration tests** with envtest (`make test`): a real
  kube-apiserver and etcd, the fake Hetzner APIs, the controllers. They
  need `KUBEBUILDER_ASSETS`, which `make test` sets to
  `bin/k8s/<version>`; to run one in your editor, set it there too:

  ```console
  $ make envtest
  $ KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.34.1 go test ./internal/controller/ -run TestRobotAccountSync -v
  ```

  Without it (or with `-short`) the envtest suites are skipped.
- **UI** (`make ui-test`): Vitest and Testing Library, the API mocked.
- **End to end** (`make ui-e2e`): Playwright drives Chromium against the
  dev stack. Once: `cd ui && npx playwright install chromium` (CI adds
  `--with-deps` for the system libraries).
- **Helm** (`make chart-check`): `helm lint`, `helm template` with each
  value set in `charts/meshi/ci/` piped to kubeconform (`-strict`,
  Kubernetes' schemas, and `MeshiAccount` against its CRD's schema made
  by `hack/crdschema`), what each set must render, values the chart
  must refuse, and the chart's CRDs equal to `config/crd/bases`. A new
  value gets a line in a `ci/` set and, with `make chart-docs`, a row in
  the chart's README.
- **kind** (`make kind-test`, `hack/kind-test.sh`): the image installed
  with the chart into a kind cluster (Kubernetes 1.34 by default,
  `KIND_NODE_IMAGE`), `helm test`, the API with and without the admin
  token, an upgrade that keeps the tokens and creates an account from
  values, an uninstall that keeps the CRDs. `KEEP_CLUSTER=1` leaves the
  cluster for a look around.

No test talks to a real ISP or uses real credentials, server names,
IDs or addresses: the documentation ranges (192.0.2.0/24,
198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32) and made-up names only.

## The image

The `Dockerfile` builds in three stages: the UI with Node
(`npm ci`, `npm run build`), the binary with Go (`CGO_ENABLED=0`,
`-trimpath`, the version stamped with `-ldflags`), cross-compiled for
`TARGETOS`/`TARGETARCH` on the build machine's platform, and the final
image on `gcr.io/distroless/static:nonroot` as user 65532. Multi-arch:

```console
$ docker buildx build --platform linux/amd64,linux/arm64 -t <registry>/meshi:dev .
```

While `go.mod` replaces ump, `make docker-build` refuses to build (a
release image builds against a published ump); `make docker-build-dev`
passes `--build-context ump=../ump`, which fills the Dockerfile's
otherwise empty stage `ump`.

The base images (`node:22-alpine`, `golang:1.26`,
`gcr.io/distroless/static:nonroot`) are pinned by the digest of their
multi-arch index, so a build uses the same images until the `Dockerfile`
changes. Dependabot (`.github/dependabot.yml`) opens weekly pull
requests with new digests, and with updates of the actions and the UI's
npm packages. A new Go or Node.js version, and the Go modules (which
Dependabot cannot resolve while `go.mod` replaces ump), are updated by
hand.

## CI

`.github/workflows/ci.yml` runs on pull requests and on `main`:

| Job | What |
|---|---|
| Go | gofmt, `go vet`, envtest binaries, `make test`, `make build` |
| UI | `npm ci`, lint, type-check, tests, build |
| Helm (Helm 3 and 4) | `make chart-check`, the chart's README up to date, `make release-manifests` validated with kubeconform |
| Install into kind | `make kind-test` |
| Image | the image for linux/amd64 and linux/arm64, not pushed |
| UI end to end | Playwright against the dev stack, the report kept on failure |

Actions are pinned to commit SHAs. The workflow's token may only read
the repository (`permissions: contents: read`), and checkouts do not
keep it (`persist-credentials: false`), so a later step cannot push
with it.

## Releasing

A release is a tag `vX.Y.Z` (or `vX.Y.Z-rc.N`, a pre-release) on
`main`. `.github/workflows/release.yml` then:

1. builds and pushes the image `ghcr.io/ofzhur/meshi` for linux/amd64
   and linux/arm64, tagged `vX.Y.Z`, `X.Y.Z` and `X.Y`, with provenance
   and an SBOM;
2. packages the chart with version and appVersion `X.Y.Z` and pushes it
   to `oci://ghcr.io/ofzhur/charts/meshi`;
3. renders clusterctl's `infrastructure-components.yaml` and copies
   `metadata.yaml` (`make release-manifests`);
4. creates the GitHub release with those two files and the chart's
   package, and notes generated from the pull requests.

Before tagging:

- **ump is released and required.** `go.mod` must not replace ump (the
  release workflow refuses it):

  ```console
  $ go mod edit -dropreplace=github.com/ofzhur/ump
  $ go get github.com/ofzhur/ump@vA.B.C
  $ go mod tidy && make test
  ```

- **`metadata.yaml` has the release series.** A new minor version
  (`v0.2.0`) needs its series (`major: 0, minor: 2`) and the Cluster
  API contract it implements; clusterctl refuses a version whose series
  is missing.
- **The chart's `version` and `appVersion`** in `Chart.yaml` may stay as
  they are: the workflow sets both from the tag. Bump them in the
  repository after a release so that `main` renders the next version.
- **Generated files are current**: `make generate chart-docs` changes
  nothing.

Then:

```console
$ git tag -a v0.1.0 -m "meshi v0.1.0"
$ git push origin v0.1.0
```

To try the release steps locally: `make chart-package release-manifests
VERSION=v0.1.0` writes the chart package and the clusterctl files into
`out/`.

### clusterctl's local repository

For Cluster API's tilt setup or `clusterctl` against unreleased
components, `clusterctl-settings.json` describes the provider
(`infrastructure-meshi`) for Cluster API's
`cmd/clusterctl/hack/create-local-repository.py`: run `make
release-manifests` first; the script builds `out/` (a kustomization of
`infrastructure-components.yaml`) and takes `metadata.yaml` from the
repository's root.
