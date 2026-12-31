// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// ofInventory is something that a MeshiOSProfile of the inventory has in the wrong place,
// and that nobody may read in the conditions of a machine.
const ofInventory = "hunter2"

// secretName is the Secret with the machine configuration in the tests, and clusterSpace
// a listed namespace.
const (
	secretName   = "first-workers-1-bootstrap"
	clusterSpace = "clusters-first"
)

// withLines puts lines below machine: into a machine configuration.
func withLines(file, lines string) string {
	return strings.Replace(file, "machine:\n", "machine:\n"+lines, 1)
}

// machineOf is a Machine with a Secret, and its MeshiMachine: a worker, or one of the
// control plane.
func machineOf(name string, controlPlane bool) (*clusterv1.Machine, *v1alpha1.MeshiMachine) {
	secret := secretName
	m := &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Namespace: clusterSpace, Name: name, Labels: map[string]string{clusterv1.ClusterNameLabel: "first"}}}
	m.Spec.ClusterName, m.Spec.Bootstrap.DataSecretName = "first", &secret
	if controlPlane {
		m.Labels[clusterv1.MachineControlPlaneLabel] = ""
	}
	mm := &v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: clusterSpace, Name: name, Labels: map[string]string{clusterv1.ClusterNameLabel: "first"}}}
	mm.Spec.HostSelector = metav1.LabelSelector{MatchLabels: map[string]string{"role": "worker"}}
	mm.Spec.OSProfile = v1alpha1.MachineOSProfile{Name: "talos-1.15", Source: v1alpha1.ProfilePublished}
	return m, mm
}

