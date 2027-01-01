// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/clusters"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The tests of both sides of a cluster's machine on one server: the controllers for
// clusters (internal/clusters) run as they do in meshi, and the host controller installs
// and erases a server behind a fake provider. The test plays Cluster API and persons, and
// nothing else.

// machinesHost is a host whose server the machines of a cluster take, one after the other.
type machinesHost struct {
	*takenHost
	// api reads and writes the kinds of Cluster API too; space is the listed namespace.
	api   client.Client
	space string
}

// clusterAPIKinds gives the suite's API server the kinds of Cluster API, once.
var clusterAPIKinds = sync.OnceValue(func() error {
	var crds []*apiextensionsv1.CustomResourceDefinition
	for _, name := range []string{"cluster.x-k8s.io_clusters.yaml.gz", "cluster.x-k8s.io_machines.yaml.gz"} {
		f, err := os.Open(filepath.Join("..", "clusters", "testdata", name))
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		unzipped, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.NewYAMLOrJSONDecoder(unzipped, 1<<16).Decode(crd); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		crds = append(crds, crd)
	}
	// What owns Machines: meshi gives no server back where one of these kinds is missing. It
	// asks only whether they are there, and so they have no fields here.
	for _, kind := range []string{"MachineSet", "MachineDeployment"} {
		one, any := strings.ToLower(kind), true
		crds = append(crds, &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: one + "s." + clusterv1.GroupVersion.Group},
			Spec: apiextensionsv1.CustomResourceDefinitionSpec{
				Group: clusterv1.GroupVersion.Group, Scope: apiextensionsv1.NamespaceScoped,
				Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: kind, ListKind: kind + "List", Plural: one + "s", Singular: one},
				Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: clusterv1.GroupVersion.Version, Served: true, Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{Type: "object", XPreserveUnknownFields: &any}}}},
			},
		})
	}
	_, err := envtest.InstallCRDs(suite.env.Config, envtest.CRDInstallOptions{CRDs: crds, MaxTime: time.Minute, PollInterval: 100 * time.Millisecond})
	return err
})

// machinesHost has clusters take the host: with its labels, and with an account of which a
// sync wrote what it can do.
func (s *testSuite) machinesHost(t *testing.T, c *clusterHost) *machinesHost {
	t.Helper()
	ctx := t.Context()
	if err := clusterAPIKinds(); err != nil {
		t.Fatalf("Cluster API's kinds: %v", err)
	}
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, v1alpha1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	d := &machinesHost{takenHost: &takenHost{clusterHost: c}, space: s.namespace(t)}
	var err error
	if d.api, err = client.New(s.env.Config, client.Options{Scheme: scheme}); err != nil {
		t.Fatal(err)
	}
	// a worker's file, and what answers once it runs there
	d.talos, d.config = talosCluster(t, "worker", installtest.TalosConfirmed)
	d.srv.Configure(func(o *installtest.Options) { o.Talos = d.talos })
	d.claimed("")
	s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) {
		h.Labels["role"], h.Labels[v1alpha1.LabelLocation] = "worker", "fsn1"
	})
	survey, ok := hostdisks.Decode(d.kept().Status.Survey)
	if !ok {
		t.Fatal("nobody looked at the disks")
	}
	d.setStatus(func(h *v1alpha1.MeshiHost) { h.Status.Disks = hostdisks.Summary(survey, d.clock.Now()) })
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		acct, err := s.getAccount(d.key.Namespace, "rescue")
		if err != nil {
			return err
		}
		acct.Status.Capabilities = []string{v1alpha1.CapabilityRescue, v1alpha1.CapabilityPower}
		return s.c.Status().Update(ctx, acct)
	})
	if err != nil {
		t.Fatalf("writing the account's status: %v", err)
	}
	d.once()
	if h := d.host(); h.Status.Phase != v1alpha1.HostAvailable {
		t.Fatalf("the host is %s: %s", h.Status.Phase, d.state(h))
	}
	d.startClusters()
	d.startCluster()
	return d
}

