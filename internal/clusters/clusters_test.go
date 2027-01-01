// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// cluster makes a Cluster and its MeshiCluster, linked as Cluster API links them.
func (r *running) cluster(t *testing.T, name string, change func(*v1alpha1.MeshiCluster)) (*clusterv1.Cluster, *v1alpha1.MeshiCluster) {
	t.Helper()
	c := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: r.listed, Name: name}}
	c.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{APIGroup: v1alpha1.GroupVersion.Group, Kind: "MeshiCluster", Name: name}
	must(t, r.admin.Create(t.Context(), c))
	mc := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: r.listed, Name: name, Labels: map[string]string{clusterv1.ClusterNameLabel: name},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: name, UID: c.UID}}}}
	if change != nil {
		change(mc)
	}
	must(t, r.admin.Create(t.Context(), mc))
	return c, mc
}

// change changes an object as it is now, as often as somebody else is faster.
func change[T client.Object](t *testing.T, r *apiServer, o T, change func(T)) {
	t.Helper()
	write(t, r, o, change, func() error { return r.admin.Update(t.Context(), o) })
}

// changeStatus is change for its status.
func changeStatus[T client.Object](t *testing.T, r *apiServer, o T, change func(T)) {
	t.Helper()
	write(t, r, o, change, func() error { return r.admin.Status().Update(t.Context(), o) })
}