// TestChecked: every mistake in a machine configuration and in a profile has its reason,
// and says where it is; no secret of the file is in the words.
func TestChecked(t *testing.T) {
	worker, controlPlane := machineConfig(t, "worker"), machineConfig(t, "controlplane")
	const image = "disks:\n  parts:\n    - {type: image, target: [first], size: all}\n"
	own := func(yaml string) *v1alpha1.MeshiOSProfile {
		return &v1alpha1.MeshiOSProfile{ObjectMeta: metav1.ObjectMeta{Namespace: stock, Name: "mine"}, Spec: v1alpha1.MeshiOSProfileSpec{YAML: yaml}}
	}
	mine := v1alpha1.MachineOSProfile{Name: "mine", Source: v1alpha1.ProfileOwn}
	published := func(name string) v1alpha1.MachineOSProfile {
		return v1alpha1.MachineOSProfile{Name: name, Source: v1alpha1.ProfilePublished}
	}
	for name, tc := range map[string]struct {
		file         string // "" for the worker's
		controlPlane bool
		// change changes the MeshiMachine; objects are there besides the Secret.
		change  func(*v1alpha1.MeshiMachine)
		objects []client.Object
		storage func(*osprofiletest.Storage)
		reason  string // "" for a system that goes on servers
		words   []string
		archs   []string
	}{
		"a worker":                 {archs: []string{"amd64", "arm64"}},
		"one of the control plane": {file: controlPlane, controlPlane: true},
		"with a host name":         {file: withLines(worker, "    network:\n        hostname: node-7\n")},
		"a network without its server's address waits for the servers": {file: withLines(worker, "    network:\n        interfaces:\n            - interface: eth0\n              dhcp: true\n")},

		"no Secret":                             {objects: []client.Object{}, file: "-", reason: v1alpha1.ReasonWaitingForBootstrapData, words: []string{secretName}},
		"a Secret without one":                  {file: " ", reason: v1alpha1.ReasonWrongConfig},
		"a file that is none":                   {file: "kind: Config\ntoken: " + installtest.PlantedToken + "\n", reason: v1alpha1.ReasonWrongConfig, words: []string{"the machine configuration"}},
		"a file that breaks off":                {file: worker[:strings.Index(worker, "    ca:")] + "  : [" + installtest.PlantedToken, reason: v1alpha1.ReasonWrongConfig, words: []string{"line "}},
		"a worker's file for the control plane": {controlPlane: true, reason: v1alpha1.ReasonWrongConfig, words: []string{"is for a worker", "is to be a controlplane"}},
		"the control plane's file for a worker": {file: controlPlane, reason: v1alpha1.ReasonWrongConfig, words: []string{"is for a controlplane", "is to be a worker"}},
		"a host name with a dot":                {file: withLines(worker, "    network:\n        hostname: node-7.example.com\n"), reason: v1alpha1.ReasonWrongConfig, words: []string{"the host name in the machine configuration has a dot"}},
		"a host name that is none":              {file: withLines(worker, "    network:\n        hostname: Node_7\n"), reason: v1alpha1.ReasonWrongConfig, words: []string{"machine.network.hostname (line 5)"}},
		"a MeshiMachine's name with a dot": {change: func(mm *v1alpha1.MeshiMachine) { mm.Name = "first.workers" }, reason: v1alpha1.ReasonWrongConfig,
			words: []string{"gives no host name", "MeshiMachine's has a dot"}},
		"a disk that the installer chooses": {file: withLines(worker, "    install:\n        wipe: false\n        diskSelector:\n            size: '< 1TB'\n")},

		"no such profile":                {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = published("talos-9.9") }, reason: v1alpha1.ReasonWrongProfile, words: []string{"talos-9.9"}},
		"a profile of another system":    {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = published("ubuntu-24.04") }, reason: v1alpha1.ReasonWrongProfile, words: []string{"ubuntu-24.04", "Talos"}},
		"a profile that nobody can read": {storage: func(s *osprofiletest.Storage) { s.Set("/profiles/talos-1.15.yaml", "os: [") }, reason: v1alpha1.ReasonWrongProfile, words: []string{"talos-1.15"}},
		"a profile that is gone":         {storage: func(s *osprofiletest.Storage) { s.Remove("/profiles/talos-1.15.yaml") }, reason: v1alpha1.ReasonWrongProfile, words: []string{"talos-1.15"}},
		"a storage that does not answer": {storage: func(s *osprofiletest.Storage) { s.Fail(http.StatusBadGateway) }, reason: v1alpha1.ReasonWaitingForStorage, words: []string{"every minute"}},
		"your own":                       {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: talos-1.15\n" + image)}, archs: []string{"amd64", "arm64"}},
		"your own, which is not there":   {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, reason: v1alpha1.ReasonWrongProfile, words: []string{"MeshiOSProfile mine"}},
		"your own, of another system": {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: " + ofInventory + "\ndisks: lvm-linear\nusers: [ump]\n")}, reason: v1alpha1.ReasonWrongProfile,
			words: []string{"MeshiOSProfile mine is not for Talos"}},
		"your own, which is no profile": {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: talos-1.15\n" + ofInventory + ": 1\n")}, reason: v1alpha1.ReasonWrongProfile,
			words: []string{"MeshiOSProfile mine is not valid", "its condition Valid"}},
		"your own, with a wrong value": {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: talos-1.15\nuserdata: " + ofInventory + "\n")}, reason: v1alpha1.ReasonWrongProfile,
			words: []string{"MeshiOSProfile mine is not valid"}},
		"your own, that Talos cannot have": {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: talos-1.15\n" + image + "users:\n  - {name: " + ofInventory + ", keys: [ump]}\n")}, reason: v1alpha1.ReasonWrongProfile,
			words: []string{"MeshiOSProfile mine is not valid"}},
		"your own, with a layout that is not Talos's": {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: talos-1.15\ndisks: lvm-linear\n")}, reason: v1alpha1.ReasonWrongProfile,
			words: []string{"MeshiOSProfile mine cannot be installed"}},
		"your own, of a version that nobody published": {change: func(mm *v1alpha1.MeshiMachine) { mm.Spec.OSProfile = mine }, objects: []client.Object{own("os: talos-9.99\n" + image)}, reason: v1alpha1.ReasonWrongProfile,
			words: []string{"MeshiOSProfile mine", "ump's storage does not have"}},
		"a version whose images are gone": {storage: func(s *osprofiletest.Storage) {
			s.Remove("/os/talos-1.15/amd64/manifest.json")
			s.Remove("/os/talos-1.15/arm64/manifest.json")
		}, reason: v1alpha1.ReasonWrongProfile, words: []string{"the profile talos-1.15", "ump's storage does not have"}},
		"an installer that does not know Talos": {storage: func(s *osprofiletest.Storage) {
			s.Set("/install/capabilities.json", `{"format": 1, "features": ["exact-disks", "writing-begins", "checked"]}`)
		}, reason: v1alpha1.ReasonWrongProfile, words: []string{"too old", "talos-1.15"}},
	} {
		t.Run(name, func(t *testing.T) {
			files, profiles := storage(t)
			if tc.storage != nil {
				tc.storage(files)
			}
			m, mm := machineOf("first-workers-1", tc.controlPlane)
			if tc.change != nil {
				tc.change(mm)
			}
			objects := slices.Clone(tc.objects)
			switch file := tc.file; file {
			case "-":
			case " ":
				objects = append(objects, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: clusterSpace, Name: secretName}})
			case "":
				objects = append(objects, bootstrapSecret(clusterSpace, secretName, worker))
			default:
				objects = append(objects, bootstrapSecret(clusterSpace, secretName, file))
			}
			scheme, err := newScheme()
			must(t, err)
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
			got, wrong, err := (checker{inventory: c, live: c, namespace: stock, profiles: profiles}).checked(t.Context(), mm, m)
			must(t, err)
			if tc.reason == "" {
				if wrong != nil || got == nil {
					t.Fatalf("refused: %+v", wrong)
				}
				if tc.archs != nil && !slices.Equal(got.archs, tc.archs) {
					t.Errorf("for %v, want %v", got.archs, tc.archs)
				}
				return
			}
			if wrong == nil || got != nil {
				t.Fatal("accepted")
			}
			t.Log(wrong.message)
			if wrong.reason != tc.reason {
				t.Errorf("%s: %s, want %s", wrong.reason, wrong.message, tc.reason)
			}
			for _, word := range tc.words {
				if !strings.Contains(wrong.message, word) {
					t.Errorf("%q does not say %q", wrong.message, word)
				}
			}
			if strings.Contains(wrong.message, installtest.PlantedToken) || strings.Contains(wrong.message, ofInventory) || strings.HasSuffix(wrong.message, ".") {
				t.Errorf("%q", wrong.message)
			}
		})
	}
}