// startClusters runs the controllers for clusters until the test ends, with the log and the
// audit log of the host controller, in which the tests look for secrets.
func (d *machinesHost) startClusters() {
	d.t.Helper()
	log, skip := funcr.New(d.logged.add, funcr.Options{Verbosity: 1}), true
	opts := ctrl.Options{
		Scheme: d.s.c.Scheme(), Logger: log, Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0", Controller: config.Controller{SkipNameValidation: &skip},
	}
	opts.Cache.DefaultNamespaces = map[string]cache.Config{d.key.Namespace: {}}
	opts.Client.Cache = &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}
	mgr, err := ctrl.NewManager(d.s.env.Config, opts)
	if err != nil {
		d.t.Fatal(err)
	}
	if err := clusters.Setup(mgr, clusters.Options{
		Namespaces: []string{d.space}, Inventory: d.key.Namespace, Watched: []string{d.key.Namespace},
		Profiles: osprofile.New(osprofile.Options{URL: d.s.storage.URL}), Interval: 50 * time.Millisecond, Now: d.clock.Now, Audit: d.audit, Log: log,
	}); err != nil {
		d.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- mgr.Start(ctx) }()
	d.t.Cleanup(func() {
		stop()
		select {
		case err := <-ended:
			if err != nil {
				d.t.Errorf("the controllers for clusters ended: %v", err)
			}
		case <-time.After(waitTimeout):
			d.t.Error("the controllers for clusters do not end")
		}
	})
}

// startCluster makes a cluster that runs, with the Secret of its workers.
func (d *machinesHost) startCluster() {
	d.t.Helper()
	ctx, yes := d.t.Context(), true
	c := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: d.space, Name: "first"}}
	c.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{APIGroup: v1alpha1.GroupVersion.Group, Kind: "MeshiCluster", Name: "first"}
	d.must(d.api.Create(ctx, c))
	c.Status.Initialization = clusterv1.ClusterInitializationStatus{InfrastructureProvisioned: &yes, ControlPlaneInitialized: &yes}
	d.must(d.api.Status().Update(ctx, c))
	mc := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: d.space, Name: "first", Labels: map[string]string{clusterv1.ClusterNameLabel: "first"},
		OwnerReferences: []metav1.OwnerReference{{APIVersion: clusterv1.GroupVersion.String(), Kind: "Cluster", Name: "first", UID: c.UID}}}}
	mc.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: "first.example.com", Port: 6443}
	d.must(d.api.Create(ctx, mc))
	d.must(d.api.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: d.space, Name: "worker-bootstrap"}, Type: "cluster.x-k8s.io/secret", Data: map[string][]byte{"value": []byte(d.config)}}))
}

func (d *machinesHost) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

// machine is one of the cluster, with the object that Cluster API has of it.
type machine struct {
	m  *clusterv1.Machine
	mm *v1alpha1.MeshiMachine
}

// worker makes one, as Cluster API does.
func (d *machinesHost) worker(name string) *machine {
	d.t.Helper()
	ctx, secret := d.t.Context(), "worker-bootstrap"
	labels := map[string]string{clusterv1.ClusterNameLabel: "first"}
	m := &clusterv1.Machine{ObjectMeta: metav1.ObjectMeta{Namespace: d.space, Name: name, Labels: labels, Finalizers: []string{clusterv1.MachineFinalizer}}}
	m.Spec.ClusterName, m.Spec.Bootstrap.DataSecretName = "first", &secret
	m.Spec.InfrastructureRef = clusterv1.ContractVersionedObjectReference{APIGroup: v1alpha1.GroupVersion.Group, Kind: "MeshiMachine", Name: name}
	d.must(d.api.Create(ctx, m))
	mm := &v1alpha1.MeshiMachine{ObjectMeta: metav1.ObjectMeta{Namespace: d.space, Name: name, Labels: labels,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: clusterv1.GroupVersion.String(), Kind: "Machine", Name: name, UID: m.UID}}}}
	mm.Spec.HostSelector = metav1.LabelSelector{MatchLabels: map[string]string{"role": "worker"}}
	mm.Spec.OSProfile = v1alpha1.MachineOSProfile{Name: talosProfile, Source: v1alpha1.ProfilePublished}
	d.must(d.api.Create(ctx, mm))
	return &machine{m: m, mm: mm}
}

