// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// bench is a meshi that looks at its machines when a test says so, one look after the
// other, with a clock and a host controller of its own. So a test knows what there is
// between two writes, and may have any one of them go wrong.
type bench struct {
	*running
	// meshi reads past the caches and writes, and asks is how it learns which kinds there are,
	// with the rights of meshi and no others.
	meshi    client.WithWatch
	asks     *discovery.DiscoveryClient
	side     *hostSide
	profiles *osprofile.Cache
	// r is the process that runs, and first the cluster of its machines.
	r     *machineReconciler
	first *clusterv1.Cluster

	// writes are those of all processes so far. cut is what goes wrong with one of them;
	// nil for nothing.
	writes []string
	cut    *cut
	// stopped says that the process ended in the middle of a look.
	stopped bool
	// cached is what the caches have, for as many looks as stale says; nil for what is
	// there. lags has them always be one look behind.
	cached client.Reader
	stale  int
	lags   bool
	// twoNamed says that a test has two hosts name one machine.
	twoNamed bool
	// sees changes what meshi reads past the caches, or has that fail; nil for what is there.
	sees func(client.Object) error
}

// What goes wrong with a write.
const (
	cutConflict = "somebody else is faster"
	cutRefused  = "nothing is stored"
	cutLost     = "it is stored, its answer is lost, and the caches are behind"
	cutStopped  = "it is stored, and meshi stops"
)

// cut is what goes wrong with one write.
type cut struct {
	at  int // the first is 1
	how string
	hit string // what it was
}

var errStopped = errors.New("this meshi has stopped")

// newBench makes one, with a cluster whose machines may take servers.
func newBench(t *testing.T, profiles *osprofile.Cache) *bench {
	t.Helper()
	return newBenchOn(t, needAPIServer(t), profiles)
}

func newBenchOn(t *testing.T, s *apiServer, profiles *osprofile.Cache) *bench {
	t.Helper()
	b := &bench{running: &running{apiServer: s, stock: s.namespace(t, "inventory"), listed: s.namespace(t, "clusters")}, profiles: profiles}
	b.side = &hostSide{admin: s.admin, stock: b.stock, now: b.clock.Now}
	b.meshi = b.asMeshi(t)
	b.first = b.ready(t, "first")
	b.begin()
	t.Cleanup(func() {
		if t.Failed() {
			for _, line := range b.logs.with("") {
				t.Log(line)
			}
		}
		for _, secret := range []string{installtest.PlantedToken, hostsWords} {
			if lines := b.logs.with(secret); len(lines) > 0 {
				t.Errorf("the log has %q", lines)
			}
		}
	})
	return b
}

// asMeshi is a client of a user that has the roles of config/rbac, as they are with
// watchNamespaces. A request that none of them gives fails the test, whatever became of it.
func (b *bench) asMeshi(t *testing.T) client.WithWatch {
	t.Helper()
	b.user = fmt.Sprintf("meshi-%d", b.users.Add(1))
	cfg, err := b.env.AddUser(b.user)
	must(t, err)
	b.grant(t, b.user, false, "meshi-manager", b.stock)
	b.grant(t, b.user, false, "meshi-clusters", b.listed)
	cfg.QPS = -1 // (the API server is that of the tests)
	cfg.Wrap(func(next http.RoundTripper) http.RoundTripper { return recorder{next: next, to: &b.asked} })
	c, err := client.NewWithWatch(cfg, client.Options{Scheme: b.scheme})
	must(t, err)
	b.asks, err = discovery.NewDiscoveryClientForConfig(cfg)
	must(t, err)
	t.Cleanup(func() {
		if refused := b.asked.refused(); len(refused) > 0 {
			t.Errorf("refused, as no role gives it: %q", refused)
		}
	})
	return c
}

// ready makes a cluster whose infrastructure is provisioned and whose control plane
// answers, and the Secret with the machine configuration of its workers.
func (r *running) ready(t *testing.T, name string) *clusterv1.Cluster {
	t.Helper()
	yes := true
	c, _ := r.cluster(t, name, func(mc *v1alpha1.MeshiCluster) {
		mc.Spec.ControlPlaneEndpoint = &v1alpha1.ControlPlaneEndpoint{Host: name + ".example.com", Port: 6443}
	})
	changeStatus(t, r.apiServer, c, func(c *clusterv1.Cluster) {
		c.Status.Initialization = clusterv1.ClusterInitializationStatus{InfrastructureProvisioned: &yes, ControlPlaneInitialized: &yes}
	})
	must(t, client.IgnoreAlreadyExists(r.admin.Create(t.Context(), bootstrapSecret(r.listed, secretName, machineConfig(t, "worker")))))
	return c
}

