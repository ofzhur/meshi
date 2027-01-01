// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

var machineKind = clusterv1.GroupVersion.WithKind("Machine")

// crd is the CRD of a kind, with its name alone.
func crd(kind schema.GroupVersionKind) *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: strings.ToLower(kind.Kind) + "s." + kind.Group}}
}

// allOf are the objects of a kind in all namespaces.
func (s *apiServer) allOf(t *testing.T, kind schema.GroupVersionKind) []metav1.PartialObjectMetadata {
	t.Helper()
	all := &metav1.PartialObjectMetadataList{}
	all.SetGroupVersionKind(kind.GroupVersion().WithKind(kind.Kind + "List"))
	must(t, s.admin.List(t.Context(), all))
	return all.Items
}

// crdGoes has somebody delete the CRD of a kind, and waits until Kubernetes has deleted every
// object of that. They stay, as all of them have a finalizer here, and so does the CRD.
func (s *apiServer) crdGoes(t *testing.T, kind schema.GroupVersionKind) {
	t.Helper()
	must(t, s.admin.Delete(t.Context(), crd(kind)))
	eventually(t, func() string {
		for _, o := range s.allOf(t, kind) {
			if o.DeletionTimestamp == nil {
				return fmt.Sprintf("the %s %s is not being deleted", kind.Kind, o.Name)
			}
		}
		return ""
	})
}

// crdGone waits until the CRD of a kind is gone.
func (s *apiServer) crdGone(t *testing.T, kind schema.GroupVersionKind) {
	t.Helper()
	eventually(t, func() string {
		if err := s.admin.Get(t.Context(), client.ObjectKeyFromObject(crd(kind)), crd(kind)); !apierrors.IsNotFound(err) {
			return fmt.Sprintf("the CRD of the %ss is still there: %v", kind.Kind, err)
		}
		return ""
	})
}

// crdEnds removes the finalizers of all objects of a kind whose CRD is being deleted, and
// with the last of them that goes.
func (s *apiServer) crdEnds(t *testing.T, kind schema.GroupVersionKind) {
	t.Helper()
	for _, o := range s.allOf(t, kind) {
		o.SetGroupVersionKind(kind)
		s.freed(t, &o)
	}
	s.crdGone(t, kind)
}

// crdForced has somebody force a CRD away that is being deleted, and make it again: what is
// of its kind is there again, and still being deleted.
func (s *apiServer) crdForced(t *testing.T, kind schema.GroupVersionKind) {
	t.Helper()
	o := crd(kind)
	must(t, s.admin.Get(t.Context(), client.ObjectKeyFromObject(o), o))
	s.freed(t, crd(kind))
	s.crdGone(t, kind)
	o.ObjectMeta, o.Status = metav1.ObjectMeta{Name: o.Name, Labels: o.Labels, Annotations: o.Annotations}, apiextensionsv1.CustomResourceDefinitionStatus{}
	must(t, s.admin.Create(t.Context(), o))
	eventually(t, func() string {
		all := &metav1.PartialObjectMetadataList{}
		all.SetGroupVersionKind(kind.GroupVersion().WithKind(kind.Kind + "List"))
		if err := s.admin.List(t.Context(), all); err != nil || len(all.Items) == 0 || all.Items[0].DeletionTimestamp == nil {
			return fmt.Sprintf("the %ss are not there again: %v, %+v", kind.Kind, err, all.Items)
		}
		return ""
	})
}