// goes does what Cluster API does with a Machine that somebody deletes, once its node is
// drained.
func (d *machinesHost) goes(w *machine) {
	d.t.Helper()
	ctx := d.t.Context()
	d.must(d.api.Delete(ctx, w.m))
	d.must(d.api.Delete(ctx, w.mm))
	d.must(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := d.api.Get(ctx, client.ObjectKeyFromObject(w.m), w.m); err != nil {
			return err
		}
		meta.SetStatusCondition(&w.m.Status.Conditions, metav1.Condition{Type: clusterv1.MachineDeletingCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason})
		return d.api.Status().Update(ctx, w.m)
	}))
}

// there reads a machine again; false where it is gone.
func (d *machinesHost) there(w *machine) bool {
	d.t.Helper()
	err := d.api.Get(d.t.Context(), client.ObjectKeyFromObject(w.mm), w.mm)
	d.must(client.IgnoreNotFound(err))
	return err == nil
}

// look has the host controller look at the host once. Another controller writes to the same
// host here: where it was faster, the host controller looks again.
func (d *machinesHost) look() ctrl.Result {
	d.t.Helper()
	d.awaitBoot()
	stopping := d.srv.System() == installtest.SystemStopping
	res, err := d.r.Reconcile(logf.IntoContext(context.Background(), d.log), ctrl.Request{NamespacedName: d.key})
	if err != nil && !apierrors.IsConflict(err) {
		d.t.Fatalf("reconcile: %v", err)
	}
	if stopping {
		d.awaitShutdown()
	}
	return res
}

// until has both sides go on until there says "". The time goes on by what the host's side
// waits for; where it has nothing to do, by a few seconds, as the machine's side may wait.
func (d *machinesHost) until(what string, there func(*v1alpha1.MeshiHost) string) *v1alpha1.MeshiHost {
	d.t.Helper()
	last, looks := "", 0
	for end := time.Now().Add(2 * waitTimeout); time.Now().Before(end); looks++ {
		h := d.host()
		if last = there(h); last == "" {
			return h
		}
		d.awaitFile(h)
		busy := v1alpha1.OperationActive(h) || h.Spec.GiveBack != nil || h.Annotations[v1alpha1.AnnotationOperation] != ""
		res := d.look()
		if !busy {
			time.Sleep(20 * time.Millisecond) // (the other side goes by the real time)
			d.clock.Add(10 * time.Second)
			continue
		}
		d.clock.Add(res.RequeueAfter)
		if op := h.Status.LastOperation; looks > 10 && op != nil && op.Step == v1alpha1.StepEnterRescue && op.Cleanup == nil && !isFinal(op.State) && res.RequeueAfter == rescueLook {
			d.clock.Add(time.Minute)
		}
	}
	d.t.Fatalf("both sides did not get to %s: %s\n%s\n%s", what, last, d.state(d.host()), d.logged)
	return nil
}

// awaitFile waits until the machine whose request the host controller sees next has stored
// its file too. Between the two are milliseconds, and in the test's time a minute may go by.
func (d *machinesHost) awaitFile(h *v1alpha1.MeshiHost) {
	d.t.Helper()
	req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
	if err != nil || h.Spec.GiveBack != nil || h.Status.LastOperation != nil && h.Status.LastOperation.ID == req.ID {
		return
	}
	eventually(d.t, "the file of "+req.ID, func() error {
		if sec := d.secret(); sec == nil || string(sec.Data[v1alpha1.InstallSecretOperation]) != req.ID {
			return fmt.Errorf("it is not there")
		}
		return nil
	})
}

// attempt is the ID of a machine's n-th install.
func (w *machine) attempt(n int) string { return fmt.Sprintf("machine-%s-%d", w.mm.UID, n) }

// ended has both sides go on until an install of a machine ended.
func (d *machinesHost) ended(id string) *v1alpha1.MeshiHost {
	d.t.Helper()
	return d.until("the end of "+id, func(h *v1alpha1.MeshiHost) string {
		if op := h.Status.LastOperation; op == nil || op.ID != id || !isFinal(op.State) {
			return "it goes on"
		}
		return ""
	})
}

