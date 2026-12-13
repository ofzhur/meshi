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
> `MeshiMachine`, `MeshiMachineTemplate`) and cluster templates come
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

The kubeadm providers come because the first `clusterctl init` on a
cluster adds kubeadm's bootstrap provider when you name no bootstrap
provider, and kubeadm's control plane provider when you name no
control plane provider ([clusterctl
init](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/reference/clusterctl/commands/init.md),
[code](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/init.go#L275-L297)).
Step 2 is meant to work with others too, chosen with `--bootstrap` and
`--control-plane`, such as Talos or Kamaji
([step 2](#step-2-a-cluster-from-the-inventory-planned)). For the
inventory alone they do not matter.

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

  A cluster whose control plane runs elsewhere, such as Kamaji's in the
  management cluster, has no control plane hosts: all its hosts are
  workers.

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
> work once step 2 is done. meshi's kinds and fields below, and the
> flavor names, are a draft and will change; none of it can be applied
> today.

meshi gives a cluster its machines. Cluster API's control plane and
bootstrap providers decide how the control plane runs and how a server
becomes a node, so step 2 is meant to work with several of them
([support matrix](roadmap.md#support-matrix)). The first combinations,
each with a cluster template of its own:

| Flavor | Control plane | Workers |
|---|---|---|
| `kamaji-talos` | Kamaji: pods in the management cluster, no control plane hosts | Talos |
| `talos` | Talos on meshi hosts | Talos |
| the default | kubeadm on meshi hosts | kubeadm on Ubuntu or Debian with cloud-init |
| `kamaji` | Kamaji | kubeadm on Ubuntu or Debian with cloud-init |

The flow is Cluster API's usual one; what is meshi's is where the
machines come from:

1. Install the providers of the combination next to meshi. A bare
   `clusterctl init` brings kubeadm's; for others, name them:

   ```console
   $ clusterctl init --infrastructure meshi --control-plane talos --bootstrap talos
   ```

   Without a version, clusterctl takes a provider's latest final
   release over newer pre-releases
   ([clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/repository/repository_versions.go#L86-L127)).
   For Talos's providers that is the series for the older contract
   `v1beta1`; the series for `v1beta2` is only a release candidate so
   far
   ([metadata](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/config/metadata/metadata.yaml#L16-L21)),
   so until it is released, name its version, `talos:<version>`.
   Kamaji's provider needs Kamaji itself in the management cluster,
   and more: see [below](#kamaji-control-plane-and-talos-workers).
2. Label the hosts, and choose the **control plane endpoint**, the
   address at which the cluster's API server is reached. Where the
   control plane runs on meshi hosts you give it: a DNS name or an
   address in front of the control plane hosts, or a virtual IP that
   kube-vip or Talos moves between them. meshi does not create a load
   balancer for it, as CAPH does with a Hetzner Cloud load balancer in
   front of the control plane servers
   ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/05-baremetal/05-load-balancer-targets.md));
   whether it will is open. With Kamaji you give none: Kamaji writes
   the address of its Service into the `MeshiCluster`, once its
   provider is set up for it as [below](#kamaji-control-plane-and-talos-workers).
3. Render a cluster from meshi's template for the combination and
   apply it:

   ```console
   $ clusterctl generate cluster example-cluster --infrastructure meshi \
       --flavor talos --kubernetes-version v1.34.1 \
       --control-plane-machine-count 3 --worker-machine-count 2 > example-cluster.yaml
   $ kubectl apply -f example-cluster.yaml
   ```

   `--control-plane-machine-count` takes hosts only where the control
   plane runs on them; Kamaji's replicas are pods.
4. Each `MeshiMachine` waits until its bootstrap provider has written
   the machine's bootstrap data, then claims an `Available` host that
   matches its template's host selector (the host becomes `Claimed`).
   ump installs the operating system of the template's OS profile on
   the server and puts the bootstrap data next to it, whichever
   provider wrote them: cloud-config for kubeadm, a machine
   configuration for Talos. The first boot reads them and joins the
   server to the cluster.
5. Follow it and fetch the kubeconfig:

   ```console
   $ clusterctl describe cluster example-cluster
   $ clusterctl get kubeconfig example-cluster > example-cluster.kubeconfig
   ```

   Then install a CNI into the new cluster, as with every Cluster API
   provider. Kamaji's add-ons are CoreDNS, kube-proxy and
   konnectivity, no CNI
   ([addons](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/api/v1alpha1/tenantcontrolplane_types.go#L506-L516)).

Deleting a machine, or scaling down, gives its host back to the
inventory.

### kubeadm on meshi hosts

The objects meshi adds, next to Cluster API's own `Cluster`,
`KubeadmControlPlane` and `MachineDeployment` (a sketch):

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: example-cluster
spec:
  infrastructureRef:
    apiGroup: infrastructure.cluster.x-k8s.io
    kind: MeshiCluster
    name: example-cluster
  controlPlaneRef:
    apiGroup: controlplane.cluster.x-k8s.io
    kind: KubeadmControlPlane
    name: example-cluster-control-plane
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiCluster
metadata:
  name: example-cluster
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
  name: example-cluster-control-plane
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: control-plane
          meshi.zhurko.de/location: fsn1-dc14
      osProfile: ubuntu-24.04-cloud-init   # planned: ump has no cloud-init profile yet
```

### Kamaji control plane and Talos workers

Planned as the first combination. The cluster has no control plane
hosts: Kamaji runs the control plane as pods in the management cluster,
and every meshi host in the cluster is a Talos worker. The kinds of
Cluster API (v1.11 or later), Kamaji's provider (v1alpha2, as in its
release v0.22.0) and Talos's bootstrap provider (v1beta1, served by its
release candidate 0.7.0-rc.0, the version for Cluster API's contract
`v1beta2`) below use fields those providers have today
([Cluster](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/cluster_types.go),
[MachineDeployment](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/machinedeployment_types.go),
[KamajiControlPlane](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/api/v1alpha2/kamajicontrolplane_types.go#L107-L246),
[TalosConfigTemplate](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/api/v1beta1/talosconfig_types.go#L17-L40)).
meshi's kinds, `MeshiCluster` and `MeshiMachineTemplate`, are planned
and their fields a draft.

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: example-cluster
spec:
  clusterNetwork:
    pods:
      cidrBlocks: ["10.244.0.0/16"]
    services:
      cidrBlocks: ["10.96.0.0/12"]
  controlPlaneRef:
    apiGroup: controlplane.cluster.x-k8s.io
    kind: KamajiControlPlane
    name: example-cluster
  infrastructureRef:
    apiGroup: infrastructure.cluster.x-k8s.io
    kind: MeshiCluster
    name: example-cluster
---
apiVersion: controlplane.cluster.x-k8s.io/v1alpha2
kind: KamajiControlPlane
metadata:
  name: example-cluster
spec:
  version: v1.34.1
  replicas: 2
  dataStoreName: default
  addons:
    coreDNS: {}
    kubeProxy: {}
    konnectivity: {}
  network:
    serviceType: LoadBalancer
    additionalServicePorts:         # Talos workers reach the signer here
      - name: talos-csr-signer
        port: 50001
        targetPort: 50001
  deployment:
    extraContainers:                # in place of Talos's trustd
      - name: talos-csr-signer
        image: <talos-csr-signer image>
        ports:
          - containerPort: 50001
        env:
          - name: TALOS_TOKEN
            valueFrom:
              secretKeyRef:
                name: example-cluster-talos-ca
                key: token
        volumeMounts:
          - name: talos-ca
            mountPath: /etc/talos-ca
            readOnly: true
          - name: tls-cert
            mountPath: /etc/talos-server-crt
            readOnly: true
    extraVolumes:
      - name: talos-ca
        secret:
          secretName: example-cluster-talos-ca
      - name: tls-cert
        secret:
          secretName: example-cluster-talos-tls-cert
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1   # planned meshi kind
kind: MeshiCluster
metadata:
  name: example-cluster
spec: {}                            # no endpoint: Kamaji's provider writes it
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: MachineDeployment
metadata:
  name: example-cluster-workers
spec:
  clusterName: example-cluster
  replicas: 2
  selector:
    matchLabels:
  template:
    spec:
      clusterName: example-cluster
      version: v1.34.1
      bootstrap:
        configRef:
          apiGroup: bootstrap.cluster.x-k8s.io
          kind: TalosConfigTemplate
          name: example-cluster-workers
      infrastructureRef:
        apiGroup: infrastructure.cluster.x-k8s.io
        kind: MeshiMachineTemplate
        name: example-cluster-workers
---
apiVersion: bootstrap.cluster.x-k8s.io/v1beta1
kind: TalosConfigTemplate
metadata:
  name: example-cluster-workers
spec:
  template:
    spec:
      generateType: none
      talosVersion: v1.14
      # A whole Talos worker configuration, built from Kamaji's cluster
      # CA and a bootstrap token made in the tenant cluster.
      data: "<Talos worker configuration>"
---
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1   # planned meshi kind
kind: MeshiMachineTemplate
metadata:
  name: example-cluster-workers
spec:
  template:
    spec:
      hostSelector:
        matchLabels:
          role: worker
      osProfile: talos-1.14         # planned ump profile: Talos's disk image
      bootstrapFormat: talos        # Talos's provider writes no format key
```

What the YAML does not show, and the template and its docs will carry:

- **Kamaji in the management cluster.** Kamaji is installed with its
  Helm chart, which needs cert-manager (`clusterctl init` installs it
  when it is missing:
  [clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/reference/clusterctl/commands/init.md#cert-manager))
  and a StorageClass for the tenants' datastores. Its authors publish
  no version-pinned releases of Kamaji itself, only the latest edge
  release; pinned stable releases come with a CLASTIX subscription
  ([install](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/getting-started/kamaji-generic.md#install-kamaji-controller)).
  The tenant control planes' Services of type LoadBalancer need an
  address the hosts reach.
- **Kamaji's provider must know `MeshiCluster`.** It writes the
  endpoint into kinds it does not name in its code only behind an
  alpha feature gate. Set before `clusterctl init`:

  ```console
  $ export CACPPK_DYNAMIC_INFRASTRUCTURE_CLUSTER_PATCH=true
  $ export CACPPK_INFRASTRUCTURE_CLUSTERS=MeshiCluster
  $ clusterctl init --infrastructure meshi --control-plane kamaji --bootstrap talos:<version>
  ```

  ([the
  flags](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/manager/manager.yaml#L73-L74);
  `talos:<version>` names a release of Talos's bootstrap provider for
  contract `v1beta2`, see step 1 above). clusterctl skips a provider
  that is already installed in the same version
  ([code](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/client/init.go#L329-L337)),
  so set the variables before Kamaji's provider is first installed.
  Its ClusterRole names its own infrastructure kinds one by one and
  does not cover kinds added this way
  ([RBAC](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/blob/f39811e34541f0badceb7946c25eb089230fa814/config/rbac/role.yaml#L52-L89)):
  meshi is to ship a ClusterRole that lets Kamaji's provider get, list,
  watch and patch `meshiclusters`, to bind to its ServiceAccount.
- **The Talos worker configuration.** Talos's bootstrap provider would
  generate a cluster CA of its own
  ([source](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/controllers/secrets.go#L44-L108));
  under Kamaji the workers must trust Kamaji's. So `generateType: none`
  takes a whole configuration, built from Talos's own secrets, Kamaji's
  cluster CA and a bootstrap token registered in the tenant cluster, as
  [Cozystack](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes-nodes/templates/_talosconfigtemplate.tpl)
  does. It turns KubePrism off, and the tenant cluster gets RBAC that
  lets nodes read EndpointSlices, which a Talos control plane would
  grant itself
  ([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/internal/app/machined/pkg/controllers/k8s/internal/k8stemplates/talos.go),
  [Cozystack](https://github.com/cozystack/cozystack/blob/55bb123cd7bebb97149fef49aba2f693421a8705/packages/apps/kubernetes/templates/talos/bootstrap-token-tenant-job.yaml)).
- **The certificate signer.** A Talos worker's API service asks trustd
  on the Talos control plane nodes for its certificate
  ([Talos](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/internal/app/machined/pkg/controllers/secrets/api.go#L355-L420)),
  and Kamaji runs none. Without it the worker joins the cluster, but
  its boot sequence does not complete and it reboots after Talos's
  70-minute boot timeout, again and again
  ([timeout](https://github.com/siderolabs/talos/blob/322dbaec6899773660400d44b533c0038314f0f7/pkg/machinery/constants/constants.go#L1045-L1046),
  [boot](https://github.com/siderolabs/talos/blob/v1.14.8/internal/app/machined/pkg/runtime/v1alpha1/v1alpha1_sequencer_tasks.go#L337-L418),
  [Kamaji guide](https://github.com/clastix/kamaji/blob/71434957f64606832018f7d0d90265c702913a0c/docs/content/guides/talos-workers.md)).
  The experimental
  [talos-csr-signer](https://github.com/clastix/talos-csr-signer/blob/3b434408954012ee5cc7fe3736166f9b02b58871/docs/sidecar-deployment.md)
  runs as the sidecar above. Its Secrets hold the Talos CA, the token,
  and the signer's certificate, made with cert-manager from the Talos
  CA; whoever can read them can mint certificates for the workers'
  Talos API. Kamaji's own guide for Talos workers, still an open [pull
  request](https://github.com/clastix/kamaji/pull/1444), uses another
  implementation of trustd's call, kamaji-trustd, in the same place.

The [roadmap](roadmap.md#step-2-provisioning) has the design: claims,
installation by ump, bootstrap data, provider IDs, networking and
releasing hosts.

## See also

- [Getting started](getting-started.md): the inventory step by step,
  installed with Helm.
- [Installation](install.md): Helm, clusterctl, exposing the UI,
  upgrades.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for hosts today.
- The [Cluster API book](https://cluster-api.sigs.k8s.io/): clusterctl,
  management clusters, providers.