// worker makes a Machine with its MeshiMachine, linked as Cluster API links them.
func (r *running) worker(t *testing.T, name string, change func(*clusterv1.Machine, *v1alpha1.MeshiMachine)) (*clusterv1.Machine, *v1alpha1.MeshiMachine) {
	t.Helper()
	m, mm := r.machine(t, name, false, func(m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
		m.Finalizers = []string{clusterv1.MachineFinalizer}
		if change != nil {
			change(m, mm)
		}
	})
	r.link(t, m, mm)
	return m, mm
}

// goes does what Cluster API does with a Machine that somebody deletes, up to where it
// waits for nothing but the infrastructure.
func (r *running) goes(t *testing.T, m *clusterv1.Machine, mm *v1alpha1.MeshiMachine) {
	t.Helper()
	must(t, r.admin.Delete(t.Context(), m))
	must(t, r.admin.Delete(t.Context(), mm))
	r.drained(t, m, clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason)
}

// drained writes how far Cluster API is with the deletion of a Machine.
func (r *running) drained(t *testing.T, m *clusterv1.Machine, reason string) {
	t.Helper()
	changeStatus(t, r.apiServer, m, func(m *clusterv1.Machine) {
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: clusterv1.MachineDeletingCondition, Status: metav1.ConditionTrue, Reason: reason})
	})
}

// torn has an object go at once, with the finalizers torn off. What the test knows of it
// stays as it was.
func (r *running) torn(t *testing.T, o client.Object) {
	t.Helper()
	o = o.DeepCopyObject().(client.Object)
	must(t, client.IgnoreNotFound(r.admin.Delete(t.Context(), o)))
	r.freed(t, o)
}

// freed removes the finalizers of an object.
func (s *apiServer) freed(t *testing.T, o client.Object) {
	t.Helper()
	must(t, client.IgnoreNotFound(s.admin.Patch(t.Context(), o, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`)))))
}

// now reads an object again; false where it is gone.
func (r *running) now(t *testing.T, o client.Object) bool {
	t.Helper()
	err := r.admin.Get(t.Context(), client.ObjectKeyFromObject(o), o)
	must(t, client.IgnoreNotFound(err))
	return err == nil
}

// begin starts a meshi.
func (b *bench) begin() {
	b.stopped = false
	c := b.client()
	strict := client.WithFieldValidation(c, client.FieldValidation(metav1.FieldValidationStrict))
	cached := caches{b}
	b.r = &machineReconciler{
		objects: cached, live: strict, group: groupAsker(b.asks), serves: b.asks.ServerResourcesForGroupVersionWithContext, every: time.Minute,
		checker: checker{inventory: cached, live: c, namespace: b.stock, profiles: b.profiles},
		claims: claims{inventory: inventory{cache: cached, live: c, namespace: b.stock, watched: []string{b.stock}, judged: &judged{every: time.Minute}, now: b.clock.Now},
			hosts: strict, objects: c, one: &sync.Mutex{}, audit: &b.audit},
	}
}

// caches is what the caches of the bench have. They ask for nothing with the rights of meshi:
// what real ones need is in the tests of a meshi that runs.
type caches struct{ b *bench }

func (c caches) from() (client.Reader, error) {
	if c.b.stopped {
		return nil, errStopped
	}
	if c.b.cached != nil {
		return c.b.cached, nil
	}
	return c.b.admin, nil
}

func (c caches) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	r, err := c.from()
	if err != nil {
		return err
	}
	return r.Get(ctx, key, o, opts...)
}

func (c caches) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	r, err := c.from()
	if err != nil {
		return err
	}
	if _, ok := list.(*v1alpha1.MeshiHostList); ok {
		// (this meshi watches the hosts of its own inventory, and others run beside it)
		opts = append(opts, client.InNamespace(c.b.stock))
	}
	return r.List(ctx, list, opts...)
}

// snapshot is what is there now.
func (b *bench) snapshot(ctx context.Context) (client.Reader, error) {
	made := fake.NewClientBuilder().WithScheme(b.scheme)
	for ns, lists := range map[string][]client.ObjectList{
		b.stock:  {&v1alpha1.MeshiHostList{}, &v1alpha1.MeshiAccountList{}, &v1alpha1.MeshiOSProfileList{}},
		b.listed: {&clusterv1.ClusterList{}, &clusterv1.MachineList{}, &v1alpha1.MeshiClusterList{}, &v1alpha1.MeshiMachineList{}},
	} {
		for _, list := range lists {
			if err := b.admin.List(ctx, list, client.InNamespace(ns)); err != nil {
				return nil, err
			}
			made = made.WithLists(list)
		}
	}
	return made.Build(), nil
}

// client is what the meshi of the bench writes with and reads past the caches.
func (b *bench) client() client.Client {
	return interceptor.NewClient(b.meshi, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if b.stopped {
				return errStopped
			}
			if err := c.Get(ctx, key, o, opts...); err != nil || b.sees == nil {
				return err
			}
			return b.sees(o)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if b.stopped {
				return errStopped
			}
			return c.List(ctx, list, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			return b.write(ctx, "create", "", o, func() error { return c.Create(ctx, o, opts...) })
		},
		Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
			return b.write(ctx, "update", "", o, func() error { return c.Update(ctx, o, opts...) })
		},
		Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			return b.write(ctx, "delete", "", o, func() error { return c.Delete(ctx, o, opts...) })
		},
		Patch: func(ctx context.Context, c client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
			return b.write(ctx, "patch", "", o, func() error { return c.Patch(ctx, o, p, opts...) })
		},
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, o client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
			return b.write(ctx, "patch", "/"+sub, o, func() error { return c.SubResource(sub).Patch(ctx, o, p, opts...) })
		},
	})
}

// write does a write of meshi's, or what goes wrong with it.
func (b *bench) write(ctx context.Context, verb, sub string, o client.Object, do func() error) error {
	if b.stopped {
		return errStopped
	}
	gvk, err := b.admin.GroupVersionKindFor(o)
	if err != nil {
		return err
	}
	what := verb + " " + gvk.Kind + sub
	b.writes = append(b.writes, what)
	if b.cut == nil || len(b.writes) != b.cut.at {
		return do()
	}
	b.cut.hit = what
	switch b.cut.how {
	case cutRefused:
		return apierrors.NewInternalError(errors.New("etcdserver: request timed out"))
	case cutLost:
		if b.cached, err = b.snapshot(ctx); err != nil {
			return err
		}
		b.stale = 3
		if err := do(); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	case cutStopped:
		err := do()
		b.stopped = true
		if err == nil {
			err = errStopped
		}
		return err
	}
	if verb == "create" {
		return do() // (nobody is faster with an object that is not there)
	}
	other := o.DeepCopyObject().(client.Object)
	if err := b.admin.Patch(ctx, other, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"example.com/faster":"yes"}}}`))); err != nil {
		return err
	}
	if err := do(); !apierrors.IsConflict(err) {
		return fmt.Errorf("%s does not see that somebody else was faster: %w", what, errors.Join(errors.ErrUnsupported, err))
	}
	return apierrors.NewConflict(v1alpha1.GroupVersion.WithResource(strings.ToLower(gvk.Kind)+"s").GroupResource(), o.GetName(), errors.New("somebody else was faster"))
}