// says waits until a condition of a machine says something, without the time going on.
func (d *machinesHost) says(w *machine, kind string, status metav1.ConditionStatus, reason, text string) {
	d.t.Helper()
	eventually(d.t, kind+" of "+w.mm.Name, func() error {
		if !d.there(w) {
			return fmt.Errorf("it is gone")
		}
		if c := meta.FindStatusCondition(w.mm.Status.Conditions, kind); c == nil || c.Status != status || c.Reason != reason || !strings.Contains(c.Message, text) {
			return fmt.Errorf("it is %+v", c)
		}
		return nil
	})
}

// runs has both sides go on until a machine runs, and checks what both say then: id is the
// install that went through.
func (d *machinesHost) runs(w *machine, id string) {
	d.t.Helper()
	h := d.until(w.mm.Name+" runs", func(*v1alpha1.MeshiHost) string {
		if d.there(w); !meta.IsStatusConditionTrue(w.mm.Status.Conditions, v1alpha1.ConditionReady) {
			return fmt.Sprintf("%+v", w.mm.Status)
		}
		return ""
	})
	providerID := v1alpha1.ProviderID(d.typ, h.Spec.ServerID)
	if st := w.mm.Status; !v1alpha1.Provisioned(w.mm) || w.mm.Spec.ProviderID != providerID || st.FailureDomain != "fsn1" || st.HostRef == nil || st.HostRef.Name != h.Name || st.Install == nil || st.Install.OperationID != id ||
		!slices.Equal(st.Addresses, []v1alpha1.MachineAddress{{Type: "ExternalIP", Address: d.address}}) {
		d.t.Errorf("Cluster API is told %q, %+v", w.mm.Spec.ProviderID, st)
	}
	if op := h.Status.LastOperation; op.ID != id || op.State != v1alpha1.OperationSucceeded || op.Message != "Talos (v1.15.0) is installed as "+w.mm.Name || op.RequestedBy != "machine:"+d.space+"/"+w.mm.Name {
		d.t.Errorf("%s, asked for by %s, ended %s: %s; want %s", op.ID, op.RequestedBy, op.State, op.Message, id)
	}
	if c := h.Spec.ConsumerRef; c == nil || c.UID != w.mm.UID || h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostClaimed || !controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) {
		d.t.Errorf("claim %+v, hold %+v, %s, %q", c, h.Spec.Hold, h.Status.Phase, h.Finalizers)
	}
	if took := d.kept().Status.Claimed; took == nil || took.OperationID != id || took.Consumer.UID != w.mm.UID || len(took.Tables) == 0 {
		d.t.Errorf("what the cluster took is %+v", took)
	}
	d.expectServer(installtest.SystemInstalled)
	if spec := string(d.srv.Spec()); !strings.Contains(spec, "talos") {
		d.t.Errorf("the installer got %s", spec)
	}
	d.expectSecret("")
	d.expectNowhere()
	d.quiet(w)
}

// quiet checks that a machine's object has nothing of its file.
func (d *machinesHost) quiet(w *machine) {
	d.t.Helper()
	raw, err := json.Marshal(w.mm)
	d.must(err)
	if strings.Contains(string(raw), installtest.PlantedToken) {
		d.t.Errorf("a secret is in %s", raw)
	}
}

