// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/disks"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// TestOnlyFreeHosts: a MeshiMachine alone, whatever somebody writes into it, never gets a
// host that is not free: not with the provider ID of its server, not with a status that
// says that it runs there, and not by being deleted.
func TestOnlyFreeHosts(t *testing.T) {
	_, profiles := storage(t)
	now := metav1.NewTime(lookedAt)
	erase := disks.Wish{Way: disks.WayErase}
	other := &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: "clusters-other", Name: "other-1", UID: "3f2504e0-4f89-41d3-9a0c-0305e82c3301"}
	hosts := map[string]func(*testing.T, *server){
		"claimed": func(_ *testing.T, s *server) {
			s.host.Spec.ConsumerRef, s.host.Finalizers = other, []string{v1alpha1.FinalizerClaimed}
		},
		"held":                                func(_ *testing.T, s *server) { s.host.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse} },
		"in maintenance":                      func(_ *testing.T, s *server) { s.host.Spec.Maintenance = true },
		"archived":                            func(_ *testing.T, s *server) { s.host.Spec.Archive = &v1alpha1.HostArchive{ArchivedAt: now} },
		"with data that nobody decided about": func(t *testing.T, s *server) { s.look(t, disk("sda", disks.DiskSSD, disks.HasData)) },
		"with data that a person wants for an install of their own": func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.HasData))
			s.decide(t, v1alpha1.DecisionByPerson, false, erase)
		},
		"with data on a volume of the provider": func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.Blank), disk("sdb", disks.DiskVolume, disks.HasData))
		},
		"whose volume a decision erases": func(t *testing.T, s *server) {
			s.look(t, disk("sda", disks.DiskSSD, disks.HasData), disk("sdb", disks.DiskVolume, disks.HasData))
			s.decide(t, v1alpha1.DecisionByPerson, true, disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{{Key: diskKey("sda"), Use: disks.UseSystem}, {Key: diskKey("sdb"), Use: disks.UseErase}}})
		},
		"with a twin": func(_ *testing.T, s *server) {
			s.others = []v1alpha1.MeshiHost{{ObjectMeta: metav1.ObjectMeta{Name: "twin"}, Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "robot-two"}, ServerID: "2345678"}}}
		},
		"busy": func(_ *testing.T, s *server) {
			s.host.Status.LastOperation = &v1alpha1.OperationStatus{ID: "a", Action: v1alpha1.ActionInspect, State: v1alpha1.OperationRunning, Step: "login"}
		},
	}
	// what somebody who may write MeshiMachines may try; the API takes no status of them
	tries := map[string]func(*v1alpha1.MeshiMachine){
		"":                                     func(*v1alpha1.MeshiMachine) {},
		", and a machine with its provider ID": func(mm *v1alpha1.MeshiMachine) { mm.Spec.ProviderID = "meshi://hetzner-robot/2345678" },
		", and a machine that says all that meshi writes": func(mm *v1alpha1.MeshiMachine) {
			mm.Spec.ProviderID = "meshi://hetzner-robot/2345678"
			mm.Finalizers, mm.Annotations = []string{v1alpha1.FinalizerMachine}, map[string]string{annotationBlockMove: "true"}
			mm.Status = v1alpha1.MeshiMachineStatus{Initialization: &v1alpha1.MachineInitialization{Provisioned: true}, HostRef: &v1alpha1.MachineHostRef{Namespace: stock, Name: "node-1"}}
		},
	}
	for what, change := range hosts {
		for with, try := range tries {
			t.Run(what+with, func(t *testing.T) {
				t.Parallel()
				b := newBench(t, profiles)
				b.side.holds = true
				s := freeServer(t, "node-1", "2345678")
				change(t, s)
				s.host.Status.Phase = v1alpha1.ComputePhase(s.host)
				b.add(t, s)
				for _, o := range s.others {
					o.Namespace = b.stock
					must(t, b.admin.Create(t.Context(), &o))
					t.Cleanup(func() { must(t, b.admin.Delete(context.Background(), &o)) }) // (a meshi that sees every namespace would find it in a later test)
				}
				m, mm := b.worker(t, "first-workers-1", func(_ *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
					try(mm)
					if ref := mm.Status.HostRef; ref != nil {
						ref.Namespace = b.stock
					}
				})
				before := b.host(t, "node-1")
				b.calm(t, func() string { return "" })
				b.goes(t, m, mm)
				b.calm(t, func() string { return "" })
				if h := b.host(t, "node-1"); h.ResourceVersion != before.ResourceVersion {
					t.Errorf("the host was written: %+v, and before %+v", h, before)
				}
				if gone := !b.now(t, mm); gone != (mm.Spec.ProviderID == "") {
					t.Errorf("the machine is gone: %v, %+v", gone, mm)
				}
			})
		}
	}
}

