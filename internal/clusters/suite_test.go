// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"compress/gzip"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/osprofile"
	"github.com/ofzhur/meshi/internal/testenv"
)

// The controllers run here against a kube-apiserver and etcd with meshi's CRDs and the real
// ones of Cluster API, as a user that has the rights of config/rbac and no others. The tests
// play Cluster API: they link the objects as it does. The API server asks for more rights
// than most do, as OpenShift's does: of whoever writes ownerReferences.

// clusterAPICRDs are the CRDs of Cluster API, unpacked from testdata.
var clusterAPICRDs []*apiextensionsv1.CustomResourceDefinition

// clusterAPIFiles is the directory where they are unpacked.
var clusterAPIFiles string

var (
	shared     *apiServer
	skipReason string
)

func TestMain(m *testing.M) {
	flag.Parse()
	ctrl.SetLogger(logr.Discard()) // each manager has a log of its own
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	fail := func(what string, err error) int {
		fmt.Fprintln(os.Stderr, what+":", err)
		return 1
	}
	dir, err := os.MkdirTemp("", "meshi-cluster-api-")
	if err != nil {
		return fail("making a directory for Cluster API's CRDs", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	clusterAPIFiles = dir
	if clusterAPICRDs, err = unpack(dir); err != nil {
		return fail("unpacking Cluster API's CRDs", err)
	}
	for _, kind := range owners {
		text, err := yaml.Marshal(ownerCRD(kind))
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, strings.ToLower(kind.Kind)+".yaml"), text, 0o600)
		}
		if err != nil {
			return fail("writing the CRD "+kind.Kind, err)
		}
	}
	if skipReason = testenv.SkipReason(); skipReason == "" && testenv.OnDatabase() {
		skipReason = "only with Kubernetes: a meshi with a database has no clusters"
	}
	if skipReason == "" {
		if shared, err = startAPIServer(dir); err != nil {
			return fail("starting the API server", err)
		}
		defer func() { _ = shared.env.Stop() }()
	}
	return m.Run()
}

// unpack writes the CRDs of testdata to dir.
func unpack(dir string) ([]*apiextensionsv1.CustomResourceDefinition, error) {
	var out []*apiextensionsv1.CustomResourceDefinition
	for _, name := range []string{"cluster.x-k8s.io_clusters.yaml", "cluster.x-k8s.io_machines.yaml"} {
		f, err := os.Open(filepath.Join("testdata", name+".gz"))
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		unzipped, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		text, err := io.ReadAll(unzipped)
		if err != nil {
			return nil, err
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(text, crd); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, crd)
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o600); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// owners are the kinds of Cluster API that own Machines, and one that owns an owner. meshi
// looks at nothing of them but their metadata, and so they have no fields here.
var owners = []schema.GroupVersionKind{machineSet, controlPlane, machineDeployment}

var (
	machineSet        = schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineSet"}
	machineDeployment = schema.GroupVersionKind{Group: "cluster.x-k8s.io", Version: "v1beta2", Kind: "MachineDeployment"}
	controlPlane      = schema.GroupVersionKind{Group: "controlplane.cluster.x-k8s.io", Version: "v1alpha3", Kind: "TalosControlPlane"}
)

func ownerCRD(kind schema.GroupVersionKind) *apiextensionsv1.CustomResourceDefinition {
	one, any := strings.ToLower(kind.Kind), true
	return &apiextensionsv1.CustomResourceDefinition{
		TypeMeta:   metav1.TypeMeta{APIVersion: apiextensionsv1.SchemeGroupVersion.String(), Kind: "CustomResourceDefinition"},
		ObjectMeta: metav1.ObjectMeta{Name: one + "s." + kind.Group},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: kind.Group, Scope: apiextensionsv1.NamespaceScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: kind.Kind, ListKind: kind.Kind + "List", Plural: one + "s", Singular: one},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: kind.Version, Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{Type: "object", XPreserveUnknownFields: &any}}}},
		},
	}
}

// owns makes an object of a kind that owns others, which those of above own, and the
// reference that says so.
func (s *apiServer) owns(t *testing.T, kind schema.GroupVersionKind, ns, name string, above ...metav1.OwnerReference) metav1.OwnerReference {
	t.Helper()
	o := &unstructured.Unstructured{}
	o.SetGroupVersionKind(kind)
	o.SetNamespace(ns)
	o.SetName(name)
	o.SetOwnerReferences(above)
	o.SetFinalizers([]string{"cluster.x-k8s.io/keeps"})
	must(t, s.admin.Create(t.Context(), o))
	yes := true
	return metav1.OwnerReference{APIVersion: kind.GroupVersion().String(), Kind: kind.Kind, Name: name, UID: o.GetUID(), Controller: &yes}
}

