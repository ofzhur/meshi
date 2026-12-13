<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Installation

meshi installs into the Cluster API management cluster (or any cluster
you keep the inventory in) as one Deployment with its CRDs, RBAC, a
Service and the Secret with the API tokens. There are two ways:

- **Helm**, the chart `oci://ghcr.io/ofzhur/charts/meshi` (or
  `charts/meshi` in a checkout): every option, upgrades, GitOps.
- **clusterctl**, `clusterctl init --infrastructure meshi`: the same
  objects, rendered from the chart for each release, for those who
  manage their providers with clusterctl.

> **Step 1 installs the inventory only.** meshi keeps the inventory of
> your ISP accounts' servers and operates them (refresh, inspection,
> power). It does not provision clusters yet: there are no
> `MeshiCluster` or `MeshiMachine` objects, and Cluster API does not use
> meshi's hosts until step 2 ([roadmap](roadmap.md)). Installing it next
> to Cluster API is safe: it touches nothing of Cluster API's.
> [Cluster API](cluster-api.md) walks through a management cluster with
> meshi and shows what step 2 will add.

The examples use the release `meshi` in the namespace `meshi-system`.
The chart's every value, with its default, is in
[its README](../charts/meshi/README.md); [the chart](helm.md) explains
what it renders and why.

## Requirements

