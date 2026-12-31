// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

func settings() v1alpha1.MeshiMachineSettings {
	return v1alpha1.MeshiMachineSettings{
		HostSelector: metav1.LabelSelector{MatchLabels: map[string]string{"role": "worker"}},
		OSProfile:    v1alpha1.MachineOSProfile{Name: "talos-1.15"},
	}
}

func select1(e metav1.LabelSelectorRequirement) metav1.LabelSelector {
	return metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{e}}
}

// TestDefaults: what a person leaves out is written into the objects, so that a later
// version with another default changes no machine that is there.
func TestDefaults(t *testing.T) {
	s := needAPIServer(t)
	ns := s.namespace(t, "clusters")
	mm := &v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "first-1"}, Spec: v1alpha1.MeshiMachineSpec{MeshiMachineSettings: settings()}}
	template := &v1alpha1.MeshiMachineTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "first"}}
	template.Spec.Template.Spec = settings()
	for _, o := range []client.Object{mm, template} {
		must(t, s.admin.Create(t.Context(), o))
	}
	for _, got := range []v1alpha1.MeshiMachineSettings{mm.Spec.MeshiMachineSettings, template.Spec.Template.Spec} {
		if got.OSProfile.Source != v1alpha1.ProfilePublished || got.DisksOnReturn != v1alpha1.DisksErase || got.NetworkFromConfig {
			t.Errorf("the defaults are %+v", got)
		}
	}
}