// goesToo is owns for an object that is being deleted as well. Its finalizer keeps it, as
// the kinds of Cluster API stay until what they own is gone.
func (s *apiServer) goesToo(t *testing.T, kind schema.GroupVersionKind, ns, name string, above ...metav1.OwnerReference) metav1.OwnerReference {
	t.Helper()
	ref := s.owns(t, kind, ns, name, above...)
	s.ownerGoes(t, kind, ns, name)
	return ref
}

// ownerGoes has an object of owns be deleted.
func (s *apiServer) ownerGoes(t *testing.T, kind schema.GroupVersionKind, ns, name string) {
	t.Helper()
	o := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	o.SetGroupVersionKind(kind)
	must(t, s.admin.Delete(t.Context(), o))
}

// before is a reference to what had a name before a restore: nothing has its UID now.
func before(kind schema.GroupVersionKind, name string) metav1.OwnerReference {
	return metav1.OwnerReference{APIVersion: kind.GroupVersion().String(), Kind: kind.Kind, Name: name, UID: "3f2504e0-4f89-41d3-9a0c-0305e82c3301"}
}

// apiServer is a kube-apiserver with meshi's CRDs.
type apiServer struct {
	env    *testenv.Environment
	scheme *runtime.Scheme
	// admin may do everything: it plays persons and Cluster API.
	admin client.WithWatch
	// users counts those that the suite made.
	users atomic.Int32
}

// startAPIServer starts one, with the CRDs of further files as well.
func startAPIServer(more ...string) (*apiServer, error) {
	scheme, err := newScheme()
	if err != nil {
		return nil, err
	}
	for _, add := range []func(*runtime.Scheme) error{rbacv1.AddToScheme, apiextensionsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			return nil, err
		}
	}
	s := &apiServer{scheme: scheme, env: &testenv.Environment{
		CRDDirectoryPaths: append([]string{filepath.Join("..", "..", "config", "crd", "bases")}, more...), ErrorIfCRDPathMissing: true, Scheme: scheme,
		AdmissionPlugins: []string{"OwnerReferencesPermissionEnforcement"},
	}}
	cfg, err := s.env.Start()
	if err != nil {
		return nil, err
	}
	if s.admin, err = client.NewWithWatch(cfg, client.Options{Scheme: scheme}); err != nil {
		_ = s.env.Stop()
		return nil, err
	}
	return s, nil
}

// needAPIServer is the shared API server, with Cluster API's kinds.
func needAPIServer(t *testing.T) *apiServer {
	t.Helper()
	if shared == nil {
		t.Skip(skipReason)
	}
	return shared
}

func (s *apiServer) namespace(t *testing.T, prefix string) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: prefix + "-"}}
	must(t, s.admin.Create(t.Context(), ns))
	return ns.Name
}

// rules are those of a ClusterRole of config/rbac.
func rules(t *testing.T, role string) []rbacv1.PolicyRule {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "..", "config", "rbac", "role.yaml"))
	must(t, err)
	for doc := range strings.SplitSeq(string(text), "\n---\n") {
		var r rbacv1.ClusterRole
		must(t, yaml.Unmarshal([]byte(doc), &r))
		if r.Name == role {
			return r.Rules
		}
	}
	t.Fatalf("config/rbac has no ClusterRole %s", role)
	return nil
}

// asked is what a user asked an API server for: "list secrets clusters-first", or
// "patch meshimachines/status clusters-first".
type asked struct {
	mu   sync.Mutex
	what map[string]int // with the status of the last answer
	// count is how often, without the namespace: "get meshihostdisks".
	count map[string]int
	// grouped is what was asked for with its API group, as flat has it:
	// "get cluster.x-k8s.io/machines clusters-first".
	grouped map[string]bool
}

// times is how often something was asked for.
func (a *asked) times(what string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.count[what]
}

func (a *asked) list() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(maps.Keys(a.what))
}

// inGroups is the list with the API groups.
func (a *asked) inGroups() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(maps.Keys(a.grouped))
}

func (a *asked) refused() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for what, status := range a.what {
		if status == http.StatusForbidden || status == http.StatusUnauthorized {
			out = append(out, what)
		}
	}
	return out
}

