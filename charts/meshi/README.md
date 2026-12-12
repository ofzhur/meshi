<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0

Generated from README.md.gotmpl and values.yaml by `make chart-docs`
(helm-docs); edit those, not README.md.
-->

# meshi Helm chart

CAPSHI, the Cluster API infrastructure provider meshi: an inventory of the servers in your ISP accounts (Hetzner Robot, Hetzner Cloud) with a REST API and a web UI to see and operate them.

![Version: 0.1.0](https://img.shields.io/badge/Version-0.1.0-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: 0.1.0](https://img.shields.io/badge/AppVersion-0.1.0-informational?style=flat-square)

The chart installs meshi (the controllers, the inventory API and the web
UI, one binary), its CRDs `MeshiAccount` and `MeshiHost`, RBAC, a Service
and the Secret with the API tokens. Step 1 of CAPSHI is the inventory;
provisioning hosts into clusters comes with step 2.

## Requirements

Kubernetes: `>=1.31.0-0`

## Install

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

From a checkout of the repository: `helm install meshi charts/meshi
--namespace meshi-system --create-namespace`.

Read the admin token and open the UI:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

and browse to <http://localhost:8080>.
[Installation](../../docs/install.md) covers upgrades, uninstalling,
exposing the UI and clusterctl.

## What to know

- **CRDs are templates**, not in `crds/`, so `helm upgrade` updates them.
  They are kept when the release is uninstalled (`crds.keep`): deleting
  them deletes every account and host. `crds.install: false` leaves them
  to you (`files/crds/`).
- **API tokens.** The chart creates `<fullname>-api-tokens` with a random
  token for the roles `admin` and `viewer`, and keeps it exactly as it is
  across upgrades: rotated tokens stay, and a role turned off by emptying
  or removing its key stays off. Where the chart
  is rendered without access to the cluster (`helm template`, Argo CD),
  it cannot look the Secret up and would make new tokens on every render:
  create the Secret yourself and name it in `api.auth.existingSecret`.
- **`api.auth.mode: none`** turns authentication off: every request is
  admin's. Only behind an authenticating proxy, with
  `networkPolicy.enabled` and `networkPolicy.apiFrom` letting only the
  proxy in; the chart refuses to render the mode without them, unless
  `api.auth.allowUnrestrictedNone: true` says that something else limits
  who reaches meshi. Open the UI through the proxy then, not with a
  port-forward.
- **Rights.** Without `watchNamespaces`, meshi's rights on its resources,
  Secrets and events are granted cluster-wide (a ClusterRole). With
  `watchNamespaces`, a Role in each of them instead (`rbac.scope`).
  meshi reads Secrets by name and never lists them. Leader election's
  Lease is in the release's namespace. With `serviceAccount.create:
  false`, name the ServiceAccount meshi runs as in `serviceAccount.name`;
  the chart refuses to bind meshi's rights to the namespace's `default`
  one.
- **Accounts from values** (`accounts`) are for GitOps: each names a
  credentials Secret that exists. Helm cannot create objects of a CRD it
  installs in the same release, so they are rendered once the cluster
  serves the CRDs: on a first install that also installs the CRDs, run
  `helm upgrade` once more (NOTES says so). Deleting an account deletes
  its hosts; `keep: true` leaves it in place when it leaves the values.
- **`helm test`** checks that meshi answers `/healthz` through its
  Service.
- Every object is labeled `cluster.x-k8s.io/provider:
  infrastructure-meshi`, as clusterctl labels a provider's objects.

## Examples

Behind ingress-nginx with TLS from cert-manager:

```yaml
ingress:
  enabled: true
  className: nginx
  annotations:
    cert-manager.io/cluster-issuer: example-issuer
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

Watching two namespaces, with Roles there instead of a ClusterRole, two
replicas and a disruption budget:

```yaml
watchNamespaces: [infra, team-a]
defaultNamespace: infra
replicaCount: 2
podDisruptionBudget:
  enabled: true
```

An account in GitOps (the Secret `robot-main-credentials` with `login`
and `password` exists in `infra`):

```yaml
accounts:
  - name: robot-main
    namespace: infra
    type: hetzner-robot
    existingSecret: robot-main-credentials
    syncInterval: 30m
    hostLabels:
      env: prod
```

`ci/*-values.yaml` hold the value sets CI renders and validates.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| nameOverride | string | `""` | Override the chart's name (the label `app.kubernetes.io/name`). |
| fullnameOverride | string | `""` | Override the name of the objects. By default it is the release name, with `-meshi` appended unless the release name holds `meshi`. |
| commonLabels | object | `{}` | Labels added to every object the chart makes. |
| image.repository | string | `"ghcr.io/ofzhur/meshi"` | The image of meshi (multi-arch: linux/amd64, linux/arm64). |
| image.tag | string | `""` | The image tag; the chart's appVersion when empty. |
| image.digest | string | `""` | The image digest (`sha256:...`); when set it pins the image, the tag stays for the reader. |
| image.pullPolicy | string | `"IfNotPresent"` | The image pull policy. |
| imagePullSecrets | list | `[]` | Secrets to pull the image with (`[{name: regcred}]`). |
| replicaCount | int | `1` | Replicas of meshi. The API and the UI run in every replica; the sync worker and the host operations in the leader only. |
| leaderElection.enabled | bool | `true` | Leader election (`--leader-elect`), with the Lease in the release's namespace. Keep it on: two replicas without it would both sync accounts and run operations. |
| watchNamespaces | list | `[]` | Namespaces meshi watches for accounts and hosts (`--watch-namespaces`); empty: all of them. With namespaces here and `rbac.scope` `auto`, meshi's rights are granted with a Role in each of them instead of a ClusterRole. |
| defaultNamespace | string | `""` | The namespace of accounts added without one (`--default-namespace`), in the UI and the API, and of the `accounts` below that name none. Empty: the first of `watchNamespaces`, else `default`. |
| defaultSyncInterval | string | `"15m"` | The sync interval of an account that sets none (`--default-sync-interval`), a Go duration of at least 1m. |
| maxConcurrentOperations | int | `4` | How many host operations run at once (`--max-concurrent-operations`). |
| extraArgs | list | `[]` | Further arguments for meshi, such as `--zap-log-level=debug`. |
| extraEnv | list | `[]` | Further environment variables of meshi's container. |
| api.auth.mode | string | `"token"` | `token`: the API and the UI take bearer tokens of two roles, `admin` and `viewer` (`--auth-mode token`). `none`: no authentication, every request is admin's (`--auth-mode none`): only behind an authenticating proxy that nothing can go around (see `networkPolicy.apiFrom`). |
| api.auth.existingSecret | string | `""` | An existing Secret, in the release's namespace, holding the tokens under the keys `admin` and `viewer` (an empty or missing key turns that role off). Empty: the chart creates `<fullname>-api-tokens` with a random token per role and keeps them across upgrades. Set it when the chart is rendered without access to the cluster (`helm template`, Argo CD), where kept tokens cannot be looked up. |
| api.auth.allowUnrestrictedNone | bool | `false` | With `mode` `none`, render even without a NetworkPolicy that lets only your proxy reach meshi's API port (`networkPolicy.enabled` and `networkPolicy.apiFrom`); the chart refuses that otherwise. Without one, every pod in the cluster can call meshi as admin: set it only when something else limits who reaches meshi (a service mesh's policy). |
| service.type | string | `"ClusterIP"` | The type of the Service of the API and the UI. |
| service.port | int | `80` | The Service's port of the API and the UI (named `http`, to the container's 8080). |
| service.annotations | object | `{}` | Annotations of the Service. |
| metrics.enabled | bool | `true` | Serve Prometheus metrics on the container's port 8082 (`--metrics-bind-address=:8082`); false turns them off (`--metrics-bind-address=0`). |
| metrics.service.enabled | bool | `false` | Put the metrics port (8082, named `metrics`) on the Service too. The ServiceMonitor does so by itself. |
| metrics.serviceMonitor.enabled | bool | `false` | Make a ServiceMonitor (Prometheus Operator) for the metrics, when the cluster serves `monitoring.coreos.com/v1`. |
| metrics.serviceMonitor.force | bool | `false` | Make the ServiceMonitor even when the cluster does not serve `monitoring.coreos.com/v1` (as `helm template` does not know). |
| metrics.serviceMonitor.labels | object | `{}` | Labels of the ServiceMonitor, for the Prometheus' `serviceMonitorSelector`. |
| metrics.serviceMonitor.interval | string | `""` | Scrape interval; Prometheus' own when empty. |
| metrics.serviceMonitor.scrapeTimeout | string | `""` | Scrape timeout; Prometheus' own when empty. |
| metrics.serviceMonitor.relabelings | list | `[]` | Relabelings of the scrape's targets. |
| metrics.serviceMonitor.metricRelabelings | list | `[]` | Relabelings of the scraped samples. |
| ingress.enabled | bool | `false` | Make an Ingress for the API and the UI. Serve meshi at the root of a host name of its own, with TLS. |
| ingress.className | string | `""` | The IngressClass. |
| ingress.annotations | object | `{}` | Annotations of the Ingress. With ingress-nginx, keep the live event stream open: `nginx.ingress.kubernetes.io/proxy-buffering: "off"` and `nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"`. |
| ingress.hosts | list | `[{"host":"meshi.example.com","paths":[{"path":"/","pathType":"Prefix"}]}]` | Host names and their paths. |
| ingress.tls | list | `[]` | TLS of the Ingress (`[{secretName: meshi-tls, hosts: [meshi.example.com]}]`). |
| serviceAccount.create | bool | `true` | Make meshi's ServiceAccount. |
| serviceAccount.name | string | `""` | The ServiceAccount's name; the full name when empty. With `create` false, name the ServiceAccount meshi runs as (required with `rbac.create`: the chart does not grant meshi's rights to the namespace's `default` ServiceAccount). |
| serviceAccount.annotations | object | `{}` | Annotations of the ServiceAccount. |
| rbac.create | bool | `true` | Grant meshi's rights: its custom resources, Secrets and events where accounts are, Leases and events in the release's namespace. |
| rbac.scope | string | `"auto"` | `auto`: a Role in each of `watchNamespaces` when it has any, else a ClusterRole. `cluster`: a ClusterRole always. `namespaced`: a Role in each of `watchNamespaces` (which must then have some). |
| rbac.extraRules | list | `[]` | Further rules for meshi's (Cluster)Role. |
| crds.install | bool | `true` | Install and upgrade the CRDs `MeshiAccount` and `MeshiHost` with the release. They are templates, not in `crds/`, so `helm upgrade` updates them. |
| crds.keep | bool | `true` | Keep the CRDs when the release is uninstalled (`helm.sh/resource-policy: keep`); deleting a CRD deletes every account and host. |
| accounts | list | `[]` | Accounts to create with the release, for GitOps. Each names a Secret that exists in its namespace: `{name, namespace, type, existingSecret, description, syncInterval, paused, hostLabels, inspection: {existingSecret, user, port, auto}, keep}`. `type` is `hetzner-robot` or `hetzner-cloud`; `namespace` defaults to the default namespace; `keep: true` leaves the account (and its hosts) in place when it is removed from this list or the release is uninstalled. Accounts are rendered once the cluster serves the CRDs: on a first install that also installs them, run `helm upgrade` once more (NOTES says so). |
| createNamespace | bool | `false` | Make the release's namespace as an object of the chart. Off for `helm install --create-namespace`; on for static manifests (hack/release-manifests.sh). |
| resources | object | `{"limits":{"memory":"384Mi"},"requests":{"cpu":"50m","memory":"96Mi"}}` | Resources of meshi's container. |
| podSecurityContext | object | `{"fsGroup":65532,"runAsGroup":65532,"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}` | The pod's security context. |
| securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true,"runAsNonRoot":true,"seccompProfile":{"type":"RuntimeDefault"}}` | The container's security context. |
| livenessProbe | object | `{"failureThreshold":3,"httpGet":{"path":"/healthz","port":"health"},"initialDelaySeconds":15,"periodSeconds":20,"timeoutSeconds":5}` | The liveness probe (on the health port, 8081). |
| readinessProbe | object | `{"failureThreshold":3,"httpGet":{"path":"/readyz","port":"health"},"initialDelaySeconds":5,"periodSeconds":10,"timeoutSeconds":5}` | The readiness probe (on the health port, 8081). |
| terminationGracePeriodSeconds | int | `30` | Seconds the pod has to stop (meshi finishes its HTTP requests and hands over the lease). |
| podAnnotations | object | `{}` | Annotations of the pod. |
| podLabels | object | `{}` | Labels of the pod. |
| priorityClassName | string | `""` | The pod's PriorityClass. |
| nodeSelector | object | `{}` | Node selector of the pod. |
| tolerations | list | `[]` | Tolerations of the pod. |
| affinity | object | `{}` | Affinity of the pod. |
| topologySpreadConstraints | list | `[]` | Topology spread constraints of the pod; the selector defaults to the pod's labels when a constraint has none. |
| extraVolumes | list | `[]` | Further volumes of the pod. |
| extraVolumeMounts | list | `[]` | Further volume mounts of meshi's container. |
| podDisruptionBudget.enabled | bool | `false` | Make a PodDisruptionBudget (useful with more than one replica). |
| podDisruptionBudget.minAvailable | string | `""` | Pods that must stay up; takes precedence over `maxUnavailable` when set. |
| podDisruptionBudget.maxUnavailable | int | `1` | Pods that may be down at once. |
| networkPolicy.enabled | bool | `false` | Make a NetworkPolicy for meshi's pods. |
| networkPolicy.apiFrom | list | `[]` | Who may reach the API and the UI (port 8080): NetworkPolicy peers (`podSelector`, `namespaceSelector`, `ipBlock`). Empty: everyone. With `api.auth.mode` `none`, allow the authenticating proxy only. |
| networkPolicy.metricsFrom | list | `[]` | Who may scrape the metrics (port 8082). Empty: everyone. |
| networkPolicy.egress.enabled | bool | `false` | Restrict meshi's outbound traffic too: DNS, the Kubernetes API, HTTPS (the ISP APIs) and SSH (inspection) to `to`, plus `extraRules`. |
| networkPolicy.egress.to | list | `[{"ipBlock":{"cidr":"0.0.0.0/0","except":["169.254.0.0/16"]}},{"ipBlock":{"cidr":"::/0","except":["fe80::/10"]}}]` | Where HTTPS and SSH may go. Everywhere but the link-local range by default; narrow it to your servers' and the APIs' ranges. |
| networkPolicy.egress.apiServerTo | list | `[]` | Where the Kubernetes API server is (peers). Empty: anywhere on `apiServerPorts`, which lets HTTPS go anywhere too; set it to the API server's addresses (`kubectl get endpointslices -l kubernetes.io/service-name=kubernetes`) to make `to` count. |
| networkPolicy.egress.apiServerPorts | list | `[443,6443]` | Ports of the Kubernetes API server: the Service's 443 and the API server's own (6443 mostly), which NetworkPolicies see after the Service's translation. |
| networkPolicy.egress.sshPorts | list | `[22]` | SSH ports of the servers meshi inspects. |
| networkPolicy.egress.extraRules | list | `[]` | Further egress rules. |
| tests.image.repository | string | `"docker.io/curlimages/curl"` | Image of the `helm test` pod (curl). |
| tests.image.tag | string | `"8.17.0"` | Tag of the `helm test` image. |
| tests.image.pullPolicy | string | `"IfNotPresent"` | Pull policy of the `helm test` image. |