func write[T client.Object](t *testing.T, r *apiServer, o T, change func(T), update func() error) {
	t.Helper()
	eventually(t, func() string {
		must(t, r.admin.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		change(o)
		if err := update(); apierrors.IsConflict(err) {
			return err.Error()
		} else if err != nil {
			t.Fatal(err)
		}
		return ""
	})
}

// says waits until an object's condition has a status and a reason, and returns its message.
func (r *running) says(t *testing.T, o client.Object, kind string, status metav1.ConditionStatus, reason string) string {
	t.Helper()
	var message string
	eventually(t, func() string {
		must(t, r.admin.Get(t.Context(), client.ObjectKeyFromObject(o), o))
		c := meta.FindStatusCondition(conditionsOf(o), kind)
		if c == nil || c.Status != status || c.Reason != reason || c.ObservedGeneration != o.GetGeneration() {
			return fmt.Sprintf("%s: %s is %+v, want %s, %s", o.GetName(), kind, c, status, reason)
		}
		message = c.Message
		return ""
	})
	return message
}

func conditionsOf(o client.Object) []metav1.Condition {
	switch o := o.(type) {
	case *v1alpha1.MeshiCluster:
		return o.Status.Conditions
	case *v1alpha1.MeshiMachine:
		return o.Status.Conditions
	}
	return nil
}

// TestMeshiCluster: what Cluster API reads of a MeshiCluster, and when.
func TestMeshiCluster(t *testing.T) {
	_, profiles := storage(t)
	r := needAPIServer(t).run(t, false, profiles)

	_, others := r.cluster(t, "others", func(mc *v1alpha1.MeshiCluster) {
		mc.Annotations = map[string]string{clusterv1.ManagedByAnnotation: "another-program"}
		mc.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "others.example.com", Port: 6443}
	})
	alone := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: r.listed, Name: "alone"}}
	alone.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "alone.example.com", Port: 6443}
	must(t, r.admin.Create(t.Context(), alone))
	r.says(t, alone, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonWaitingForCluster)
	if alone.Status.Initialization != nil {
		t.Errorf("a MeshiCluster that no Cluster owns is provisioned: %+v", alone.Status)
	}

	_, mc := r.cluster(t, "first", func(mc *v1alpha1.MeshiCluster) { mc.Spec.FailureDomains = []string{"fsn1-dc14", "hel1-dc2"} })
	if m := r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoEndpoint); !strings.Contains(m, "spec.controlPlaneEndpoint") {
		t.Errorf("without an endpoint: %q", m)
	}
	if mc.Status.Initialization != nil {
		t.Errorf("provisioned without an endpoint: %+v", mc.Status)
	}
	change(t, r.apiServer, mc, func(mc *v1alpha1.MeshiCluster) {
		mc.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "first.example.com", Port: 6443}
	})
	r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonEndpointKnown)
	want := []v1alpha1.ClusterFailureDomain{{Name: "fsn1-dc14", ControlPlane: true}, {Name: "hel1-dc2", ControlPlane: true}}
	if mc.Status.Initialization == nil || !mc.Status.Initialization.Provisioned || !slices.Equal(mc.Status.FailureDomains, want) {
		t.Errorf("with an endpoint: %+v", mc.Status)
	}
	r.says(t, mc, v1alpha1.ConditionPaused, metav1.ConditionFalse, clusterv1.NotPausedReason)
	change(t, r.apiServer, mc, func(mc *v1alpha1.MeshiCluster) { mc.Spec.ControlPlaneEndpoint, mc.Spec.FailureDomains = nil, nil })
	r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoEndpoint)
	if !mc.Status.Initialization.Provisioned || mc.Status.FailureDomains != nil {
		t.Errorf("a cluster that lost its endpoint: %+v", mc.Status)
	}

	// the endpoint may be on the Cluster
	c, mc := r.cluster(t, "second", nil)
	r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoEndpoint)
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) {
		c.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: "203.0.113.10", Port: 6443}
	})
	r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonEndpointKnown)

	// paused: nothing but that is written, by the Cluster's word and by the object's
	yes := true
	c, mc = r.cluster(t, "third", func(mc *v1alpha1.MeshiCluster) { mc.Annotations = map[string]string{clusterv1.PausedAnnotation: ""} })
	r.says(t, mc, v1alpha1.ConditionPaused, metav1.ConditionTrue, clusterv1.PausedReason)
	if len(mc.Status.Conditions) != 1 || mc.Status.Initialization != nil {
		t.Errorf("a paused cluster: %+v", mc.Status)
	}
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
	change(t, r.apiServer, mc, func(mc *v1alpha1.MeshiCluster) { mc.Annotations = nil })
	eventually(t, func() string {
		if m := r.says(t, mc, v1alpha1.ConditionPaused, metav1.ConditionTrue, clusterv1.PausedReason); m != "the Cluster is paused (spec.paused)" {
			return m
		}
		return ""
	})
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
	r.says(t, mc, v1alpha1.ConditionPaused, metav1.ConditionFalse, clusterv1.NotPausedReason)
	r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoEndpoint)

	// so it is before Cluster API has linked the two, as it links nothing of a Cluster that
	// is paused
	c = &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: r.listed, Name: "fourth"}}
	c.Spec.Paused = &yes
	c.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{APIGroup: v1alpha1.GroupVersion.Group, Kind: "MeshiCluster", Name: "fourth"}
	must(t, r.admin.Create(t.Context(), c))
	unlinked := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: r.listed, Name: "fourth"}}
	must(t, r.admin.Create(t.Context(), unlinked))
	r.says(t, unlinked, v1alpha1.ConditionPaused, metav1.ConditionTrue, clusterv1.PausedReason)
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
	r.says(t, unlinked, v1alpha1.ConditionPaused, metav1.ConditionFalse, clusterv1.NotPausedReason)
	r.says(t, unlinked, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonWaitingForCluster)

	// one that another program answers for was left alone all the while
	must(t, r.admin.Get(t.Context(), client.ObjectKeyFromObject(others), others))
	if !reflect.DeepEqual(others.Status, v1alpha1.MeshiClusterStatus{}) {
		t.Errorf("a MeshiCluster of another program got a status: %+v", others.Status)
	}

	// it goes without waiting for anybody
	must(t, r.admin.Delete(t.Context(), mc))
	if err := r.admin.Get(t.Context(), client.ObjectKeyFromObject(mc), mc); !apierrors.IsNotFound(err) {
		t.Errorf("a deleted MeshiCluster is still there: %v", err)
	}
}

// machine makes a Machine and its MeshiMachine; Cluster API has not linked them yet.
func (r *running) machine(t *testing.T, name string, controlPlane bool, change func(*clusterv1.Machine, *v1alpha1.MeshiMachine)) (*clusterv1.Machine, *v1alpha1.MeshiMachine) {
	t.Helper()
	m, mm := machineOf(name, controlPlane)
	m.Namespace, mm.Namespace, mm.Labels = r.listed, r.listed, nil
	m.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{APIGroup: v1alpha1.GroupVersion.Group, Kind: "MeshiMachine", Name: name}
	if change != nil {
		change(m, mm)
	}
	must(t, r.admin.Create(t.Context(), mm))
	must(t, r.admin.Create(t.Context(), m))
	return m, mm
}