// back has both sides go on until a machine is gone and its host free, which erased its
// disks or had nothing to erase.
func (d *machinesHost) back(w *machine, erased bool, says string) {
	d.t.Helper()
	erases := d.srv.Count("erase")
	if erased {
		erases++
	}
	d.goes(w)
	h := d.until("the end of "+w.mm.Name, func(h *v1alpha1.MeshiHost) string {
		switch {
		case !isGiven(h) || h.Status.GiveBack.Consumer.UID != w.mm.UID:
			return fmt.Sprintf("status.giveBack %+v", h.Status.GiveBack)
		case d.there(w):
			return fmt.Sprintf("the machine says %+v", w.mm.Status.Conditions)
		case h.Status.Phase != v1alpha1.HostAvailable:
			return "the host is " + string(h.Status.Phase)
		}
		return ""
	})
	if h.Spec.ConsumerRef != nil || h.Spec.GiveBack != nil || h.Spec.Hold != nil || controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) {
		d.t.Errorf("of the claim is left: %+v, %+v, %+v, %q", h.Spec.ConsumerRef, h.Spec.GiveBack, h.Spec.Hold, h.Finalizers)
	}
	if got := h.Status.GiveBack.Message; !strings.Contains(got, says) {
		d.t.Errorf("the give-back ended: %s; want in it: %s", got, says)
	}
	if got := d.srv.Count("erase"); got != erases {
		d.t.Errorf("the disks were erased %d times, want %d", got, erases)
	}
	for _, disk := range d.srv.Disks().Disks {
		if disk.Word != umpdisks.Blank {
			d.t.Errorf("disk %s is %s", disk.Name, disk.Word)
		}
	}
	if c := v1alpha1.DisksFreeCondition(h); c == nil || c.Status != metav1.ConditionTrue {
		d.t.Errorf("the condition DisksFree is %+v", c)
	}
	d.expectUnsaid()
	d.letsGo(w)
}

// letsGo has Cluster API let the Machine go whose MeshiMachine is gone.
func (d *machinesHost) letsGo(w *machine) {
	d.t.Helper()
	before := w.m.DeepCopy()
	w.m.Finalizers = nil
	d.must(client.IgnoreNotFound(d.api.Patch(d.t.Context(), w.m, client.MergeFrom(before))))
}

// TestClusterMachines takes one server through the hands of several machines, with nothing
// played but the provider, the server and Cluster API: a machine claims it and has Talos
// installed, also where the first attempt fails before the installer starts, while it
// writes, or where somebody cancels it; the machine goes, and the disks are erased; and the
// next one takes the same server.
func TestClusterMachines(t *testing.T) {
	s := needSuite(t)
	testenv.KubernetesOnly(t, "a meshi with a database has no clusters")
	const wrote, nothing = "its disks were erased, and read back empty", "nothing was written to the disks for it"
	for _, typ := range bothTypes {
		t.Run("cancelled before the installer, "+string(typ), func(t *testing.T) {
			t.Parallel()
			c, _ := s.clusterHost(t, rescueSetup{typ: typ, machine: looksAtDisks(nil)}, nil)
			d := s.machinesHost(t, c)
			w := d.worker("worker-1")
			d.until("the decision of the install", func(h *v1alpha1.MeshiHost) string {
				if op := h.Status.LastOperation; op == nil || op.Step != v1alpha1.StepTakeDecision {
					return fmt.Sprintf("%+v", op)
				}
				return ""
			})
			d.withdraw()
			d.says(w, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "is at the step")
			d.ended(w.attempt(1))
			d.says(w, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "install 1 of 3 on the host "+d.key.Name+" failed")
			if v1alpha1.Provisioned(w.mm) || w.mm.Spec.ProviderID != "" {
				t.Errorf("Cluster API is told %q, %+v", w.mm.Spec.ProviderID, w.mm.Status)
			}
			d.back(w, false, nothing)
			for _, name := range []string{"worker-2", "worker-3"} {
				w := d.worker(name)
				d.runs(w, w.attempt(1))
				d.back(w, true, wrote)
			}
			if n := len(d.audit.Named(audit.HostClaimed)); n != 3 {
				t.Errorf("the audit log has %d claims", n)
			}
		})
	}
	for name, fails := range map[string]func(*installtest.Options){
		"before the installer starts": func(o *installtest.Options) { o.NoWord = true },
		"as the installer refuses":    func(o *installtest.Options) { o.Install = installtest.Refuse },
		"while the installer writes":  func(o *installtest.Options) { o.Install = installtest.Fail },
	} {
		t.Run("the first attempt fails "+name, func(t *testing.T) {
			t.Parallel()
			c, _ := s.ruledHost(t, robotType)
			d := s.machinesHost(t, c)
			d.srv.Configure(fails)
			w := d.worker("worker-1")
			h := d.ended(w.attempt(1))
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed {
				t.Fatalf("the first attempt ended %s: %s", op.State, op.Message)
			}
			d.says(w, v1alpha1.ConditionInstalled, metav1.ConditionFalse, v1alpha1.ReasonInstalling, "install 1 of 3 on the host "+d.key.Name+" failed")
			d.srv.Configure(func(o *installtest.Options) { o.NoWord, o.Install = false, installtest.Succeed })
			d.runs(w, w.attempt(2))
			d.back(w, true, wrote)
			w = d.worker("worker-2")
			d.runs(w, w.attempt(1))
		})
	}
}

