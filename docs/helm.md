<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# The Helm chart

`charts/meshi`, published as `oci://ghcr.io/ofzhur/charts/meshi`, is
how meshi is installed; clusterctl's components are rendered from it
too. This page says what the chart makes, how its CRDs, tokens and
accounts behave across upgrades, and how to use it with GitOps.
[Installation](install.md) is the how-to; [the chart's
README](../charts/meshi/README.md) lists every value.

## What it renders

| Object | Name (release `meshi`) | When |
|---|---|---|
| CustomResourceDefinition | `meshiaccounts.infrastructure.cluster.x-k8s.io`, `meshihosts.infrastructure.cluster.x-k8s.io` | `crds.install` (default) |
| ServiceAccount | `meshi` | `serviceAccount.create` (default); with `create: false`, `serviceAccount.name` names yours |
| ClusterRole and ClusterRoleBinding | `meshi-manager` | `rbac.create`, without `watchNamespaces` (or `rbac.scope: cluster`) |
| Role and RoleBinding in each watched namespace | `meshi-manager` | `rbac.create` with `watchNamespaces` (or `rbac.scope: namespaced`) |
| Role and RoleBinding in the release's namespace | `meshi-leader-election` | `rbac.create` |
| Secret | `meshi-api-tokens` | `api.auth.mode: token` without `api.auth.existingSecret` |
| Deployment | `meshi` | always |
| Service | `meshi` (port `http` 80, `metrics` 8082 when asked for) | always |
| Ingress | `meshi` | `ingress.enabled` |
| ServiceMonitor | `meshi` | `metrics.serviceMonitor.enabled` and the cluster serves `monitoring.coreos.com/v1` (or `force`) |
| PodDisruptionBudget | `meshi` | `podDisruptionBudget.enabled` |
| NetworkPolicy | `meshi` | `networkPolicy.enabled` |
| MeshiAccount | as in `accounts` | `accounts` given and the cluster serves the CRDs |
| Namespace | the release's | `createNamespace` (static manifests only) |
| Pod (`helm test`) | `meshi-test-healthz` | `helm test` |