// link does what Cluster API does with a Machine and its MeshiMachine.
func (r *running) link(t *testing.T, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
	t.Helper()
	change(t, r.apiServer, mm, func(mm *v1alpha1.MeshiMachine) {
		mm.Labels = map[string]string{clusterv1.ClusterNameLabel: m.Spec.ClusterName}
		mm.OwnerReferences = []metav1.OwnerReference{{APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine", Name: m.Name, UID: m.UID}}
	})
}

// waitsFor is says for a machine: HostClaimed and Ready say the same.
func (r *running) waitsFor(t *testing.T, mm *v1alpha1.MeshiMachine, reason string) string {
	t.Helper()
	claimed := r.says(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, reason)
	if ready := meta.FindStatusCondition(mm.Status.Conditions, v1alpha1.ConditionReady); claimed == "" || ready == nil || ready.Reason != reason || ready.Message != claimed {
		t.Errorf("HostClaimed says %q, and Ready is %+v", claimed, ready)
	}
	if strings.Contains(fmt.Sprint(mm.Status), installtest.PlantedToken) {
		t.Errorf("a secret is in %+v", mm.Status)
	}
	return claimed
}

// TestMeshiMachine takes a worker through everything that it waits for, one thing after the
// other, until a host is there for it: nothing of that writes to a host. Then it runs, and
// goes.
func TestMeshiMachine(t *testing.T) {
	files, profiles := storage(t)
	r := needAPIServer(t).run(t, false, profiles)
	files.Fail(503)
	ctx, yes := t.Context(), true
	node := freeServer(t, "node-1", "2345678")
	node.host.Labels["role"] = "storage"
	r.add(t, node)

	m, mm := r.machine(t, "first-workers-1", false, func(m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
		m.Spec.Bootstrap = clusterv1.Bootstrap{ConfigRef: clusterv1.ContractVersionedObjectReference{APIGroup: "bootstrap.cluster.x-k8s.io", Kind: "TalosConfig", Name: "first-workers-1"}}
	})
	if msg := r.waitsFor(t, mm, v1alpha1.ReasonWaitingForCluster); !strings.Contains(msg, "no Machine") {
		t.Errorf("not linked: %q", msg)
	}
	c, mc := r.cluster(t, "first", nil)
	// paused before Cluster API has linked them
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
	r.says(t, mm, v1alpha1.ConditionPaused, metav1.ConditionTrue, clusterv1.PausedReason)
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
	r.says(t, mm, v1alpha1.ConditionPaused, metav1.ConditionFalse, clusterv1.NotPausedReason)
	r.link(t, m, mm)
	eventually(t, func() string {
		if msg := r.waitsFor(t, mm, v1alpha1.ReasonWaitingForCluster); !strings.Contains(msg, "MeshiCluster says why") {
			return msg
		}
		return ""
	})

	change(t, r.apiServer, mc, func(mc *v1alpha1.MeshiCluster) {
		mc.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "first.example.com", Port: 6443}
	})
	r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonEndpointKnown)
	changeStatus(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Status.Initialization.InfrastructureProvisioned = &yes })
	r.waitsFor(t, mm, v1alpha1.ReasonWaitingForBootstrapData)

	secret := bootstrapSecret(r.listed, secretName, "kind: Config\ntoken: "+installtest.PlantedToken+"\n")
	change(t, r.apiServer, m, func(m *clusterv1.Machine) { m.Spec.Bootstrap.DataSecretName = &secret.Name })
	r.waitsFor(t, mm, v1alpha1.ReasonWaitingForControlPlane)
	changeStatus(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Status.Initialization.ControlPlaneInitialized = &yes })
	if msg := r.waitsFor(t, mm, v1alpha1.ReasonWaitingForBootstrapData); !strings.Contains(msg, secret.Name) {
		t.Errorf("a Secret that is not there: %q", msg)
	}

	must(t, r.admin.Create(ctx, secret)) // no watch tells of it
	r.waitsFor(t, mm, v1alpha1.ReasonWrongConfig)
	change(t, r.apiServer, secret, func(s *corev1.Secret) { s.Data[bootstrapValue] = []byte(machineConfig(t, "worker")) })
	r.waitsFor(t, mm, v1alpha1.ReasonWaitingForStorage)
	files.Fail(0)
	if msg := r.waitsFor(t, mm, v1alpha1.ReasonNoHost); msg != "no host has these labels" {
		t.Errorf("no host: %q", msg)
	}

	change(t, r.apiServer, node.host, func(h *v1alpha1.MeshiHost) { h.Labels["role"], h.Spec.Maintenance = "worker", true })
	eventually(t, func() string {
		if msg := r.waitsFor(t, mm, v1alpha1.ReasonNoHost); msg != "1 host has these labels: 1 in maintenance" {
			return "a host in maintenance: " + msg
		}
		return ""
	})
	if len(mm.Finalizers) != 1 || mm.Finalizers[0] != v1alpha1.FinalizerMachine || mm.Annotations[annotationBlockMove] != "true" || mm.Spec.ProviderID != "" {
		t.Errorf("the machine could vanish, or move: %+v", mm)
	}

	// paused: the last word stays, and nothing new is said or done
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = &yes })
	r.says(t, mm, v1alpha1.ConditionPaused, metav1.ConditionTrue, clusterv1.PausedReason)
	change(t, r.apiServer, node.host, func(h *v1alpha1.MeshiHost) { h.Spec.Maintenance = false })
	stays(t, func() string {
		must(t, r.admin.Get(ctx, client.ObjectKeyFromObject(mm), mm))
		if got := meta.FindStatusCondition(mm.Status.Conditions, v1alpha1.ConditionHostClaimed); got.Reason != v1alpha1.ReasonNoHost {
			return "a paused machine goes on: " + got.Reason
		}
		return ""
	})
	// nobody but this test wrote to the host
	h := &v1alpha1.MeshiHost{}
	must(t, r.admin.Get(ctx, client.ObjectKeyFromObject(node.host), h))
	if h.ResourceVersion != node.host.ResourceVersion || h.Spec.ConsumerRef != nil || len(h.Finalizers) > 0 {
		t.Errorf("the host was written: %+v", h)
	}

	hosts := r.hosts(t)
	change(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Spec.Paused = nil })
	r.says(t, mm, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonInstalled)
	if !v1alpha1.Provisioned(mm) || mm.Spec.ProviderID != "meshi://hetzner-robot/2345678" {
		t.Errorf("a machine that runs: %q, %+v", mm.Spec.ProviderID, mm.Status)
	}
	change(t, r.apiServer, m, func(m *clusterv1.Machine) { m.Finalizers = []string{clusterv1.MachineFinalizer} })
	r.goes(t, m, mm)
	eventually(t, func() string {
		if err := r.admin.Get(ctx, client.ObjectKeyFromObject(mm), mm); !apierrors.IsNotFound(err) {
			return fmt.Sprintf("a deleted MeshiMachine is still there: %v, %+v", err, mm.Status)
		}
		must(t, r.admin.Get(ctx, client.ObjectKeyFromObject(h), h))
		if h.Spec.ConsumerRef != nil || h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
			return fmt.Sprintf("the host did not come back: %+v", h)
		}
		return ""
	})
	if asked, ordered := hosts.asked(), hosts.ordered(); len(asked) != 1 || len(ordered) != 1 {
		t.Errorf("%q were asked for, and the orders are %+v", asked, ordered)
	}
}