// TestNameOfAMachineThatWent: a new machine has the name of one that is gone, and whose
// server is still being given back. It does not take that server for its own, and waits
// until the give-back has ended, whatever becomes of the server.
func TestNameOfAMachineThatWent(t *testing.T) {
	s := needSuite(t)
	testenv.KubernetesOnly(t, "a meshi with a database has no clusters")
	for name, tc := range map[string]struct {
		disks   v1alpha1.DisksOnReturn
		missing bool
	}{
		"its disks are erased":                   {disks: v1alpha1.DisksErase},
		"its disks stay as they are":             {disks: v1alpha1.DisksKeep},
		"the provider does not list it any more": {disks: v1alpha1.DisksErase, missing: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _ := s.clusterHost(t, rescueSetup{typ: robotType, machine: looksAtDisks(nil)}, nil)
			d := s.machinesHost(t, c)
			w := d.worker("worker-1")
			d.runs(w, w.attempt(1))
			before := w.mm.DeepCopy()
			w.mm.Spec.DisksOnReturn = tc.disks
			d.must(d.api.Patch(t.Context(), w.mm, client.MergeFrom(before)))
			if tc.missing {
				d.isListed(false)
			}
			d.goes(w)
			d.until("the stop of the server", func(h *v1alpha1.MeshiHost) string {
				if st := h.Status.GiveBack; st == nil || st.StoppedAt == nil {
					return fmt.Sprintf("status.giveBack %+v", st)
				}
				return ""
			})
			eventually(t, "the end of the first machine", func() error {
				if d.there(w) {
					return fmt.Errorf("it is there")
				}
				return nil
			})
			d.letsGo(w)
			if h := d.host(); h.Spec.ConsumerRef == nil || h.Spec.GiveBack == nil {
				t.Fatalf("the give-back has ended already: %+v", h.Status.GiveBack)
			}

			next := d.worker("worker-1")
			d.says(next, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, "the host "+d.key.Name+" was the one of an earlier machine of this name, and is being given back")
			looks := 0
			h := d.until("the end of the give-back", func(h *v1alpha1.MeshiHost) string {
				if d.there(next); next.mm.Status.HostRef != nil && !isGiven(h) || v1alpha1.Provisioned(next.mm) {
					t.Fatalf("the new machine has the server of the one that went: %q, %+v", next.mm.Spec.ProviderID, next.mm.Status)
				}
				if looks++; isGiven(h) || tc.missing && looks > 50 {
					return ""
				}
				return fmt.Sprintf("status.giveBack %+v", h.Status.GiveBack)
			})
			switch {
			case tc.missing:
				if isGiven(h) {
					t.Fatalf("a server that nobody can reach went back: %+v", h.Status.GiveBack)
				}
				d.says(next, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonEarlierMachine, "To give up on the server")
				s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.GiveBack.GiveUp = true })
				d.until("the end of the give-back", func(h *v1alpha1.MeshiHost) string {
					if !isGiven(h) {
						return fmt.Sprintf("status.giveBack %+v", h.Status.GiveBack)
					}
					return ""
				})
				d.says(next, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNoHost, "1 host has these labels")
			case tc.disks == v1alpha1.DisksKeep:
				d.says(next, v1alpha1.ConditionHostClaimed, metav1.ConditionFalse, v1alpha1.ReasonNoHost, "1 held")
			default:
				d.runs(next, next.attempt(1))
			}
		})
	}
}

