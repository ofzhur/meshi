// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"fmt"
	"hash/crc32"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-logr/logr/testr"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
)

// The inventory of the tests.
const (
	stock   = "inventory"
	account = "robot-main"
)

// lookedAt is when meshi looked at the disks of the tests' servers.
var lookedAt = time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// server is a host with everything around it that a machine asks about.
type server struct {
	host *v1alpha1.MeshiHost
	acct *v1alpha1.MeshiAccount
	// kept is what meshi keeps of the disks: nil for a server that nobody looked at.
	kept *v1alpha1.MeshiHostDisks
	// others are further objects of the inventory.
	others []v1alpha1.MeshiHost
}

// freeServer is one that fits every machine: with empty disks, waiting in the rescue
// system.
func freeServer(t testing.TB, name, id string) *server {
	t.Helper()
	at := metav1.NewTime(lookedAt)
	s := &server{
		host: &v1alpha1.MeshiHost{
			ObjectMeta: metav1.ObjectMeta{Namespace: stock, Name: name, Labels: map[string]string{"role": "worker", v1alpha1.LabelLocation: "fsn1"}},
			Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: account}, ServerID: id},
			Status: v1alpha1.MeshiHostStatus{
				Phase: v1alpha1.HostAvailable, DetailsUpdated: &at,
				Provider:  v1alpha1.ProviderInfo{Type: v1alpha1.ProviderHetznerRobot, Arch: "amd64"},
				Addresses: v1alpha1.HostAddresses{IPv4: "192.0.2.17"},
				Waiting:   &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Since: at},
				Conditions: []metav1.Condition{
					{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: "Listed", LastTransitionTime: at},
				},
			},
		},
		acct: &v1alpha1.MeshiAccount{
			ObjectMeta: metav1.ObjectMeta{Namespace: stock, Name: account},
			Spec: v1alpha1.MeshiAccountSpec{
				Type:       v1alpha1.ProviderHetznerRobot,
				Inspection: &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: account + "-ssh"}},
			},
			Status: v1alpha1.MeshiAccountStatus{Capabilities: []string{v1alpha1.CapabilityRescue, v1alpha1.CapabilityPower}},
		},
	}
	s.look(t, disk("nvme0n1", disks.DiskNVMe, disks.Blank))
	return s
}

// disk is one of a look, with this word for what is on it.
func disk(name, kind, word string) disks.Disk {
	return disks.Disk{Key: diskKey(name), Name: name, Kind: kind, Size: 512 << 30, Word: word, IDs: []disks.Identity{{Kind: disks.IDSerialUdev, Value: "SERIAL-" + name}}}
}

// diskKey is the key of a disk in a look, in ump's form.
func diskKey(name string) string { return fmt.Sprintf("d%010x", crc32.ChecksumIEEE([]byte(name))) }

// survey is a look at a server with these disks, as root from the rescue system.
func survey(all ...disks.Disk) *disks.Survey {
	s := &disks.Survey{Format: disks.Format, From: "rescue", Root: true, Disks: all}
	for i, d := range all {
		if d.Word != disks.Blank {
			s.Things = append(s.Things, disks.Thing{Key: "t" + d.Name, On: []string{d.Key}, Kind: disks.KindWholeDisk, Name: d.Name, Holds: "ext4", Role: disks.RoleData, Size: 1 << 30, Used: 40 << 20,
				Contents: []disks.Identity{{Kind: disks.IDFS, Value: "3f2504e0-4f89-41d3-9a0c-0305e82c330" + string(rune('0'+i))}}})
		}
	}
	return s
}

// look has meshi keep a look at the server's disks.
func (s *server) look(t testing.TB, all ...disks.Disk) {
	t.Helper()
	made := survey(all...)
	kept, err := hostdisks.Encode(made, lookedAt, "")
	must(t, err)
	s.kept = &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: s.host.Namespace, Name: s.host.Name}, Status: v1alpha1.MeshiHostDisksStatus{Survey: kept}}
	s.host.Status.Disks = hostdisks.Summary(made, lookedAt)
}

// decide has somebody decide about the disks: a person, or the account's rule.
func (s *server) decide(t testing.TB, by v1alpha1.DecisionSource, free bool, w disks.Wish) {
	t.Helper()
	made, ok := hostdisks.Decode(s.kept.Status.Survey)
	if !ok || w.Allow != "" {
		made = nil
	}
	d, plan := hostdisks.Make(made, w, disks.Machine{})
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	text, err := hostdisks.Text(d)
	must(t, err)
	at := lookedAt.Add(time.Minute)
	s.kept.Spec.Decision = &v1alpha1.DiskDecision{Text: text, Hash: d.Hash(), Free: free, Source: by, By: "user:anna", At: metav1.NewTime(at), Expires: hostdisks.Expires(d, at)}
	if made != nil {
		s.kept.Spec.Decision.Survey = made.Hash()
	}
}

// storage is a fake of ump's storage, and the cache that reads it.
func storage(t *testing.T) (*osprofiletest.Storage, *osprofile.Cache) {
	t.Helper()
	files := osprofiletest.New()
	srv := httptest.NewServer(files)
	t.Cleanup(srv.Close)
	return files, osprofile.New(osprofile.Options{URL: srv.URL, Log: testr.New(t), RetryInterval: 100 * time.Millisecond})
}

// machineConfig is a machine configuration of Talos, for a controlplane or a worker, with
// installtest.PlantedToken in it.
func machineConfig(t testing.TB, machine string) string {
	t.Helper()
	talos, err := installtest.NewTalos(machine)
	must(t, err)
	file, err := talos.MachineConfig()
	must(t, err)
	return string(file)
}

// bootstrapSecret is the Secret that a bootstrap provider makes.
func bootstrapSecret(ns, name, value string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Type: "cluster.x-k8s.io/secret", Data: map[string][]byte{bootstrapValue: []byte(value)}}
}