// TestControlPlaneMachine: one of the control plane waits for no control plane and takes the
// location that Cluster API chose; one with a provider ID of somebody else takes none.
func TestControlPlaneMachine(t *testing.T) {
	_, profiles := storage(t)
	r := needAPIServer(t).run(t, true, profiles)
	yes := true
	r.add(t, freeServer(t, "node-1", "2345678"))
	r.add(t, freeServer(t, "node-2", "2345679"))
	c, _ := r.cluster(t, "first", func(mc *v1alpha1.MeshiCluster) {
		mc.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "first.example.com", Port: 6443}
	})
	changeStatus(t, r.apiServer, c, func(c *clusterv1.Cluster) { c.Status.Initialization.InfrastructureProvisioned = &yes })
	must(t, r.admin.Create(t.Context(), bootstrapSecret(r.listed, secretName, machineConfig(t, "controlplane"))))

	in := func(location string) func(*clusterv1.Machine, *v1alpha1.MeshiMachine) {
		return func(m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) { m.Spec.FailureDomain = location }
	}
	m, mm := r.machine(t, "first-1", true, in("fsn1"))
	r.link(t, m, mm)
	if msg := r.says(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionTrue, v1alpha1.ReasonClaimed); msg != "the host node-1" {
		t.Errorf("the host of the first: %q", msg)
	}
	r.says(t, mm, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling)
	m, mm = r.machine(t, "first-2", true, in("hel1"))
	r.link(t, m, mm)
	if msg := r.waitsFor(t, mm, v1alpha1.ReasonNoHost); msg != "2 hosts have these labels: 1 claimed, 1 in another location (the Machine asks for the location hel1)" {
		t.Errorf("another location: %q", msg)
	}
	m, mm = r.machine(t, "first-3", true, func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
		mm.Spec.ProviderID = "meshi://hetzner-robot/2345678"
	})
	r.link(t, m, mm)
	r.waitsFor(t, mm, v1alpha1.ReasonForeignProviderID)
	m, mm = r.machine(t, "first-4", true, func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile.Name = "ubuntu-24.04" })
	r.link(t, m, mm)
	r.waitsFor(t, mm, v1alpha1.ReasonWrongProfile)
	// a Machine of the same name that was made anew is not the owner
	m, mm = r.machine(t, "first-5", true, nil)
	m.UID = "3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	r.link(t, m, mm)
	r.waitsFor(t, mm, v1alpha1.ReasonWaitingForCluster)
	// no Secret has such a name, and no request asks for it
	m, mm = r.machine(t, "first-6", true, func(m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
		name := "a%2f..%2f"
		m.Spec.Bootstrap.DataSecretName = &name
	})
	r.link(t, m, mm)
	if msg := r.waitsFor(t, mm, v1alpha1.ReasonWaitingForBootstrapData); !strings.Contains(msg, "there is no Secret a%2f..%2f") {
		t.Errorf("a name that is none: %q", msg)
	}
	// the words about a profile of the inventory leave out what is in it
	must(t, r.admin.Create(t.Context(), &v1alpha1.MeshiOSProfile{ObjectMeta: metav1.ObjectMeta{Namespace: r.stock, Name: "broken"},
		Spec: v1alpha1.MeshiOSProfileSpec{YAML: "os: debian-13\ndisks: lvm-linear\nusers:\n  - {name: anna, sudo: true, keys: [" + ofInventory + " for db7]}\n"}}))
	m, mm = r.machine(t, "first-7", true, func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
		mm.Spec.OSProfile = v1alpha1.MachineOSProfile{Name: "broken", Source: v1alpha1.ProfileOwn}
	})
	r.link(t, m, mm)
	if msg := r.waitsFor(t, mm, v1alpha1.ReasonWrongProfile); !strings.Contains(msg, "its condition Valid") || strings.Contains(fmt.Sprint(mm.Status), ofInventory) {
		t.Errorf("a broken profile of the inventory: %q", msg)
	}
	// a selector with several mistakes is written once
	m, mm = r.machine(t, "first-8", true, func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
		mm.Spec.HostSelector.MatchLabels = map[string]string{"role": "control plane", "zone": "fsn 1", "rack": "a b"}
	})
	r.link(t, m, mm)
	r.waitsFor(t, mm, v1alpha1.ReasonNoHost)
	stays(t, func() string {
		now := &v1alpha1.MeshiMachine{}
		must(t, r.admin.Get(t.Context(), client.ObjectKeyFromObject(mm), now))
		if now.ResourceVersion != mm.ResourceVersion {
			return fmt.Sprintf("the machine was written again: %+v, and before %+v", now.Status, mm.Status)
		}
		return ""
	})
}