// TestWhoWritesTheClaim: one function of meshi claims a host, and nothing else writes
// spec.consumerRef but the host's side, which takes it away in one place.
func TestWhoWritesTheClaim(t *testing.T) {
	found := map[string]int{}
	root := filepath.Join("..", "..")
	for _, dir := range []string{"api", "cmd", "internal"} {
		must(t, filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasPrefix(d.Name(), "zz_generated") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				f, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				ast.Inspect(f, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.AssignStmt:
						for _, left := range n.Lhs {
							if sel, ok := left.(*ast.SelectorExpr); ok && sel.Sel.Name == "ConsumerRef" {
								found[filepath.Base(path)+" "+f.Name.Name]++
							}
						}
					case *ast.KeyValueExpr:
						if key, ok := n.Key.(*ast.Ident); ok && key.Name == "ConsumerRef" {
							found[filepath.Base(path)+" "+f.Name.Name]++
						}
					}
					return true
				})
			}
			return nil
		}))
	}
	// (requester makes a host only to have the name of a machine from it)
	want := []string{"claim.go requester", "claim.go write", "give_back.go endClaim"}
	if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, want) {
		t.Errorf("spec.consumerRef is written in %q, want %q", got, want)
	}
}

// TestWrote: what the error of a write means. A CRD that is older than meshi is named, so
// that a person knows what to do.
func TestWrote(t *testing.T) {
	gvr := v1alpha1.GroupVersion.WithResource("meshimachines").GroupResource()
	if err := wrote(apierrors.NewConflict(gvr, "a", errors.New("changed")), "writing", "meshimachines"); !errors.Is(err, errFaster) {
		t.Errorf("a conflict: %v", err)
	}
	if err := wrote(apierrors.NewNotFound(gvr, "a"), "writing", "meshimachines"); !errors.Is(err, errFaster) {
		t.Errorf("an object that is gone: %v", err)
	}
	old := apierrors.NewBadRequest(`MeshiMachine in version "v1alpha1" cannot be handled as a MeshiMachine: strict decoding error: unknown field "status.hostRef"`)
	if err := wrote(old, "writing the status", "meshimachines"); err == nil || err.Error() != "writing the status: the CRD meshimachines.infrastructure.cluster.x-k8s.io in the cluster is older than meshi: upgrade meshi's CRDs (docs/install.md)" {
		t.Errorf("an old CRD: %v", err)
	}
}

// TestOldCRD: where the CRD is older than meshi and does not know a field, nothing is asked
// of a host, and the error says what to do. The API server would drop the field without a
// word, and the next look would begin from nothing.
func TestOldCRD(t *testing.T) {
	needAPIServer(t)
	s, err := startAPIServer(clusterAPIFiles)
	must(t, err)
	t.Cleanup(func() { _ = s.env.Stop() })
	crd := &apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "meshimachines.infrastructure.cluster.x-k8s.io"}}
	change(t, s, crd, func(crd *apiextensionsv1.CustomResourceDefinition) {
		status := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"]
		delete(status.Properties, "hostRef")
		crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["status"] = status
	})
	_, profiles := storage(t)
	b := newBenchOn(t, s, profiles)
	b.add(t, freeServer(t, "node-1", "2345678"))
	_, mm := b.worker(t, "first-workers-1", nil)
	eventually(t, func() string { // (the API server takes a moment for the new schema)
		_, err := b.r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(mm)})
		if err == nil || !strings.Contains(err.Error(), "is older than meshi: upgrade meshi's CRDs") {
			return fmt.Sprintf("the look ended with %v", err)
		}
		return ""
	})
	if h := b.host(t, "node-1"); h.Annotations[v1alpha1.AnnotationOperation] != "" || h.Status.LastOperation != nil {
		t.Errorf("something was asked of the host: %+v", h)
	}
}