// TestClaimedHostMadeAnew: a server that came new to its account, and that the account's rule
// freed, runs a machine of a cluster. Somebody deletes its host and tears the finalizer off,
// and the next sync makes the host anew, with nothing of the claim. The rule for new servers
// takes it for none of them: the server is not restarted, not moved into the rescue system,
// nothing decides to erase it, and it is not in the pool. That holds whatever its system
// shows, also where that is as new as a new server's.
func TestClaimedHostMadeAnew(t *testing.T) {
	t.Parallel()
	for name, letsIn := range map[string]bool{"a system without SSH": false, "a system that looks new": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newArrivals(t)
			closed := false
			a := g.arrives(comes, func(a *arrival, _ *installtest.Options) {
				a.dials = func(port string) error {
					if closed {
						return syscall.ECONNREFUSED
					}
					return nil
				}
			})
			g.sync()
			g.quiets(comes)
			g.expectWaits(comes, v1alpha1.DisksFreePolicy)

			// what a machine and its install leave
			g.changeHost(comes, func(h *v1alpha1.MeshiHost) {
				h.Spec.ConsumerRef = &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: "clusters", Name: "worker-1", UID: "4f1c2d3e"}
				controllerutil.AddFinalizer(h, v1alpha1.FinalizerClaimed)
			})
			g.once(comes)
			a.srv.Reset()
			expectOwnSystem(t, a)
			closed = !letsIn
			at := metav1.NewTime(g.clock.Now())
			g.setHost(comes, func(h *v1alpha1.MeshiHost) {
				h.Status.Waiting = nil
				h.Status.Installs = []v1alpha1.HostInstall{{OperationID: takenID, Profile: talosProfile, State: v1alpha1.InstallSucceeded, By: byMachine, System: "Talos (v1.15.0)", StartedAt: &at, FinishedAt: &at}}
				h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Gate: true}
			})
			g.after(time.Hour).sync()
			g.quiets(comes)
			if h := g.host(comes); h.Status.Phase != v1alpha1.HostClaimed {
				t.Fatalf("before: %s, %+v", h.Status.Phase, h.Status.LastOperation)
			}
			before := a.srv.Effects()

			g.delete(comes)
			g.changeHost(comes, func(h *v1alpha1.MeshiHost) { h.Finalizers = nil })
			key := types.NamespacedName{Namespace: gateNamespace, Name: cloudHost(comes)}
			kept := &v1alpha1.MeshiHostDisks{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
			if err := client.IgnoreNotFound(g.c.Delete(t.Context(), kept)); err != nil {
				t.Fatal(err)
			}
			if err := g.c.Get(t.Context(), key, &v1alpha1.MeshiHost{}); !apierrors.IsNotFound(err) {
				t.Fatalf("the host is still there: %v", err)
			}
			g.after(time.Minute).sync()
			h := g.quiets(comes)
			if !v1alpha1.WasThereBefore(h) || v1alpha1.CameNew(h) || v1alpha1.MoveAsked(h) != nil || len(ownMoves(h)) > 0 {
				t.Errorf("the host made anew: %+v, a move %+v", h.Status.Acquisition, v1alpha1.MoveAsked(h))
			}
			if h.Status.Phase == v1alpha1.HostAvailable || v1alpha1.WaitsInRescue(h) || h.Spec.ConsumerRef != nil {
				t.Errorf("it is %s, claimed: %+v, and waits: %+v", h.Status.Phase, h.Spec.ConsumerRef, h.Status.Waiting)
			}
			if dec := g.decision(comes); dec != nil {
				t.Errorf("somebody decided about its disks: %+v", dec)
			}
			if c := v1alpha1.DisksFreeCondition(h); c != nil && c.Status == metav1.ConditionTrue {
				t.Errorf("its disks are free: %+v", c)
			}
			if effects := a.srv.Effects(); !slices.Equal(effects, before) || a.srv.Armed() {
				t.Errorf("the server saw %q since, its rescue system armed: %t", effects[len(before):], a.srv.Armed())
			}
		})
	}
}