// TestNamespaces: nobody looks at an object in a namespace that is not listed, and the log
// says at the start which of those have servers.
func TestNamespaces(t *testing.T) {
	_, profiles := storage(t)
	s := needAPIServer(t)
	r := &running{apiServer: s, stock: s.namespace(t, "inventory"), listed: s.namespace(t, "clusters")}
	other := s.namespace(t, "elsewhere")
	for i, ns := range []string{r.listed, other, other} {
		node := freeServer(t, fmt.Sprintf("node-%d", i), fmt.Sprintf("234567%d", i))
		node.host.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: ns, Name: "first-1"}
		r.add(t, node)
	}
	there, _ := machineOf("first-1", false)
	_, mm := machineOf("first-1", false)
	there.Namespace, mm.Namespace = other, other
	there.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{APIGroup: v1alpha1.GroupVersion.Group, Kind: "MeshiMachine", Name: mm.Name}
	must(t, s.admin.Create(t.Context(), there))
	must(t, s.admin.Create(t.Context(), mm))
	r.start(t, true, profiles, r.listed)

	eventually(t, func() string {
		if lines := r.logs.with("not listed for clusters has servers"); len(lines) != 1 || !strings.Contains(lines[0], `"namespace"="`+other+`" "servers"=2`) {
			return fmt.Sprintf("the log has %q", lines)
		}
		return ""
	})
	_, here := r.machine(t, "first-2", false, nil)
	r.waitsFor(t, here, v1alpha1.ReasonWaitingForCluster)
	stays(t, func() string {
		must(t, s.admin.Get(t.Context(), client.ObjectKeyFromObject(mm), mm))
		if len(mm.Status.Conditions) > 0 {
			return fmt.Sprintf("a MeshiMachine that is not in a listed namespace: %+v", mm.Status)
		}
		return ""
	})
	for _, what := range r.asked.list() {
		if strings.HasSuffix(what, " "+other) {
			t.Errorf("meshi asked for something in a namespace that is not listed: %s", what)
		}
	}
}