Every object has the labels `app.kubernetes.io/name`, `instance`,
`version`, `managed-by`, `part-of: meshi`, `helm.sh/chart` and
`cluster.x-k8s.io/provider: infrastructure-meshi` (clusterctl's label of
a provider's objects), plus `commonLabels`. meshi's pods are selected by
`app.kubernetes.io/name`, `instance` and `component: manager`.

## The Deployment

One container, `manager`, from `ghcr.io/ofzhur/meshi` (the chart's
appVersion unless `image.tag` or `image.digest` say otherwise), with the
flags of [the design](design.md#flags-meshi):

```
--api-bind-address=:8080             the API and the UI (port http)
--health-probe-bind-address=:8081    /healthz (liveness), /readyz (readiness) (port health)
--metrics-bind-address=:8082         Prometheus metrics (port metrics; 0 with metrics.enabled false)
--leader-elect
--leader-election-namespace=$(POD_NAMESPACE)
--default-namespace=...              defaultNamespace, else the first watched namespace, else default
--watch-namespaces=a,b               watchNamespaces, when set
--default-sync-interval=15m          defaultSyncInterval
--max-concurrent-operations=4        maxConcurrentOperations
--auth-mode=token                    api.auth.mode
--tokens-dir=/etc/meshi/tokens       the tokens Secret, mounted read-only (token mode)
```

and `extraArgs` after them. The pod runs as user and group 65532,
non-root, with a read-only root file system (and an `emptyDir` on
`/tmp`), no capabilities, no privilege escalation and the
`RuntimeDefault` seccomp profile: the Pod Security Standard
`restricted`. The pod template carries a checksum of the tokens Secret
the chart renders, so an upgrade that changes it restarts meshi (meshi
also re-reads the token files by itself when they change).

## CRDs

Helm installs CRDs from a chart's `crds/` directory once and never
upgrades or deletes them. meshi's CRDs change with meshi, so the chart
renders them as ordinary templates instead, from `files/crds/` (copied
from `config/crd/bases` by `make generate`; CI checks the two agree):

- `helm upgrade` applies the new CRDs with the new meshi;
- `helm.sh/resource-policy: keep` (`crds.keep`, default on) keeps them
  when the release is uninstalled, and with them every account and host
  (deleting a CRD deletes all its objects);
- a later `helm install` of the same release name and namespace takes
  the kept CRDs over again;
- `crds.install: false` leaves them to you, for clusters where CRDs are
  managed apart: apply `files/crds/*.yaml` of the chart's version before
  installing or upgrading it.

## The API tokens

In token mode, meshi reads the files `admin` and `viewer` from
`/etc/meshi/tokens`: the keys of the tokens Secret. On the first
install the chart makes `<fullname>-api-tokens` with 48 random
characters per role. On every upgrade it looks the Secret up and keeps
it exactly as it is: a token you rotated with `kubectl patch`, a role
you turned off by emptying its key or by removing the key (an upgrade
makes no new token for it). Deleting the Secret and upgrading makes
new tokens.

The lookup needs the cluster. Where the chart is rendered without one
(`helm template`, Argo CD, `helm install --dry-run`), the chart would
make new tokens on every render; there, create the Secret yourself and
name it:

```console
$ kubectl -n meshi-system create secret generic meshi-tokens \
    --from-literal=admin="$(openssl rand -hex 32)" \
    --from-literal=viewer="$(openssl rand -hex 32)"
```

```yaml
api:
  auth:
    existingSecret: meshi-tokens
```

A Secret of your own is mounted as optional: until it exists, meshi
runs and refuses every API request. An external secrets operator or
sealed secrets can provide it.

With `api.auth.mode: none` there is no Secret and no mount; see
[installation](install.md#behind-an-authenticating-proxy) before using
it. The chart refuses to render that mode unless `networkPolicy.enabled`
is set and `networkPolicy.apiFrom` names who may reach the API port
(your authenticating proxy), or `api.auth.allowUnrestrictedNone: true`
says that something else limits who reaches meshi. Its notes then tell
you to open the UI through the proxy, not through a port-forward,
which would skip it.

## Rights

The manager rules, in the ClusterRole or in each watched namespace's
Role:

| API group | Resources | Verbs |
|---|---|---|
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts`, `meshihosts` | get, list, watch, create, update, patch, delete |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/status`, `meshihosts/status` | get, update, patch |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/finalizers` | update |
| `""` | `secrets` | get, create, update, patch, delete |
| `""`, `events.k8s.io` | `events` | create, patch |

plus `rbac.extraRules`. meshi reads the Secrets accounts name by name,
past its cache, and never lists or watches Secrets. In the release's
namespace, `meshi-leader-election` grants the Lease (`coordination.k8s.io`
`leases`: get, list, watch, create, update, patch, delete) and events.
The bindings name the chart's ServiceAccount, or `serviceAccount.name`
with `serviceAccount.create: false`; without a name the chart refuses
to render rather than bind meshi's rights to the namespace's `default`
ServiceAccount.
[Security](security.md#kubernetes-rbac) explains what each right is for
and what rights on meshi's objects mean for your servers.

## Accounts from values

For GitOps, accounts can be values. Each names a credentials Secret that
already exists in its namespace (`login` and `password` for
`hetzner-robot`, `token` for `hetzner-cloud`, see
[ISP accounts](accounts.md)):

```yaml
accounts:
  - name: robot-main            # at most 40 characters; host names append the server number
    namespace: infra            # default: the default namespace
    type: hetzner-robot
    existingSecret: robot-main-credentials
    description: Dedicated servers of the platform team
    syncInterval: 30m
    paused: false
    hostLabels:
      env: prod
    inspection:                 # optional SSH hardware inspection
      existingSecret: robot-main-ssh   # key ssh-privatekey
      user: root
      port: 22
      auto: false
    keep: false
```

Things to know:

- **They come with the second render.** Helm checks every object of a
  release against the cluster's APIs before it creates any, so it
  cannot create a `MeshiAccount` in the release that installs the
  `MeshiAccount` CRD. The chart therefore renders the accounts only when
  the cluster serves the CRDs: a first install that brings the CRDs
  creates no accounts (the notes say so), the next `helm upgrade`
  creates them. Argo CD renders again by itself; with Flux, or to have
  them at once, keep accounts as plain manifests applied after the
  release (a Flux Kustomization that `dependsOn` the HelmRelease).
- **Removing an account from the values deletes it, and its hosts with
  it** (with their labels, descriptions and maintenance flags; the
  servers at the ISP are not touched, and a new account lists them
  again). `keep: true` leaves the account in place when it leaves the
  values or the release is uninstalled.
- An account from values is Helm's: change it in the values, not with
  the UI, or the next upgrade puts the values back.
- With `watchNamespaces`, every account's namespace must be one of them.

## Metrics

meshi serves Prometheus metrics (controller-runtime's: reconciles,
work queues, Go runtime) on port 8082 unless `metrics.enabled` is false.
`metrics.service.enabled` adds the port to the Service;
`metrics.serviceMonitor.enabled` makes a ServiceMonitor (and adds the
port) when the cluster serves the Prometheus Operator's API, which
`helm template` cannot know: there, set `metrics.serviceMonitor.force`.

## Network policy

With `networkPolicy.enabled`, a NetworkPolicy lets in:

- port 8080 (the API and the UI) from `networkPolicy.apiFrom`, or from
  anywhere when it is empty;
- port 8081 (the probes) from anywhere;
- port 8082 (metrics) from `networkPolicy.metricsFrom`, or from
  anywhere when it is empty.

`networkPolicy.egress.enabled` restricts meshi's own connections to DNS,
the Kubernetes API (`apiServerPorts` to `apiServerTo`), HTTPS and SSH
(`sshPorts`) to `egress.to`, and `extraRules`. The default `to` is any
address but the link-local range (cloud metadata services); narrow it to
your servers' networks and the ISP APIs' addresses, and set
`apiServerTo` to the API server's addresses, as
[security](security.md#the-url-setting-and-outbound-requests) advises.
NetworkPolicies match addresses, not host names.

## GitOps

**Argo CD**, the chart from the OCI registry (register
`ghcr.io/ofzhur/charts` as a Helm repository with OCI enabled first):

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: meshi
  namespace: argocd
spec:
  project: default
  source:
    repoURL: ghcr.io/ofzhur/charts
    chart: meshi
    targetRevision: 0.1.0
    helm:
      valuesObject:
        api:
          auth:
            existingSecret: meshi-tokens    # Argo CD renders without lookup
  destination:
    server: https://kubernetes.default.svc
    namespace: meshi-system
  syncPolicy:
    automated: {}
    syncOptions:
      - CreateNamespace=true
```

**Flux**, a HelmRelease from an OCIRepository:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: meshi
  namespace: meshi-system
spec:
  interval: 1h
  url: oci://ghcr.io/ofzhur/charts/meshi
  ref:
    tag: 0.1.0
  layerSelector:
    mediaType: application/vnd.cncf.helm.chart.content.v1.tar+gzip
    operation: copy
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: meshi
  namespace: meshi-system
spec:
  interval: 1h
  chartRef:
    kind: OCIRepository
    name: meshi
```

Flux installs with Helm itself, so the chart's lookup keeps the tokens.

## Static manifests

`helm template` renders the chart for tools that apply YAML. Pass the
Kubernetes version (Helm 3 assumes 1.20, which the chart's `kubeVersion`
refuses) and, as above, a tokens Secret of your own:

```console
$ helm template meshi oci://ghcr.io/ofzhur/charts/meshi --version 0.1.0 \
    --namespace meshi-system --kube-version 1.34.0 --skip-tests \
    --set api.auth.existingSecret=meshi-tokens > meshi.yaml
```

Each release's `infrastructure-components.yaml` for clusterctl is made
this way by `hack/release-manifests.sh` (`make release-manifests`):
with the namespace object (`createNamespace`), without tokens, without
the test.

## How the chart is checked

`make chart-check` (CI runs it with Helm 3 and Helm 4) lints the chart,
renders it with every value set in `charts/meshi/ci/` and validates the
result with kubeconform against Kubernetes' schemas, the
`MeshiAccount` against its CRD's schema, checks what each value set must
render and that values it must refuse are refused, and that
`files/crds` is `config/crd/bases`. `make kind-test` builds the image,
installs the chart into a kind cluster, runs `helm test`, calls the API
with and without the token, upgrades with accounts and checks the
tokens stayed, and uninstalls. `make chart-docs` writes the chart's
README from `values.yaml`. [Development](development.md) has the rest.