// look has meshi look at every machine once, and the host controller at every host. An
// error is right only for the look whose write went wrong.
func (b *bench) look(t *testing.T) {
	t.Helper()
	ctx := logf.IntoContext(t.Context(), b.logs.logger())
	var all v1alpha1.MeshiMachineList
	must(t, b.admin.List(ctx, &all, client.InNamespace(b.listed)))
	if b.lags {
		behind := b.cached
		if seen, err := b.snapshot(ctx); err != nil {
			t.Fatal(err)
		} else if b.cached = seen; behind != nil {
			defer func() { b.cached = seen }()
			b.cached = behind
		}
	}
	for i := range all.Items {
		before := len(b.writes)
		_, err := b.r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&all.Items[i])})
		cutNow := b.cut != nil && b.cut.hit != "" && before < b.cut.at
		if err != nil && (!cutNow || errors.Is(err, errors.ErrUnsupported)) {
			t.Fatalf("%s: %v (writes: %q)", all.Items[i].Name, err, b.writes)
		}
		if b.stopped {
			b.begin()
		}
	}
	if b.stale > 0 {
		if b.stale--; b.stale == 0 {
			b.cached = nil
		}
	}
	b.sound(t)
	must(t, b.side.serve(ctx))
	b.clock.add(15 * time.Second)
}