// TestCRDGoes: somebody deletes a CRD of Cluster API, and with it Kubernetes deletes every
// object of its kind. Nothing is ordered then, also where somebody had deleted the Cluster
// before, and a person decides about each server, also where the CRD was forced away and made
// again meanwhile. What was ordered before goes on. The controllers run, and they stop only
// once the CRDs are gone. An upgrade that takes a version away deletes no CRD.
func TestCRDGoes(t *testing.T) {
	needAPIServer(t)
	s, err := startAPIServer(clusterAPIFiles) // (one of its own, as the CRDs go)
	must(t, err)
	t.Cleanup(func() { _ = s.env.Stop() })
	_, profiles := storage(t)
	keeps := func(c *clusterv1.Cluster) { c.Finalizers = []string{clusterv1.ClusterFinalizer} }
	ofWorkers := func(b *bench, m *clusterv1.Machine) { b.ofWorkers(t, m) }
	waits := func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine, kind schema.GroupVersionKind) func() string {
		return b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonCRDDeleted, crd(kind).Name,
			"meshi cannot tell whether somebody had deleted the Cluster first or this machine before: nothing was stopped or erased on the host node-1",
			`patch meshihost node-1 --type merge -p '{"spec":{"giveBack":{"disks":"Erase"`)
	}
	byAnna := func(t *testing.T, b *bench, mm *v1alpha1.MeshiMachine) {
		t.Helper()
		b.orders(t, "node-1")
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
		if orders := b.side.ordered(); len(orders) != 1 || orders[0].By != "anna" {
			t.Errorf("the orders are %+v", orders)
		}
	}

	t.Run("an upgrade of the provider takes a version of the control planes away", func(t *testing.T) {
		b := newBenchOn(t, s, profiles)
		m, mm := b.ran(t, nil)
		b.ofControlPlane(t, m)
		ref := b.owns(t, controlPlane, b.listed, "first-control-plane", b.isCluster())
		if _, err := b.r.live.RESTMapper().RESTMapping(controlPlane.GroupKind()); err != nil { // (it keeps what it hears now)
			t.Fatal(err)
		}
		next := controlPlane.GroupKind().WithVersion("v1alpha4")
		serves := func(version string) {
			change(t, s, crd(controlPlane), func(o *apiextensionsv1.CustomResourceDefinition) {
				if len(o.Spec.Versions) == 1 {
					o.Spec.Versions = append(o.Spec.Versions, *o.Spec.Versions[0].DeepCopy())
					o.Spec.Versions[1].Name, o.Spec.Versions[1].Storage = next.Version, false
				}
				for i := range o.Spec.Versions {
					o.Spec.Versions[i].Served = o.Spec.Versions[i].Name == version
				}
			})
			eventually(t, func() string {
				if now, lives, err := b.r.served(t.Context(), next.GroupKind()); err != nil || now == nil || now.Version != version || !lives {
					return fmt.Sprintf("the API server has the control planes as %v, %t, %v", now, lives, err)
				}
				return ""
			})
		}
		serves(next.Version)
		ref.APIVersion = next.GroupVersion().String()
		b.owned(t, m, ref)
		b.ownerGoes(t, next, b.listed, ref.Name)
		b.goes(t, m, mm)
		b.look(t)
		b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonMachineGone, "and so is the TalosControlPlane first-control-plane, but not the Cluster first"))
		b.untouched(t, mm)
		b.clusterGoes(t)
		b.until(t, b.gone(t, mm))
		b.until(t, b.given(t, "node-1"))
		serves(controlPlane.Version)
	})

	type happens func(*testing.T, *bench, *clusterv1.Machine, *v1alpha1.MeshiMachine)
	var old *v1alpha1.MeshiHost
	for name, tc := range map[string]struct {
		kind schema.GroupVersionKind
		// before happens before somebody deletes the CRD, and so on; nil for nothing.
		before, meanwhile, after happens
	}{
		"the MachineSets": {kind: machineSet, meanwhile: func(t *testing.T, b *bench, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.goes(t, m, mm) // (with its Cluster a machine goes only later, and says so before)
		}},
		"the MachineSets, and somebody had deleted the MeshiMachine before": {kind: machineSet, before: func(t *testing.T, b *bench, _ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			must(t, b.admin.Delete(t.Context(), mm))
			b.look(t)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonMachineNotDeleted))
		}},
		"the Clusters": {kind: clusterKind},
		"the Clusters, and the host is made anew meanwhile": {kind: clusterKind, meanwhile: func(t *testing.T, b *bench, _ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.look(t)
			old = b.host(t, "node-1")
			b.torn(t, old)
			b.look(t)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonHostDeleted))
		}, after: func(t *testing.T, b *bench, _ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
			b.comesAnew(t, old, nil)
			b.look(t)
			b.calm(t, b.saysNow(t, mm, v1alpha1.ConditionHostClaimed, metav1.ConditionTrue, v1alpha1.ReasonClaimed))
		}},
	} {
		t.Run("the CRD is forced away and made again: that of "+name, func(t *testing.T) {
			b := newBenchOn(t, s, profiles)
			change(t, s, b.first, keeps)
			m, mm := b.ran(t, nil)
			ofWorkers(b, m)
			then := func(what happens) {
				if what != nil {
					what(t, b, m, mm)
				}
			}
			then(tc.before)
			s.crdGoes(t, tc.kind)
			then(tc.meanwhile)
			b.look(t)
			b.calm(t, waits(t, b, mm, tc.kind))
			s.crdForced(t, tc.kind)
			eventually(t, func() string {
				if crds, err := b.r.crdsGoing(t.Context(), b.first, m); err != nil || len(crds) > 0 {
					return fmt.Sprintf("the CRD was made again, and being deleted are %q, %v", crds, err)
				}
				return ""
			})
			then(tc.after)
			b.calm(t, waits(t, b, mm, tc.kind))
			b.goes(t, m, mm)
			b.calm(t, waits(t, b, mm, tc.kind))
			byAnna(t, b, mm)
		})
	}

	// Every machine runs before the first CRD goes: nobody can make one after that. So the
	// later ones find the CRDs of the earlier ones going too, and each has to name its own.
	type machine struct {
		*bench
		name string
		kind schema.GroupVersionKind
		m    *clusterv1.Machine
		mm   *v1alpha1.MeshiMachine
		// gone says that the CRD is gone by the time that Cluster API waits for the server.
		gone bool
	}
	var all []*machine
	runs := func(name string, kind schema.GroupVersionKind, owned func(*bench, *clusterv1.Machine)) *machine {
		b := newBenchOn(t, s, profiles)
		change(t, s, b.first, keeps)
		m, mm := b.ran(t, nil)
		owned(b, m)
		all = append(all, &machine{bench: b, name: name, kind: kind, m: m, mm: mm})
		return all[len(all)-1]
	}
	runs("the MachineDeployments", machineDeployment, ofWorkers)
	runs("the MachineSets", machineSet, ofWorkers)
	runs("the control planes", controlPlane, func(b *bench, m *clusterv1.Machine) {
		b.ofControlPlane(t, m)
		b.owned(t, m, b.owns(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
	})
	runs("the control planes, and the Cluster names none", controlPlane, func(b *bench, m *clusterv1.Machine) {
		b.owned(t, m, b.owns(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
	})
	runs("the control planes, and it is gone since", controlPlane, func(b *bench, m *clusterv1.Machine) { b.ofControlPlane(t, m) }).gone = true
	runs("the Machines", machineKind, ofWorkers)
	runs("the Clusters", clusterKind, ofWorkers)
	runs("the Clusters, and somebody had deleted the Cluster before", clusterKind, func(b *bench, m *clusterv1.Machine) {
		b.ofWorkers(t, m)
		b.clusterGoes(t)
	})

	ordered := newBenchOn(t, s, profiles)
	change(t, s, ordered.first, keeps)
	m, back := ordered.ran(t, nil)
	ordered.side.stuck = true
	ordered.goes(t, m, back)
	giving := ordered.saysNow(t, back, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonGivingBack)
	ordered.until(t, giving)

	r := s.run(t, false, profiles)
	r.add(t, freeServer(t, "node-1", "2345678"))
	r.hosts(t)
	change(t, s, r.ready(t, "first"), keeps)
	m, mm := r.worker(t, "first-workers-1", nil)
	r.says(t, mm, v1alpha1.ConditionReady, metav1.ConditionTrue, v1alpha1.ReasonInstalled)

	goes, ends := map[string]bool{}, map[string]bool{}
	for _, c := range all {
		name := crd(c.kind).Name
		if !goes[name] {
			goes[name] = true
			s.crdGoes(t, c.kind)
		}
		if c.gone {
			ends[name] = true
			s.crdEnds(t, c.kind)
		}
		t.Run("the CRD of "+c.name, func(t *testing.T) {
			c.goes(t, c.m, c.mm)
			c.look(t)
			c.calm(t, waits(t, c.bench, c.mm, c.kind))
			c.untouched(t, c.mm)
			byAnna(t, c.bench, c.mm)
		})
	}
	t.Run("the server was ordered back before", func(t *testing.T) {
		ordered.calm(t, giving)
		ordered.side.stuck = false
		ordered.until(t, ordered.gone(t, back))
		ordered.until(t, ordered.given(t, "node-1"))
	})
	t.Run("a meshi that runs", func(t *testing.T) {
		r.says(t, mm, v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonCRDDeleted) // (before it goes)
		r.goes(t, m, mm)
		h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: r.stock, Name: "node-1"}}
		const stopped = "as kinds that they need are gone"
		stays(t, func() string {
			if r.now(t, h); h.Spec.ConsumerRef == nil || h.Spec.GiveBack != nil || len(r.logs.with(stopped)) > 0 {
				return fmt.Sprintf("the host is %+v, and the log has %q", h.Spec, r.logs.with(stopped))
			}
			return ""
		})
		change(t, s, h, func(h *v1alpha1.MeshiHost) {
			h.Spec.GiveBack = &v1alpha1.HostGiveBack{Disks: v1alpha1.GiveBackErase, By: "anna", Provisioned: true}
		})
		eventually(t, func() string {
			if r.now(t, mm) {
				return fmt.Sprintf("the machine is still there: %+v", mm.Status)
			}
			return ""
		})
		for _, c := range all {
			if name := crd(c.kind).Name; !ends[name] {
				ends[name] = true
				s.crdEnds(t, c.kind)
			}
		}
		eventually(t, func() string {
			if lines := r.logs.with(stopped); len(lines) != 1 {
				return fmt.Sprintf("without the kinds the log has %q", lines)
			}
			return ""
		})
	})
}

// TestKindsThatNobodyTells: where the API server does not say which kinds it has, nothing is
// ordered, and meshi goes on once it does.
func TestKindsThatNobodyTells(t *testing.T) {
	_, profiles := storage(t)
	noAnswer := errors.New("no answer")
	without := func(version string) func(*machineReconciler) {
		return func(r *machineReconciler) {
			tells := r.serves
			r.serves = func(ctx context.Context, asked string) (*metav1.APIResourceList, error) {
				if asked == version {
					return nil, noAnswer
				}
				return tells(ctx, asked)
			}
		}
	}
	for name, tc := range map[string]struct {
		breaks func(*machineReconciler)
		says   string
	}{
		"Cluster API's own":          {without(clusterv1.GroupVersion.String()), "the kinds of " + clusterv1.GroupVersion.String()},
		"those of the control plane": {without(controlPlane.GroupVersion().String()), "the kinds of " + controlPlane.GroupVersion().String()},
		"the versions of the control plane": {func(r *machineReconciler) {
			r.group = func(context.Context, string) (*metav1.APIGroup, error) { return nil, noAnswer }
		}, "the versions of " + controlPlane.Group},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBench(t, profiles)
			m, mm := b.ran(t, nil)
			b.ofControlPlane(t, m)
			b.owned(t, m, b.owns(t, controlPlane, b.listed, "first-control-plane", b.isCluster()))
			b.goes(t, m, mm)
			was := *b.r
			tc.breaks(b.r)
			if _, err := b.r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(mm)}); !errors.Is(err, noAnswer) || !strings.Contains(err.Error(), "asking the API server for "+tc.says+": ") {
				t.Errorf("without an answer: %v", err)
			}
			b.untouched(t, mm)
			*b.r = was
			b.until(t, b.gone(t, mm))
			b.until(t, b.given(t, "node-1"))
		})
	}
}