// TestCRDRefuses: what the kinds do not take, on a creation and as a change.
func TestCRDRefuses(t *testing.T) {
	s := needAPIServer(t)
	ns := s.namespace(t, "clusters")
	machine := func(change func(*v1alpha1.MeshiMachine)) client.Object {
		o := &v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, GenerateName: "first-"}, Spec: v1alpha1.MeshiMachineSpec{MeshiMachineSettings: settings()}}
		change(o)
		return o
	}
	cluster := func(change func(*v1alpha1.MeshiCluster)) client.Object {
		o := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: ns, GenerateName: "first-"}}
		change(o)
		return o
	}
	for name, tc := range map[string]struct {
		object client.Object
		want   string // "" for an object that is right
	}{
		"a machine":         {object: machine(func(*v1alpha1.MeshiMachine) {})},
		"an empty selector": {machine(func(o *v1alpha1.MeshiMachine) { o.Spec.HostSelector = metav1.LabelSelector{} }), "an empty selector would take any host"},
		"a selector with an empty list": {machine(func(o *v1alpha1.MeshiMachine) {
			o.Spec.HostSelector = metav1.LabelSelector{MatchLabels: map[string]string{}}
		}), "an empty selector would take any host"},
		"In": {object: machine(func(o *v1alpha1.MeshiMachine) {
			o.Spec.HostSelector = select1(metav1.LabelSelectorRequirement{Key: "a", Operator: "In", Values: []string{"b"}})
		})},
		"Exists": {object: machine(func(o *v1alpha1.MeshiMachine) {
			o.Spec.HostSelector = select1(metav1.LabelSelectorRequirement{Key: "a", Operator: "Exists"})
		})},
		"In without values": {machine(func(o *v1alpha1.MeshiMachine) {
			o.Spec.HostSelector = select1(metav1.LabelSelectorRequirement{Key: "a", Operator: "In"})
		}), "an operator is In or NotIn"},
		"Exists with a value": {machine(func(o *v1alpha1.MeshiMachine) {
			o.Spec.HostSelector = select1(metav1.LabelSelectorRequirement{Key: "a", Operator: "Exists", Values: []string{"b"}})
		}), "an operator is In or NotIn"},
		"another operator": {machine(func(o *v1alpha1.MeshiMachine) {
			o.Spec.HostSelector = select1(metav1.LabelSelectorRequirement{Key: "a", Operator: "Gt", Values: []string{"1"}})
		}), "an operator is In or NotIn"},
		"no profile":               {machine(func(o *v1alpha1.MeshiMachine) { o.Spec.OSProfile.Name = "" }), "spec.osProfile.name"},
		"a profile from elsewhere": {machine(func(o *v1alpha1.MeshiMachine) { o.Spec.OSProfile.Source = "theirs" }), "spec.osProfile.source"},
		"another way to return":    {machine(func(o *v1alpha1.MeshiMachine) { o.Spec.DisksOnReturn = "Burn" }), "spec.disksOnReturn"},
		"a name of 63":             {object: machine(func(o *v1alpha1.MeshiMachine) { o.GenerateName, o.Name = "", strings.Repeat("a", 63) })},
		"a name of 64":             {machine(func(o *v1alpha1.MeshiMachine) { o.GenerateName, o.Name = "", strings.Repeat("a", 64) }), "at most 63 characters"},

		"a cluster": {object: cluster(func(*v1alpha1.MeshiCluster) {})},
		"an endpoint": {object: cluster(func(o *v1alpha1.MeshiCluster) {
			o.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "first.example.com", Port: 6443}
		})},
		"an endpoint without a host": {cluster(func(o *v1alpha1.MeshiCluster) {
			o.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Port: 6443}
		}), "spec.controlPlaneEndpoint.host"},
		"an endpoint without a port": {cluster(func(o *v1alpha1.MeshiCluster) {
			o.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "first.example.com"}
		}), "spec.controlPlaneEndpoint.port"},
		"locations":                   {object: cluster(func(o *v1alpha1.MeshiCluster) { o.Spec.FailureDomains = []string{"fsn1-dc14", "hel1"} })},
		"a location twice":            {cluster(func(o *v1alpha1.MeshiCluster) { o.Spec.FailureDomains = []string{"hel1", "hel1"} }), "spec.failureDomains"},
		"a location that is no label": {cluster(func(o *v1alpha1.MeshiCluster) { o.Spec.FailureDomains = []string{"Hel 1"} }), "spec.failureDomains"},
	} {
		err := s.admin.Create(t.Context(), tc.object)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}

	mm := machine(func(*v1alpha1.MeshiMachine) {}).(*v1alpha1.MeshiMachine)
	template := &v1alpha1.MeshiMachineTemplate{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "first"}}
	template.Spec.Template.Spec = settings()
	for _, o := range []client.Object{mm, template} {
		must(t, s.admin.Create(t.Context(), o))
	}
	ofMachine := func(change func(*v1alpha1.MeshiMachine)) client.Object {
		o := &v1alpha1.MeshiMachine{}
		must(t, s.admin.Get(t.Context(), client.ObjectKeyFromObject(mm), o))
		change(o)
		return o
	}
	ofTemplate := func(change func(*v1alpha1.MeshiMachineTemplate)) client.Object {
		o := &v1alpha1.MeshiMachineTemplate{}
		must(t, s.admin.Get(t.Context(), client.ObjectKeyFromObject(template), o))
		change(o)
		return o
	}
	for _, tc := range []struct {
		name   string
		object func() client.Object
		want   string
	}{
		{"the selector", func() client.Object {
			return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.HostSelector.MatchLabels["role"] = "any" })
		}, "hostSelector is immutable"},
		{"the profile", func() client.Object {
			return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.OSProfile.Name = "talos-1.16" })
		}, "osProfile is immutable"},
		{"the network", func() client.Object {
			return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.NetworkFromConfig = true })
		}, "networkFromConfig is immutable"},
		{"what happens to the disks", func() client.Object {
			return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.DisksOnReturn = v1alpha1.DisksKeep })
		}, ""},
		{"a provider ID", func() client.Object {
			return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.ProviderID = "meshi://hetzner-robot/1" })
		}, ""},
		{"another provider ID", func() client.Object {
			return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.ProviderID = "meshi://hetzner-robot/2" })
		}, "providerID is immutable"},
		{"no provider ID", func() client.Object { return ofMachine(func(o *v1alpha1.MeshiMachine) { o.Spec.ProviderID = "" }) }, "providerID is immutable"},
		{"the template", func() client.Object {
			return ofTemplate(func(o *v1alpha1.MeshiMachineTemplate) { o.Spec.Template.Spec.DisksOnReturn = v1alpha1.DisksKeep })
		}, "is immutable: make a new template"},
		{"the template's labels", func() client.Object {
			return ofTemplate(func(o *v1alpha1.MeshiMachineTemplate) {
				o.Spec.Template.Metadata = &v1alpha1.TemplateMetadata{Labels: map[string]string{"a": "b"}}
			})
		}, ""},
	} {
		err := s.admin.Update(t.Context(), tc.object())
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("changing %s: %v, want %q", tc.name, err, tc.want)
		}
	}
}