// TestNoNamespaces: without a list nothing of clusters is asked for, and namespaces that
// have servers are told of all the same.
func TestNoNamespaces(t *testing.T) {
	_, profiles := storage(t)
	s := needAPIServer(t)
	r := &running{apiServer: s, stock: s.namespace(t, "inventory")}
	node := freeServer(t, "node-1", "2345678")
	node.host.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: "clusters-gone", Name: "first-1"}
	r.add(t, node)
	r.start(t, false, profiles)
	eventually(t, func() string {
		if lines := r.logs.with("not listed for clusters has servers"); len(lines) != 1 || !strings.Contains(lines[0], `"namespace"="clusters-gone" "servers"=1`) {
			return fmt.Sprintf("the log has %q", lines)
		}
		return ""
	})
	stays(t, func() string {
		for _, what := range r.asked.list() {
			if what != "list meshihosts "+r.stock && what != "watch meshihosts "+r.stock {
				return "meshi asked for " + what
			}
		}
		return ""
	})
}

// TestRights compares what the controllers ask for in a listed namespace with what the role
// meshi-clusters gives, from the first look at a machine to its last. The rest of the suite
// runs with that role alone, so nothing that they ask for is missing; here nothing is there
// that nobody asks for, but for what is named.
func TestRights(t *testing.T) {
	_, profiles := storage(t)
	r := needAPIServer(t).run(t, false, profiles)
	r.add(t, freeServer(t, "node-1", "2345678"))
	r.hosts(t)
	r.ready(t, "first")
	for i, owner := range []metav1.OwnerReference{ // (a Machine is a MachineSet's, or one of a control plane)
		r.goesToo(t, machineSet, r.listed, "first", r.owns(t, machineDeployment, r.listed, "first")), r.owns(t, controlPlane, r.listed, "first"),
	} {
		m, mm := r.worker(t, fmt.Sprintf("first-%d", i), func(m *clusterv1.Machine, _ *v1alpha1.MeshiMachine) {
			m.OwnerReferences = []metav1.OwnerReference{owner}
		})
		r.says(t, mm, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonInstalled)
		r.goes(t, m, mm)
		eventually(t, func() string {
			if r.now(t, mm) {
				return fmt.Sprintf("the machine is still there: %+v", mm.Status)
			}
			return ""
		})
	}

	given := map[string]bool{}
	for _, rule := range rules(t, "meshi-clusters") {
		for _, resource := range rule.Resources {
			for _, verb := range rule.Verbs {
				given[verb+" "+resource+" "+r.listed] = true
			}
		}
	}
	// What nobody asks for: meshi changes an object with patch and not with update, it reads
	// its MeshiClusters from the cache and writes only their status, and the templates are
	// Cluster API's to read.
	unused := map[string]bool{}
	for _, what := range []string{
		"get meshiclusters", "update meshiclusters", "patch meshiclusters", "get meshiclusters/status", "update meshiclusters/status", "update meshiclusters/finalizers",
		"update meshimachines", "get meshimachines/status", "update meshimachines/status", "update meshimachines/finalizers",
		"get meshimachinetemplates", "list meshimachinetemplates", "watch meshimachinetemplates", "update meshimachinetemplates", "patch meshimachinetemplates", "update meshimachinetemplates/finalizers",
	} {
		if what += " " + r.listed; !given[what] {
			t.Errorf("the role does not give %s any more", what)
		}
		unused[what] = true
	}
	asked := map[string]bool{}
	for _, what := range r.asked.list() {
		if asked[what] = true; strings.HasSuffix(what, " "+r.listed) && !given[what] {
			t.Errorf("the role does not give %s", what)
		}
		// (the machine configuration goes into a Secret beside the host, for its install)
		if strings.Contains(what, " secrets ") && !slices.Contains([]string{"get secrets " + r.listed, "get secrets " + r.stock, "create secrets " + r.stock}, what) {
			t.Errorf("meshi asked to %s", what)
		}
	}
	for what := range given {
		if asked[what] == unused[what] {
			t.Errorf("the role gives %s: asked for %v, named here as unused %v", what, asked[what], unused[what])
		}
	}
}