- Kubernetes 1.31 or later, and the rights to install CRDs and RBAC
  (cluster-admin, or the namespaced rights of
  [Restricting meshi to namespaces](#restricting-meshi-to-namespaces)
  plus CRDs).
- Helm 3.8 or later (OCI charts); Helm 4 works too.
- Outbound HTTPS from meshi's pod to the ISP APIs
  (`robot-ws.your-server.de`, `api.hetzner.cloud`), and SSH to your
  servers if you use [hardware inspection](accounts.md).
- Nodes for `linux/amd64` or `linux/arm64`.

## Install with Helm

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

A version: `--version 0.1.0`. From a checkout of the repository:

```console
$ helm install meshi charts/meshi --namespace meshi-system --create-namespace
```

With your values in a file (see [Values that matter](#values-that-matter)):

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace -f meshi-values.yaml
```

Then wait for it and check it:

```console
$ kubectl -n meshi-system rollout status deploy/meshi
$ helm test meshi -n meshi-system
```

`helm test` runs a pod that asks meshi's `/healthz` through the
Service. The notes Helm prints after the install say the same as the
next section.

## Sign in

The chart made the Secret `meshi-api-tokens` with a random token for
each role: `admin` may do everything, `viewer` may only look. Read the
admin token, forward a port to the Service and open the UI:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080> and paste the token. The same token
works for the [REST API](api.md):

```console
$ TOKEN=$(kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d)
$ curl -s -H "Authorization: Bearer $TOKEN" http://localhost:8080/api/v1/info
```

Then add an account: [getting started](getting-started.md) walks
through it, [ISP accounts](accounts.md) has the details per provider.
[Security](security.md#api-tokens) explains rotating tokens and
turning a role off; upgrades keep whatever the Secret holds.

## Values that matter

| Value | Default | What for |
|---|---|---|
| `image.tag`, `image.digest` | the chart's appVersion | Pin the image (a digest for immutability). |
| `replicaCount` | `1` | More replicas serve the API and the UI; the controllers run in the leader only (`leaderElection.enabled`, keep it on). Add `podDisruptionBudget.enabled` with more than one. |
| `watchNamespaces` | all | Namespaces meshi watches for accounts and hosts. With some, meshi's rights become Roles in them ([below](#restricting-meshi-to-namespaces)). |
| `defaultNamespace` | first watched, else `default` | Where the UI and the API put accounts that name no namespace. |
| `defaultSyncInterval` | `15m` | The sync interval of accounts that set none. Hetzner Robot allows 200 requests an hour per account; a listing costs one plus one per server. |
| `maxConcurrentOperations` | `4` | Host operations (refresh, inspect, power) at once. |
| `api.auth.mode` | `token` | `none` only behind an authenticating proxy ([below](#behind-an-authenticating-proxy)); the chart then wants `networkPolicy.apiFrom` or `api.auth.allowUnrestrictedNone`. |
| `api.auth.existingSecret` | | Your own Secret with the keys `admin` and `viewer`, instead of the chart's. Needed where the chart is rendered without the cluster (`helm template`, Argo CD). |
| `ingress.*` | off | An Ingress for the UI and the API ([below](#an-ingress)). |
| `metrics.serviceMonitor.enabled` | off | A ServiceMonitor for the Prometheus Operator; the metrics are on port 8082 either way. |
| `networkPolicy.enabled` | off | Who may reach meshi (`apiFrom`, `metricsFrom`) and, with `networkPolicy.egress.enabled`, where meshi may go. |
| `crds.install`, `crds.keep` | on, on | Install and upgrade the CRDs with the release; keep them when it is uninstalled. |
| `accounts` | none | Accounts as values, for GitOps ([the chart](helm.md#accounts-from-values)). |
| `resources`, `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints`, `priorityClassName` | | Scheduling as usual. |
| `extraArgs` | | More flags, such as `--zap-log-level=debug` ([flags](design.md#flags-meshi)). |

meshi runs as a non-root user (65532) with a read-only root file
system, no capabilities and the `RuntimeDefault` seccomp profile; the
chart's defaults pass the Pod Security Standard `restricted`.

## Exposing the UI

The UI and the API are one HTTP port (the Service's port 80, the
container's 8080). meshi serves plain HTTP; tokens, credentials and SSH
keys travel in its requests, so it is reached only through TLS:

- **port-forward**, as above: through the Kubernetes API server's TLS.
  Enough for a few operators (in token mode; see
  [below](#behind-an-authenticating-proxy) for `none`).
- **An Ingress** that terminates TLS.
- **An authenticating proxy** (single sign-on) in front.

Serve meshi at the root of a host name of its own
(`https://meshi.example.com/`), not under a path of another site.

### An Ingress

```yaml
ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: example-issuer
    # the UI's live event stream is a long-lived response
    nginx.ingress.kubernetes.io/proxy-buffering: "off"
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
  hosts:
    - host: meshi.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: meshi-tls
      hosts: [meshi.example.com]
```

Everyone who reaches the host sees the sign-in page; the tokens decide
what they may do. To keep meshi's Service to the Ingress controller,
add:

```yaml
networkPolicy:
  enabled: true
  apiFrom:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: ingress-nginx
```

### Behind an authenticating proxy

`api.auth.mode: none` (`--auth-mode none`) turns token checks off:
every request is admin's, and the UI signs in by itself. Use it **only**
behind a proxy that authenticates people, such as
[oauth2-proxy](https://oauth2-proxy.github.io/oauth2-proxy/) with your
single sign-on, and **only** with a NetworkPolicy that lets nothing but
the proxy reach meshi; without one, every pod in the cluster can call
meshi's Service as admin:

```yaml
api:
  auth:
    mode: none
networkPolicy:
  enabled: true
  apiFrom:
    - podSelector:
        matchLabels:
          app.kubernetes.io/name: oauth2-proxy
```

The chart refuses to render `mode: none` unless `networkPolicy.enabled`
is on and `networkPolicy.apiFrom` names who may reach the API port. If
something else limits who reaches meshi (a policy you manage yourself,
a service mesh), say so with `api.auth.allowUnrestrictedNone: true`.

Point the proxy's upstream at `http://meshi.meshi-system.svc.cluster.local:80/`
and your Ingress at the proxy, not at meshi (leave the chart's
`ingress.enabled` off). Open the UI through the proxy, not with
`kubectl port-forward`: a port-forward skips the proxy, and while it
runs every program on your machine, and any web page open in your
browser (by DNS rebinding), can act as admin. The chart's notes say the
same. Restrict the proxy to the people who may operate
servers: there is no viewer in this mode. ingress-nginx's external
authentication (`nginx.ingress.kubernetes.io/auth-url` pointing at
oauth2-proxy) works as well; then the chart's Ingress may carry those
annotations, and `apiFrom` names the Ingress controller.
[Security](security.md#behind-an-authenticating-proxy) has an
oauth2-proxy example and what to watch for (cookies, cross-site
requests).

You can also keep token mode behind a proxy: the proxy decides who
reaches meshi, the token what they may do.

## Restricting meshi to namespaces

By default meshi watches every namespace and its rights are granted
cluster-wide. To keep accounts in a few namespaces:

```yaml
watchNamespaces: [infra, team-a]
defaultNamespace: infra
```

The chart then grants meshi's rules with a Role and RoleBinding in each
of them instead of a ClusterRole (`rbac.scope: auto`; `cluster` keeps
the ClusterRole, `namespaced` insists on Roles). The namespaces must
exist before the install. Leader election's Lease and events stay in
`meshi-system`. `defaultNamespace` and every account from values must
be among `watchNamespaces`; the chart refuses values that are not.

## Upgrade

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system --reuse-values
```

or with your values file instead of `--reuse-values`. An upgrade:

- updates the CRDs (they are templates of the chart, not in `crds/`,
  which Helm would never update);
- keeps the API tokens as the Secret holds them (rotated tokens and
  roles turned off included);
- restarts meshi; the API is back as soon as the new pod is ready. A
  refresh, inspection, power on or power off that was running when the
  leader stopped runs again; a reboot or reset is not sent twice: it
  ends Failed with `interrupted: ...`, and you ask again if it is still
  needed ([operations](hosts.md#operations)).

Read the release notes for changes to values. `helm rollback` returns to
an earlier release, CRDs included; meshi's objects stay as they are.

## Uninstall

```console
$ helm uninstall meshi -n meshi-system
```

This removes meshi, its RBAC, its Service and the tokens Secret. It
**keeps**:

- the CRDs (`crds.keep`), and so every `MeshiAccount` and `MeshiHost`
  with the operators' labels, descriptions and maintenance flags: a
  later install finds them again;
- the accounts' credentials Secrets and SSH key Secrets in the accounts'
  namespaces;
- accounts from values that have `keep: true`.

Your servers at the ISPs are not touched either way. To remove
everything:

```console
$ kubectl delete macct --all -A        # the hosts go with their accounts
$ kubectl delete crd meshiaccounts.infrastructure.cluster.x-k8s.io meshihosts.infrastructure.cluster.x-k8s.io
$ kubectl delete namespace meshi-system
```

Deleting the CRDs first deletes every account and host at once.

## clusterctl

This is the reference; [Cluster API](cluster-api.md) is the
walkthrough, from an empty cluster to a management cluster with Cluster
API and meshi, with the clusterctl version you need.

meshi is not in clusterctl's built-in provider list; tell clusterctl
where its releases are, in `~/.cluster-api/clusterctl.yaml`:

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
```

Then:

```console
$ clusterctl init --infrastructure meshi           # the latest release
$ clusterctl init --infrastructure meshi:v0.1.0    # a version
```

clusterctl reads the release's `metadata.yaml` (the release series
v0.1 implements the Cluster API contract `v1beta2`) and applies its
`infrastructure-components.yaml`: the namespace `meshi-system`, the
CRDs, RBAC, the Service and the Deployment, as the chart renders them
with its defaults. `--target-namespace` puts them into another
namespace. clusterctl upgrades and deletes the provider as any other
(`clusterctl upgrade apply`, `clusterctl delete --infrastructure meshi`).

The components carry no tokens (a published file must not hold tokens
everyone knows): meshi refuses every API request until the Secret
`meshi-api-tokens` exists. Create it once:

```console
$ kubectl -n meshi-system create secret generic meshi-api-tokens \
    --from-literal=admin="$(openssl rand -hex 32)" \
    --from-literal=viewer="$(openssl rand -hex 32)"
```

meshi picks the tokens up within a minute or two, without a restart.
For anything beyond the defaults (an Ingress, namespaces, resources),
install with Helm instead; a provider is installed one way, not both.

## Air-gapped clusters

Mirror the image `ghcr.io/ofzhur/meshi:<version>` (and, for `helm
test`, `docker.io/curlimages/curl`) and the chart
(`helm pull oci://ghcr.io/ofzhur/charts/meshi --version <version>`)
into your registry, and set `image.repository`, `tests.image.repository`
and `imagePullSecrets`. meshi itself needs to reach only the Kubernetes
API, the ISP APIs and your servers.

## See also

- [Cluster API](cluster-api.md): meshi in a Cluster API management
  cluster, today and in step 2.
- [The chart](helm.md): what it renders, the CRDs and tokens across
  upgrades, accounts from values, GitOps.
- [Chart values](../charts/meshi/README.md): every value.
- [Security](security.md): tokens, RBAC, network exposure.
- [Troubleshooting](troubleshooting.md): a pod that does not start, an
  account that does not sync.