// TestSecretRefused: a Secret that meshi may not read is what the machine waits for, and
// the log has the API server's own words.
func TestSecretRefused(t *testing.T) {
	_, profiles := storage(t)
	m, mm := machineOf("first-workers-1", false)
	scheme, err := newScheme()
	must(t, err)
	c := interceptor.NewClient(fake.NewClientBuilder().WithScheme(scheme).Build(), interceptor.Funcs{
		Get: func(_ context.Context, _ client.WithWatch, key client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
			return apierrors.NewForbidden(corev1.Resource("secrets"), key.Name, errors.New("no role gives it"))
		},
	})
	var log logs
	got, wrong, err := (checker{inventory: c, live: c, namespace: stock, profiles: profiles}).checked(logf.IntoContext(t.Context(), log.logger()), mm, m)
	if err != nil || got != nil || wrong == nil || wrong.reason != v1alpha1.ReasonWaitingForBootstrapData || !strings.Contains(wrong.message, "may not read the Secret "+secretName) {
		t.Errorf("%+v, %v", wrong, err)
	}
	if lines := log.with("no role gives it"); len(lines) != 1 {
		t.Errorf("the log has %q", lines)
	}
}

// TestHostSelector: a selector with several mistakes is told of in the same words each
// time, as a condition that changes is written again and wakes its machine.
func TestHostSelector(t *testing.T) {
	_, profiles := storage(t)
	yes := true
	c := &clusterv1.Cluster{}
	c.Status.Initialization = clusterv1.ClusterInitializationStatus{InfrastructureProvisioned: &yes, ControlPlaneInitialized: &yes}
	m, mm := machineOf("first-workers-1", false)
	mm.Spec.HostSelector.MatchLabels = map[string]string{"role": "control plane", "zone": "fsn 1", "rack": "a b", "row": "7"}
	scheme, err := newScheme()
	must(t, err)
	live := fake.NewClientBuilder().WithScheme(scheme).WithObjects(bootstrapSecret(clusterSpace, secretName, machineConfig(t, "worker"))).Build()
	r := &machineReconciler{checker: checker{inventory: live, live: live, namespace: stock, profiles: profiles}}
	for range 50 {
		why, err := r.waits(t.Context(), mm, m, c)
		must(t, err)
		if why.reason != v1alpha1.ReasonNoHost || !strings.Contains(why.message, "spec.hostSelector is wrong") || !strings.Contains(why.message, "[rack]") {
			t.Fatalf("%+v", why)
		}
	}
}