// record notes a request for objects; one that asks which kinds there are is none.
func (a *asked) record(r *http.Request, status int) {
	group, what := request(r.Method, r.URL)
	if what == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.what == nil {
		a.what, a.count, a.grouped = map[string]int{}, map[string]int{}, map[string]bool{}
	}
	a.what[what] = status
	a.count[what[:strings.LastIndex(what, " ")]]++
	verb, rest, _ := strings.Cut(what, " ")
	a.grouped[verb+" "+group+"/"+rest] = true
}

// request is what a request does, in the words of a role: the API group, and the verb, the
// resource and the namespace; "" for one that is about no objects. One for a namespace
// itself is in that namespace, as a role there gives it.
func request(method string, u *url.URL) (group, what string) {
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case len(parts) > 2 && parts[0] == "api":
		parts = parts[2:]
	case len(parts) > 3 && parts[0] == "apis":
		group, parts = parts[1], parts[3:]
	default:
		return "", ""
	}
	ns := "*"
	if len(parts) > 1 && parts[0] == "namespaces" {
		if ns = parts[1]; len(parts) > 2 {
			parts = parts[2:]
		}
	}
	verb, resource := map[string]string{http.MethodPost: "create", http.MethodPut: "update", http.MethodPatch: "patch", http.MethodDelete: "delete"}[method], parts[0]
	if method == http.MethodGet {
		switch {
		case len(parts) > 1:
			verb = "get"
		case u.Query().Get("watch") != "":
			verb = "watch"
		default:
			verb = "list"
		}
	}
	if len(parts) > 2 {
		resource += "/" + parts[2]
	}
	return group, verb + " " + resource + " " + ns
}

type recorder struct {
	next http.RoundTripper
	to   *asked
}

func (r recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.next.RoundTrip(req)
	if err == nil {
		r.to.record(req, resp.StatusCode)
	}
	return resp, err
}

// logs is a log that a test reads.
type logs struct {
	mu    sync.Mutex
	lines []string
}

func (l *logs) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.lines = append(l.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 1})
}

func (l *logs) with(text string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

// clock is the time of a meshi, which a test sets forward.
type clock struct{ since atomic.Int64 }

func (c *clock) Now() time.Time { return lookedAt.Add(time.Hour + time.Duration(c.since.Load())) }

func (c *clock) add(d time.Duration) { c.since.Add(int64(d)) }

// running is a meshi with the controllers for clusters and nothing else.
type running struct {
	*apiServer
	// stock is the inventory's namespace, listed one of clusters.
	stock, listed string
	// user is who meshi is. closed is a listed namespace where it gets no rights, and
	// where it is no mistake that it is refused.
	user, closed string
	asked        asked
	logs         logs
	clock        clock
	audit        audit.MemoryRecorder
	// ended has how the manager ended.
	ended chan error
	stop  context.CancelFunc
}

// run starts one. Its user has the rights of meshi's roles: in the two namespaces only, as
// with watchNamespaces, or in all, as without.
func (s *apiServer) run(t *testing.T, everywhere bool, profiles *osprofile.Cache) *running {
	t.Helper()
	r := &running{apiServer: s, stock: s.namespace(t, "inventory"), listed: s.namespace(t, "clusters")}
	r.start(t, everywhere, profiles, r.listed)
	return r
}

func (r *running) start(t *testing.T, everywhere bool, profiles *osprofile.Cache, listed ...string) {
	t.Helper()
	r.user = fmt.Sprintf("meshi-%d", r.users.Add(1))
	cfg, err := r.env.AddUser(r.user)
	must(t, err)
	r.grant(t, r.user, everywhere, "meshi-manager", r.stock)
	for _, ns := range listed {
		if ns != r.closed {
			r.grant(t, r.user, everywhere, "meshi-clusters", ns)
		}
	}
	cfg.Wrap(func(next http.RoundTripper) http.RoundTripper { return recorder{next: next, to: &r.asked} })

	var watched []string
	opts := ctrl.Options{Scheme: r.scheme, Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0", Logger: r.logs.logger()}
	if !everywhere {
		watched, opts.Cache.DefaultNamespaces = []string{r.stock}, map[string]cache.Config{r.stock: {}}
	}
	opts.Client.Cache = &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}
	mgr, err := ctrl.NewManager(cfg, opts)
	must(t, err)
	must(t, Setup(mgr, Options{
		Namespaces: listed, Inventory: r.stock, Profiles: profiles, Interval: interval, Log: r.logs.logger(),
		Watched: watched, Now: r.clock.Now, Audit: &r.audit,
	}))
	ctx, stop := context.WithCancel(context.Background())
	r.stop, r.ended = stop, make(chan error, 1)
	go func() { r.ended <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		r.ends(t)
		refused := slices.DeleteFunc(r.asked.refused(), func(what string) bool { return r.closed != "" && strings.HasSuffix(what, " "+r.closed) })
		if len(refused) > 0 {
			t.Errorf("refused, as no role gives it: %q", refused)
		}
		if t.Failed() {
			for _, line := range r.logs.with("") {
				t.Log(line)
			}
		}
		if lines := r.logs.with(installtest.PlantedToken); len(lines) > 0 {
			t.Errorf("a secret is in the log: %q", lines)
		}
		if lines := r.logs.with(ofInventory); len(lines) > 0 {
			t.Errorf("a text of a MeshiOSProfile is in the log: %q", lines)
		}
	})
}

