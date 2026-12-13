<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Cluster API

meshi is a [Cluster API](https://cluster-api.sigs.k8s.io/)
infrastructure provider. This page sets up a Cluster API management
cluster with meshi in it, says what that management cluster can do with
meshi today, and shows how clusters will be made from the inventory
once step 2 is done.

> **What works today.** meshi v0.1 is step 1, the inventory. clusterctl
> installs, upgrades and deletes meshi like any other provider, and
> meshi keeps the inventory of your ISP accounts' servers and operates
> them. You cannot create a workload cluster on meshi's hosts yet:
> the kinds Cluster API needs for that (`MeshiCluster`,
> `MeshiMachine`, `MeshiMachineTemplate`) and a cluster template come
> in step 2 ([roadmap](roadmap.md#step-2-provisioning)). Until then,
> `clusterctl generate cluster --infrastructure meshi` has no template
> to render.

| | v0.1 (step 1) | Step 2 |
|---|---|---|
| `clusterctl init --infrastructure meshi`, `upgrade`, `delete` | yes | yes |
| Accounts, hosts, the UI, the API, operations | yes | yes |
| Labels and maintenance to prepare hosts for clusters | yes | used by host selectors |
| `clusterctl generate cluster --infrastructure meshi` | no | yes |
| A `Cluster` whose machines are inventory hosts | no | yes |

## What you need

- **A management cluster**: a Kubernetes cluster for Cluster API's
  controllers and meshi, with `kubectl` configured for it and
  cluster-admin rights. To try meshi, a local
  [kind](https://kind.sigs.k8s.io/) cluster is enough:

  ```console
  $ kind create cluster --name mgmt
  ```

  The clusters you make in step 2 are managed from here for their whole
  life, so for real clusters keep the management cluster somewhere
  that lasts. Cluster API's `clusterctl move` can move it later.
- **clusterctl 1.11 or later.** meshi's release series v0.1 implements
  the Cluster API contract `v1beta2`, which Cluster API implements from
  v1.11 on. [Install clusterctl](https://cluster-api.sigs.k8s.io/user/quick-start#install-clusterctl)
  in the version of the Cluster API you want.
- **Outbound HTTPS** from your machine to github.com (clusterctl
  downloads the providers' components), and from the management
  cluster to the ISP APIs (`robot-ws.your-server.de`,
  `api.hetzner.cloud`) and the image registry (`ghcr.io`).
- **A Hetzner account with servers**: a Hetzner Cloud project, a
  Hetzner Robot account, or both.

## 1. Tell clusterctl where meshi is

meshi is not in clusterctl's built-in list of providers. Add it to
clusterctl's configuration, `~/.cluster-api/clusterctl.yaml` (or any
file you pass with `--config`):

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: https://github.com/ofzhur/meshi/releases/latest/infrastructure-components.yaml
```

Check that clusterctl sees it:

```console
$ clusterctl config repositories | grep meshi
meshi            InfrastructureProvider   https://github.com/ofzhur/meshi/releases/latest/   infrastructure-components.yaml
```

clusterctl reads releases through GitHub's API, which limits
unauthenticated requests to 60 an hour. If you run clusterctl often,
or the repository is private to you, export a token that can read it:
`export GITHUB_TOKEN=<token>`.

## 2. Initialise the management cluster

```console
$ clusterctl init --infrastructure meshi
```

On a cluster without Cluster API this installs:

| Namespace | What |
|---|---|
| `cert-manager` | cert-manager, which Cluster API's webhooks need |
| `capi-system` | Cluster API's core controllers |
| `capi-kubeadm-bootstrap-system` | the kubeadm bootstrap provider |
| `capi-kubeadm-control-plane-system` | the kubeadm control plane provider |
| `meshi-system` | meshi: its CRDs, RBAC, the Service `meshi` and the Deployment `meshi` |

On a management cluster that already runs Cluster API, the same command
adds meshi and leaves the rest alone. Pick a version with
`--infrastructure meshi:v0.1.0`; install meshi next to other
infrastructure providers with a list, `--infrastructure meshi,<other>`;
put it into another namespace with `--target-namespace`.

Check what is installed:

```console
$ kubectl get providers -A
NAMESPACE                           NAME                    AGE   TYPE                     PROVIDER      VERSION
capi-kubeadm-bootstrap-system       bootstrap-kubeadm       2m    BootstrapProvider        kubeadm       v1.15.0
capi-kubeadm-control-plane-system   control-plane-kubeadm   2m    ControlPlaneProvider     kubeadm       v1.15.0
capi-system                         cluster-api             2m    CoreProvider             cluster-api   v1.15.0
meshi-system                        infrastructure-meshi    2m    InfrastructureProvider   meshi         v0.1.0
$ kubectl -n meshi-system rollout status deploy/meshi
deployment "meshi" successfully rolled out
```

## 3. Create meshi's API tokens

The components clusterctl applies carry no tokens: a file everyone can
download must not hold the tokens of your installation. meshi refuses
every API request, and the UI cannot sign in, until the Secret
`meshi-api-tokens` exists. Create it once:

```console
$ kubectl -n meshi-system create secret generic meshi-api-tokens \
    --from-literal=admin="$(openssl rand -hex 32)" \
    --from-literal=viewer="$(openssl rand -hex 32)"
```

meshi picks the tokens up within a minute or two, without a restart.
`admin` may change things, `viewer` only reads ([security](security.md)).

## 4. Open the UI

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080> and paste the admin token.
[Installation](install.md#exposing-the-ui) has an Ingress and an
authenticating proxy for more than a port-forward.

## 5. Add your ISP accounts

Add an account in the UI under **Accounts → Add account**, or declare
it: a Secret with the credentials and a `MeshiAccount` that names it.
A Hetzner Cloud project, with an API token made in the project's
**Security → API tokens**:

```console
$ kubectl create secret generic cloud-main-credentials --from-literal=token='<Hetzner Cloud API token>'
$ kubectl apply -f - <<'EOF'
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiAccount
metadata:
  name: cloud-main
spec:
  type: hetzner-cloud
  credentialsRef:
    name: cloud-main-credentials
EOF
```

A Hetzner Robot account works the same way with a web service user's
`login` and `password`; [ISP accounts](accounts.md) has both, and SSH
inspection for exact hardware facts. A minute later the servers are in
the inventory:

```console
$ kubectl get macct,mhost
```

## 6. Get hosts ready for clusters

In step 2, machines pick their hosts with label selectors, and never
take a host in maintenance. What you do now carries over:

- **Label hosts** the way you will select them. Every host already has
  meshi's labels (`meshi.zhurko.de/location`, `/product`, `/arch`,
  `/provider`, ...); add your own, and give an account's hosts common
  labels with the account's `hostLabels`:

  ```console
  $ kubectl label mhost robot-main-2345678 role=control-plane
  $ kubectl label mhost -l meshi.zhurko.de/product=AX41-NVMe role=worker
  $ kubectl get mhost -l role=worker
  ```

- **Put servers that must never become machines in maintenance**: the
  database server, anything you run by hand. In the UI, or:

  ```console
  $ kubectl patch mhost robot-main-2345678 --type merge -p '{"spec":{"maintenance":true}}'
  ```

[Hosts](hosts.md) has selectors, maintenance and operations in depth.

## Sign-in with clusterctl

The shared tokens are enough to try meshi. For people to sign in with
their own accounts, through an identity provider or as local users,
meshi reads `auth.yaml` from the ConfigMap `meshi-auth` in
`meshi-system`. The components mount it as optional, and carry the Role
`meshi-auth`, which gives meshi its rights there for users, role
bindings, sessions and sign-in Secrets. clusterctl takes no variables
for it: create the ConfigMap after `clusterctl init`. For a try with a
local user and a port-forward:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: meshi-auth
  namespace: meshi-system
data:
  auth.yaml: |
    apiVersion: auth.meshi.zhurko.de/v1alpha1
    kind: AuthConfig
    publicURL: http://localhost:8080
    local:
      enabled: true
      bootstrap:
        username: alice
```

```console
$ kubectl apply -f meshi-auth.yaml
```

The kubelet fills the mounted file within a minute or two, without a
restart, and meshi reads it within 10 seconds of that. Then read the
bootstrap user's one-time password and sign in at
<http://localhost:8080> as `alice`, through the port-forward of step 4:

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
```

meshi asks `alice` to set up TOTP and to choose a new password.

- Behind an Ingress, `publicURL` is its `https://` address, and the
  file also holds what the chart would pass as flags: `allowedHosts`
  (further host names meshi answers; the Service's names, the loopback
  names and publicURL's host it answers anyway) and `trustedProxies`
  (the Ingress controller's pod range).
- An identity provider's client secret goes into a Secret in
  `meshi-system`, as with the chart.
- [auth.yaml without the chart's
  values](authentication.md#authyaml-without-the-charts-values) has
  the whole file, [Authentication](authentication.md) the providers
  and the roles.
- Auth mode `none`, `--proxy-user-header` and the CA bundle of a
  provider with a private CA need flags or volumes the components do
  not set: install with Helm for those.

## Upgrading and removing meshi

clusterctl manages meshi like its other providers:

```console
$ clusterctl upgrade plan
$ clusterctl upgrade apply --infrastructure meshi-system/meshi:v0.2.0
```

`clusterctl delete --infrastructure meshi` removes meshi's controllers
and RBAC, and keeps its namespace and CRDs, so your accounts and hosts
stay and come back with the next `clusterctl init --infrastructure
meshi`. `--include-crd` deletes the CRDs and with them every account
and host, and the sign-in CRDs with every user, role binding and
session; `--include-namespace` deletes `meshi-system` and with it the
tokens, the ConfigMap `meshi-auth` and the sign-in Secrets. Your servers are not touched either way: meshi never deletes or
powers off a server because its object is gone.

## Helm instead of clusterctl

A provider is installed one way, not both. If you want the chart's
options (an Ingress, namespaces, resources, accounts from values),
install Cluster API without meshi and meshi with Helm:

```console
$ clusterctl init
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

clusterctl then does not know meshi: `clusterctl upgrade` and
`clusterctl delete` leave it alone, and you upgrade it with Helm. The
chart creates the API tokens itself. [Installation](install.md) has the
rest.

## A build that is not released

To try a build of your own with clusterctl, put its components into a
local repository, a directory laid out the way clusterctl expects
(`<provider>/<version>/`). From a checkout, with the image pushed to
your registry:

```console
$ make release-manifests VERSION=v0.1.99 IMAGE_REPOSITORY=registry.example.com/meshi
$ mkdir -p ~/meshi-repo/infrastructure-meshi/v0.1.99
$ cp out/infrastructure-components.yaml out/metadata.yaml ~/meshi-repo/infrastructure-meshi/v0.1.99/
```

and point the provider's `url` at it:

```yaml
providers:
  - name: meshi
    type: InfrastructureProvider
    url: /home/you/meshi-repo/infrastructure-meshi/v0.1.99/infrastructure-components.yaml
```

`VERSION` becomes the components' version and the image tag.
`IMAGE_TAG` sets another tag, such as a commit's, while the version
stays a release series' (`IMAGE_TAG=dev-1a2b3c4`).
`clusterctl generate provider --infrastructure meshi:v0.1.99` prints
what `clusterctl init` would apply. The version must belong to a
release series in `metadata.yaml`. [Development](development.md) has
the image and the release steps.

## Step 2: a cluster from the inventory (planned)

> **Not in v0.1.** This is how clusters on meshi's hosts are meant to
> work once step 2 is done. The names and fields below are a draft and
> will change; none of it can be applied today.

The flow is Cluster API's usual one; what is meshi's is where the
machines come from:

1. Label the hosts and choose the **control plane endpoint**, the
   address at which the cluster's API server is reached: a DNS name or
   an address in front of the control plane hosts. Rented servers have
   no cloud load balancer to make one from.
2. Render a cluster from meshi's template and apply it:

   ```console
   $ clusterctl generate cluster prod --infrastructure meshi \
       --kubernetes-version v1.34.1 \
       --control-plane-machine-count 3 --worker-machine-count 2 > prod.yaml
   $ kubectl apply -f prod.yaml
   ```

3. Each `MeshiMachine` claims an `Available` host that matches its
   template's host selector (the host becomes `Claimed`); ump installs
   the operating system of the template's OS profile on the server;
   the first boot runs the bootstrap data of Cluster API's kubeadm
   bootstrap provider and joins the server to the cluster.
4. Follow it and fetch the kubeconfig:

   ```console
   $ clusterctl describe cluster prod
   $ clusterctl get kubeconfig prod > prod.kubeconfig
   ```

   Then install a CNI into the new cluster, as with every Cluster API
   provider.

Deleting a machine, or scaling down, gives its host back to the
inventory.

The objects meshi adds, next to Cluster API's own `Cluster`,
`KubeadmControlPlane` and `MachineDeployment` (a sketch):

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: prod
spec:
  infrastructureRef:
    apiGroup: infrastructure.cluster.x-k8s.io
    kind: MeshiCluster
    name: prod
  controlPlaneRef:
    apiGroup: controlplane.cluster.x-k8s.io
    kind: KubeadmControlPlane
    name: prod-control-plane
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiCluster
metadata:
  name: prod
spec:
  controlPlaneEndpoint:
    host: k8s.example.com
    port: 6443
---
# Referenced by the KubeadmControlPlane's
# spec.machineTemplate.spec.infrastructureRef; the workers' template
# is referenced by the MachineDeployment the same way.
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiMachineTemplate
metadata:
  name: prod-control-plane
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: control-plane
          meshi.zhurko.de/location: fsn1-dc14
      osProfile: ubuntu-24.04
```

The [roadmap](roadmap.md#step-2-provisioning) has the design: claims,
installation by ump, bootstrap data, provider IDs and releasing hosts.

## See also

- [Getting started](getting-started.md): the inventory step by step,
  installed with Helm.
- [Installation](install.md): Helm, clusterctl, exposing the UI,
  upgrades.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for hosts today.
- The [Cluster API book](https://cluster-api.sigs.k8s.io/): clusterctl,
  management clusters, providers.