// TestKindsComeAndGo: without Cluster API meshi runs on and says so once; the controllers
// begin when its kinds are there, end when they are taken away, and begin again.
func TestKindsComeAndGo(t *testing.T) {
	needAPIServer(t)
	s, err := startAPIServer()
	must(t, err)
	t.Cleanup(func() { _ = s.env.Stop() })
	_, profiles := storage(t)
	r := s.run(t, true, profiles)
	const waits, starts, stopped = "wait for kinds that are not there", "the controllers for clusters start", "as kinds that they need are gone"
	stays(t, func() string {
		if n := len(r.logs.with(starts)); n > 0 {
			return "the controllers run without Cluster API"
		}
		return ""
	})
	if lines := r.logs.with(waits); len(lines) != 1 || !strings.Contains(lines[0], "Cluster (cluster.x-k8s.io/v1beta2), Machine (cluster.x-k8s.io/v1beta2)") {
		t.Fatalf("while meshi waits the log has %q", lines)
	}
	for round := 1; round <= 2; round++ {
		installClusterAPI(t, s)
		eventually(t, func() string {
			if n := len(r.logs.with(starts)); n != round {
				return fmt.Sprintf("the controllers started %d times, want %d", n, round)
			}
			return ""
		})
		_, mc := r.cluster(t, fmt.Sprintf("round-%d", round), nil)
		r.says(t, mc, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonNoEndpoint)
		if round == 2 {
			break // and the manager ends with controllers that run
		}
		for _, crd := range clusterAPICRDs {
			must(t, s.admin.Delete(t.Context(), &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: crd.Name}}))
		}
		eventually(t, func() string {
			if lines := r.logs.with(stopped); len(lines) != 1 {
				return fmt.Sprintf("without the kinds the log has %q", lines)
			}
			return ""
		})
		stays(t, func() string {
			select {
			case err := <-r.ended:
				r.ended <- err
				return fmt.Sprintf("the manager ended: %v", err)
			default:
				return ""
			}
		})
	}
}

// installClusterAPI gives an API server the kinds of Cluster API.
func installClusterAPI(t *testing.T, s *apiServer) {
	t.Helper()
	for _, crd := range clusterAPICRDs {
		eventually(t, func() string {
			if err := s.admin.Create(t.Context(), crd.DeepCopy()); err != nil && !apierrors.IsAlreadyExists(err) {
				t.Fatal(err)
			}
			got := &apiextensionsv1.CustomResourceDefinition{}
			must(t, client.IgnoreNotFound(s.admin.Get(t.Context(), client.ObjectKeyFromObject(crd), got)))
			for _, c := range got.Status.Conditions {
				if c.Type == apiextensionsv1.Established && c.Status == apiextensionsv1.ConditionTrue && got.DeletionTimestamp == nil {
					return ""
				}
			}
			return crd.Name + " is not established"
		})
	}
}