// ends ends the manager, where it still runs.
func (r *running) ends(t *testing.T) {
	t.Helper()
	if r.stop == nil {
		return
	}
	r.stop()
	r.stop = nil
	select {
	case err := <-r.ended:
		if err != nil {
			t.Errorf("the manager ended: %v", err)
		}
	case <-time.After(time.Minute):
		t.Error("the manager does not end")
	}
}

// interval is how often these controllers look for what no watch tells them.
const interval = 500 * time.Millisecond

// grant gives a user a role of config/rbac, in a namespace or everywhere.
func (s *apiServer) grant(t *testing.T, user string, everywhere bool, role, ns string) {
	t.Helper()
	meta := metav1.ObjectMeta{Name: user + "-" + role + "-" + ns}
	who := []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}}
	objects := []client.Object{
		&rbacv1.ClusterRole{ObjectMeta: meta, Rules: rules(t, role)},
		&rbacv1.ClusterRoleBinding{ObjectMeta: meta, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: meta.Name}, Subjects: who},
	}
	if !everywhere {
		meta.Namespace = ns
		objects = []client.Object{
			&rbacv1.Role{ObjectMeta: meta, Rules: rules(t, role)},
			&rbacv1.RoleBinding{ObjectMeta: meta, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: meta.Name}, Subjects: who},
		}
	}
	for _, o := range objects {
		must(t, s.admin.Create(t.Context(), o))
	}
}

// eventually waits until check says "".
func eventually(t *testing.T, check func() string) {
	t.Helper()
	var last string
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if last = check(); last == "" {
			return
		}
	}
	t.Fatalf("after a minute: %s", last)
}

// stays checks for a while that nothing happens: check says "" all the time.
func stays(t *testing.T, check func() string) {
	t.Helper()
	for end := time.Now().Add(6 * interval); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if what := check(); what != "" {
			t.Fatal(what)
		}
	}
}

// add puts a server into the inventory of r, as the sync and the inspection do.
func (r *running) add(t *testing.T, s *server) {
	t.Helper()
	ctx := t.Context()
	s.acct.Namespace, s.host.Namespace = r.stock, r.stock
	acct := s.acct.DeepCopy()
	acct.Spec.CredentialsRef = v1alpha1.SecretReference{Name: account + "-credentials"}
	if err := r.admin.Create(ctx, acct); client.IgnoreAlreadyExists(err) != nil {
		t.Fatal(err)
	} else if err == nil {
		acct.Status = s.acct.Status
		must(t, r.admin.Status().Update(ctx, acct))
	}
	host := s.host.DeepCopy()
	if s.kept != nil {
		kept := s.kept.DeepCopy()
		kept.Namespace = r.stock
		must(t, r.admin.Create(ctx, kept))
		kept.Status = s.kept.Status
		must(t, r.admin.Status().Update(ctx, kept))
	}
	must(t, r.admin.Create(ctx, host))
	host.Status = s.host.Status
	must(t, r.admin.Status().Update(ctx, host))
	// a meshi that sees every namespace would find it a second time in a later test
	t.Cleanup(func() {
		ctx := context.Background()
		if err := client.IgnoreNotFound(r.admin.Delete(ctx, host)); err != nil {
			t.Error(err)
		}
		torn := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`))
		if err := client.IgnoreNotFound(r.admin.Patch(ctx, host, torn)); err != nil {
			t.Error(err)
		}
	})
}