// TestRefuses: what a system says of single servers, by their architecture and address.
func TestRefuses(t *testing.T) {
	// one that sets up the network itself, for the server of one address
	itself := withLines(machineConfig(t, "worker"), "    network:\n        interfaces:\n            - interface: bond0\n              addresses: [192.0.2.17/26]\n              bond:\n                  interfaces: [eth0, eth1]\n")
	for name, tc := range map[string]struct {
		file   string
		change func(*server, *v1alpha1.MeshiMachine)
		want   refusal
		// storage changes ump's storage after the machine was checked.
		storage func(*osprofiletest.Storage)
	}{
		"any server":      {},
		"its own address": {file: itself},
		"another address": {itself, func(s *server, _ *v1alpha1.MeshiMachine) { s.host.Status.Addresses.IPv4 = "192.0.2.18" }, refusedNetwork, nil},
		"another address, which is right": {itself, func(s *server, mm *v1alpha1.MeshiMachine) {
			s.host.Status.Addresses.IPv4 = "192.0.2.18"
			mm.Spec.NetworkFromConfig = true
		}, fits, nil},
		"a cloud server's address": {itself, func(s *server, _ *v1alpha1.MeshiMachine) {
			s.host.Status.Addresses.IPv4 = "192.0.2.18"
			s.acct.Spec.Type = v1alpha1.ProviderHetznerCloud
		}, fits, nil},
		"arm64":                            {change: func(s *server, _ *v1alpha1.MeshiMachine) { s.host.Status.Provider.Arch = "arm64" }},
		"an architecture nobody says":      {change: func(s *server, _ *v1alpha1.MeshiMachine) { s.host.Status.Provider.Arch = "" }},
		"an architecture without an image": {"", func(s *server, _ *v1alpha1.MeshiMachine) { s.host.Status.Provider.Arch = "riscv64" }, refusedArch, nil},
		"an architecture that a login read": {"", func(s *server, _ *v1alpha1.MeshiMachine) {
			s.host.Status.Hardware = &v1alpha1.HostHardware{Arch: "riscv64"}
		}, refusedArch, nil},
		"an architecture that the storage lacks": {change: func(s *server, _ *v1alpha1.MeshiMachine) { s.host.Status.Provider.Arch = "arm64" }, want: refusedProfile,
			storage: func(s *osprofiletest.Storage) { s.Remove("/os/talos-1.15/arm64/manifest.json") }},
		"a storage that does not answer": {change: func(s *server, _ *v1alpha1.MeshiMachine) { s.host.Status.Provider.Arch = "arm64" }, want: refusedStorage,
			storage: func(s *osprofiletest.Storage) { s.Fail(http.StatusBadGateway) }},
	} {
		t.Run(name, func(t *testing.T) {
			file := tc.file
			if file == "" {
				file = machineConfig(t, "worker")
			}
			files, profiles := storage(t)
			s := freeServer(t, "node-1", "2345678")
			m, mm := machineOf("first-workers-1", false)
			if tc.change != nil {
				tc.change(s, mm)
			}
			scheme, err := newScheme()
			must(t, err)
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(bootstrapSecret(clusterSpace, secretName, file)).Build()
			got, wrong, err := (checker{inventory: c, live: c, namespace: stock, profiles: profiles}).checked(t.Context(), mm, m)
			must(t, err)
			if wrong != nil {
				t.Fatalf("refused: %+v", wrong)
			}
			if tc.storage != nil {
				tc.storage(files)
			}
			if why := got.refuses(t.Context(), s.host, s.acct); why != tc.want {
				t.Errorf("%q, want %q", why, tc.want)
			}
		})
	}
}