// sound fails where something is as it may never be, whatever goes wrong.
func (b *bench) sound(t *testing.T) {
	t.Helper()
	var hosts v1alpha1.MeshiHostList
	var all v1alpha1.MeshiMachineList
	must(t, b.admin.List(t.Context(), &hosts, client.InNamespace(b.stock)))
	must(t, b.admin.List(t.Context(), &all, client.InNamespace(b.listed)))
	for i := range all.Items {
		mm := &all.Items[i]
		quiet(t, mm, installtest.PlantedToken)
		if of := naming(hosts.Items, mm); len(of) > 1 && !b.twoNamed {
			t.Errorf("the machine %s has the hosts %s and %s", mm.Name, of[0].Name, of[1].Name)
		} else if len(of) == 1 {
			ref := mm.Status.HostRef
			if in := openInstall(of[0], requester(mm)); strings.HasPrefix(in, attemptsOf(mm)) && (ref == nil || ref.Name != of[0].Name) {
				t.Errorf("the install %s was asked for on %s before the machine says that it has that host: %+v", in, of[0].Name, ref)
			}
		}
		if mm.Status.HostRef != nil || len(naming(hosts.Items, mm)) > 0 {
			if _, ok := mm.Annotations[annotationBlockMove]; !ok || !controllerutil.ContainsFinalizer(mm, v1alpha1.FinalizerMachine) {
				t.Errorf("the machine %s has a host, and could vanish: %v, %v", mm.Name, mm.Finalizers, mm.Annotations)
			}
		}
	}
	for i := range hosts.Items {
		h := &hosts.Items[i]
		if by := requests(h); by != "" && !v1alpha1.AskedByConsumer(h, by) {
			t.Errorf("%s asked for an install on the host %s, which it did not claim", by, h.Name)
		}
		if h.Spec.ConsumerRef != nil && !controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) {
			t.Errorf("the host %s is claimed without the finalizer", h.Name)
		}
	}
	asked := b.side.asked()
	if slices.Sort(asked); len(slices.Compact(slices.Clone(asked))) != len(asked) {
		t.Errorf("an install was asked for twice under one name: %q", asked)
	}
}

// requests is who asks for an operation in the annotation of a host; "" for nobody.
func requests(h *v1alpha1.MeshiHost) string {
	req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
	if err != nil {
		return ""
	}
	return req.RequestedBy
}

// until looks until check says "".
func (b *bench) until(t *testing.T, check func() string) {
	t.Helper()
	last := ""
	for range 80 {
		if last = check(); last == "" {
			return
		}
		b.look(t)
	}
	t.Fatalf("after 80 looks: %s", last)
}

// calm looks a few times more: check says "" all the while.
func (b *bench) calm(t *testing.T, check func() string) {
	t.Helper()
	for range 6 {
		b.look(t)
		if what := check(); what != "" {
			t.Fatal(what)
		}
	}
}

// runs says whether a machine runs, and is ready.
func (b *bench) runs(t *testing.T, mm *v1alpha1.MeshiMachine) func() string {
	return func() string {
		b.now(t, mm)
		if !v1alpha1.Provisioned(mm) || !meta.IsStatusConditionTrue(mm.Status.Conditions, v1alpha1.ConditionReady) {
			return fmt.Sprintf("%s does not run: %+v", mm.Name, mm.Status)
		}
		return ""
	}
}

// saysNow says whether a condition of a machine has a status and a reason, with these
// words in its message.
func (b *bench) saysNow(t *testing.T, mm *v1alpha1.MeshiMachine, kind string, status metav1.ConditionStatus, reason string, words ...string) func() string {
	return func() string {
		if !b.now(t, mm) {
			return mm.Name + " is gone"
		}
		c := meta.FindStatusCondition(mm.Status.Conditions, kind)
		if c == nil || c.Status != status || c.Reason != reason {
			return fmt.Sprintf("%s: %s is %+v, want %s, %s", mm.Name, kind, c, status, reason)
		}
		for _, word := range words {
			if !strings.Contains(c.Message, word) {
				return fmt.Sprintf("%s: %s says %q, and not %q", mm.Name, kind, c.Message, word)
			}
		}
		return ""
	}
}

// gone says whether an object is gone.
func (b *bench) gone(t *testing.T, o client.Object) func() string {
	return func() string {
		if b.now(t, o) {
			return fmt.Sprintf("%s is still there: %+v", o.GetName(), o)
		}
		return ""
	}
}

// host is a host of the inventory as it is now.
func (b *bench) host(t *testing.T, name string) *v1alpha1.MeshiHost {
	t.Helper()
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: b.stock, Name: name}}
	if !b.now(t, h) {
		t.Fatalf("there is no host %s", name)
	}
	return h
}

// given says whether a host went back: nobody has it, and nothing of a give-back is left.
func (b *bench) given(t *testing.T, name string) func() string {
	return func() string {
		h := b.host(t, name)
		if h.Spec.ConsumerRef != nil || h.Spec.GiveBack != nil || controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) {
			return fmt.Sprintf("%s did not go back: %+v, %v", name, h.Spec, h.Finalizers)
		}
		return ""
	}
}
