// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/hostsecret"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/testenv"
)

// installSecret is the Secret with the machine configuration of hostName.
const installSecret = hostName + "-install"

// plantedTalos are the secrets of the machine configurations of the tests, as
// they are and in base64.
var plantedTalos = []string{installtest.PlantedToken, base64.StdEncoding.EncodeToString([]byte(installtest.PlantedToken))}

// talosFile is a machine configuration of a cluster of its own for a machine of
// this kind.
func talosFile(t *testing.T, kind string) string {
	t.Helper()
	cluster, err := installtest.NewTalos(kind)
	if err != nil {
		t.Fatal(err)
	}
	config, err := cluster.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	return string(config)
}

// onStores runs a test on a fake store, and on the one of the run
// (internal/testenv) where there is one.
func onStores(t *testing.T, test func(t *testing.T, c client.WithWatch)) {
	t.Run("a fake store", func(t *testing.T) { test(t, newEnv(t).client) })
	t.Run("the store", func(t *testing.T) { test(t, crdClient(t)) })
}

// talosSite is an API server with ump's storage, and in a namespace of its own
// a server that somebody decided to erase.
type talosSite struct {
	*testEnv
	ns, actions string
	// hash is the decision's.
	hash string
}

// talosOptions change what newTalosSite makes.
type talosOptions struct {
	account func(*v1alpha1.MeshiAccount)
	// disks are the uses of the first disks, for a decision disk by disk; the
	// others are left alone.
	disks []string
	// funcs come between the API server and the store.
	funcs   interceptor.Funcs
	storage *osprofiletest.Storage
}

func newTalosSite(t *testing.T, c client.WithWatch, o talosOptions) *talosSite {
	t.Helper()
	obj := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "meshi-test-"}}
	if err := testenv.CreateNamespace(t.Context(), c, obj); err != nil {
		t.Fatal(err)
	}
	h, kept := decisionHost(t, inspecttest.DisksData)
	decision := decidedBy(t, kept, "user:anna", t0.Add(-2*time.Minute), func(d *v1alpha1.DiskDecision) {
		if o.disks == nil {
			return
		}
		survey, _ := hostdisks.Decode(kept.Status.Survey)
		wish := disks.Wish{Way: disks.WayDisks}
		for i, disk := range survey.Disks {
			use := disks.UseLeave
			if i < len(o.disks) {
				use = o.disks[i]
			}
			wish.Disks = append(wish.Disks, disks.DiskWish{Key: disk.Key, Use: use})
		}
		dec, plan := hostdisks.Make(survey, wish, disks.Machine{})
		if dec == nil {
			t.Fatalf("no decision: %+v", plan.Problems)
		}
		text, err := hostdisks.Text(dec)
		if err != nil {
			t.Fatal(err)
		}
		d.Text, d.Hash = text, dec.Hash()
	})
	acct := robotAccount(withKey)
	if o.account != nil {
		o.account(acct)
	}
	for _, o := range []client.Object{acct, h} {
		o.SetNamespace(obj.Name)
		o.SetUID("")
		o.SetCreationTimestamp(metav1.Time{})
		want := o.DeepCopyObject().(client.Object)
		if err := c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
		want.SetUID(o.GetUID())
		want.SetResourceVersion(o.GetResourceVersion())
		if err := c.Status().Update(t.Context(), want); err != nil {
			t.Fatal(err)
		}
	}
	kept.Namespace, kept.OwnerReferences[0].UID = obj.Name, h.UID
	status := kept.Status
	if err := c.Create(t.Context(), kept); err != nil {
		t.Fatal(err)
	}
	if kept.Status.Survey == nil { // (a real store takes the status by itself)
		kept.Status = status
		if err := c.Status().Update(t.Context(), kept); err != nil {
			t.Fatal(err)
		}
	}
	if o.storage == nil {
		o.storage = osprofiletest.New()
	}
	ts := newTestSessions()
	ts.add("s-alice", "alice", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{obj.Name}})
	ts.add("s-bob", "bob", authz.RoleGrant{Role: authz.RoleOperator, Namespaces: []string{obj.Name}})
	ts.add("s-carol", "carol", authz.RoleGrant{Role: authz.RoleViewer, Namespaces: []string{obj.Name}})
	e := storeServer(t, interceptor.NewClient(c, o.funcs), obj.Name, withSessions(ts), withStorage(t, o.storage))
	e.clock = &fakeClock{now: t0}
	e.srv.now = e.clock.Now
	e.client = c // (the test itself looks past what comes between)
	return &talosSite{testEnv: e, ns: obj.Name, actions: "/api/v1/hosts/" + obj.Name + "/" + hostName + "/actions", hash: decision.Hash}
}

// body is a request to install Talos with a machine configuration; "" for none.
func (s *talosSite) body(config string, more ...map[string]string) map[string]any {
	params := map[string]string{"profile": "talos-1.15"}
	for _, m := range more {
		maps.Copy(params, m)
	}
	out := installBody(s.hash, params)
	if config != "" {
		out["machineConfig"] = config
	}
	return out
}

func (s *talosSite) ask(body map[string]any) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.as("s-alice", http.MethodPost, s.actions, body)
}

// dryRun is ask without starting anything; it never sends the typed name.
func (s *talosSite) dryRun(body map[string]any) *httptest.ResponseRecorder {
	s.t.Helper()
	body = maps.Clone(body)
	delete(body, "confirm")
	return s.as("s-alice", http.MethodPost, s.actions+"?dryRun=true", body)
}

// request is the request that the host has; nil without one.
func (s *talosSite) request() *v1alpha1.OperationRequest {
	s.t.Helper()
	return operationRequest(s.getHost(s.ns, hostName))
}

// secret is the Secret with the machine configuration; nil without one.
func (s *talosSite) secret() *corev1.Secret {
	s.t.Helper()
	sec, _ := s.getSecret(s.ns, installSecret)
	return sec
}

// makeSecret makes a Secret of that name as somebody else does.
func (s *talosSite) makeSecret(change func(*corev1.Secret)) *corev1.Secret {
	s.t.Helper()
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: s.ns, Name: installSecret}, Data: map[string][]byte{"machineConfig": []byte("version: v1alpha1"), "operation": []byte("an-older-one")}}
	change(sec)
	if err := s.client.Create(s.t.Context(), sec); err != nil {
		s.t.Fatal(err)
	}
	return sec
}

// revisions are the resourceVersions of what meshi writes in the namespace.
func (s *talosSite) revisions() map[string]string {
	s.t.Helper()
	out := map[string]string{}
	for _, list := range []client.ObjectList{&v1alpha1.MeshiHostList{}, &v1alpha1.MeshiHostDisksList{}, &v1alpha1.MeshiAccountList{}, &corev1.SecretList{}, &corev1.EventList{}} {
		if err := s.client.List(s.t.Context(), list, client.InNamespace(s.ns)); err != nil {
			s.t.Fatal(err)
		}
		if err := meta.EachListItem(list, func(o runtime.Object) error {
			m, err := meta.Accessor(o)
			if err == nil {
				out[fmt.Sprintf("%T %s", o, m.GetName())] = m.GetResourceVersion()
			}
			return err
		}); err != nil {
			s.t.Fatal(err)
		}
	}
	return out
}

// said are the log's lines but for those of every start and every request.
func (s *talosSite) said() []string {
	return slices.DeleteFunc(s.logs.all(), func(line string) bool {
		return strings.Contains(line, `"msg"="request"`) || strings.Contains(line, "the Host header check is off")
	})
}

// noPlanted checks that no secret of a machine configuration is in the answers,
// the log, the audit log or an object but the Secret itself.
func (s *talosSite) noPlanted(answers ...*httptest.ResponseRecorder) {
	s.t.Helper()
	nowhere(s.t, s.testEnv, plantedTalos, answers...)
}

// expectMessage checks an error answer by its whole text.
func expectMessage(t *testing.T, rec *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	expectError(t, rec, status, code)
	if got := decode[errorBody](t, rec).Error.Message; got != message {
		t.Errorf("message\n%s\nwant\n%s", got, message)
	}
}

// TestInstallTalosRefused: what the API can tell of a machine configuration
// that is missing, wrong or for another machine is refused by its field before
// anything is written, and a check says the same.
func TestInstallTalosRefused(t *testing.T) {
	file := talosFile(t, "worker")
	inMachine := func(lines string) string { return strings.Replace(file, "machine:\n", "machine:\n"+lines, 1) }
	const itself = "    network:\n        interfaces:\n            - interface: eth0\n              dhcp: true\n"
	cloud := func(a *v1alpha1.MeshiAccount) {
		a.Spec.Type = v1alpha1.ProviderHetznerCloud
		a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Rescue: &v1alpha1.RescueSpec{TrustFirstHostKey: true}}
	}
	byHand := func(*corev1.Secret) {}
	debian := map[string]string{"profile": "ubuntu-24.04"}
	for _, tt := range []struct {
		name    string
		options talosOptions
		body    func(s *talosSite) map[string]any
		// secret makes a Secret before; nil: none is there.
		secret func(*corev1.Secret)
		// message is the whole text; "" where the install goes through.
		status  int
		message string
	}{
		{name: "a file for another system", body: func(s *talosSite) map[string]any { return s.body(file, debian) }, status: http.StatusUnprocessableEntity,
			message: "machineConfig: only Talos takes a machine configuration, and the profile published/ubuntu-24.04 is for ubuntu-24.04"},
		{name: "a network for another system", body: func(s *talosSite) map[string]any {
			return s.body("", debian, map[string]string{"networkFromConfig": "true"})
		}, status: http.StatusUnprocessableEntity, message: "params.networkFromConfig: only Talos takes it"},
		{name: "no file", body: func(s *talosSite) map[string]any { return s.body("") }, status: http.StatusUnprocessableEntity,
			message: "machineConfig: is required: Talos needs a machine configuration, as talosctl gen config writes one for each kind of machine"},
		{name: "no YAML", body: func(s *talosSite) map[string]any { return s.body("machine: [" + installtest.PlantedToken) }, status: http.StatusUnprocessableEntity,
			message: "machineConfig: the machine configuration is not valid YAML near line 1 (the text is not shown: it may hold a secret)"},
		{name: "a kubeconfig", body: func(s *talosSite) map[string]any {
			return s.body("apiVersion: v1\nkind: Config\nusers:\n- name: admin\n  user: {token: " + installtest.PlantedToken + "}\n")
		}, status: http.StatusUnprocessableEntity, message: "machineConfig: the machine configuration is not complete: no document has version: v1alpha1 and machine, and Talos would wait in its maintenance mode for one that has"},
		{name: "no type", body: func(s *talosSite) map[string]any { return s.body(strings.Replace(file, "    type: worker\n", "", 1)) }, status: http.StatusUnprocessableEntity,
			message: "machineConfig: the machine configuration: machine.type is neither controlplane nor worker"},
		{name: "another host name", body: func(s *talosSite) map[string]any {
			return s.body(inMachine("    network:\n        hostname: web-02\n"))
		}, status: http.StatusUnprocessableEntity,
			message: `params.hostname: the machine configuration names the host "web-02", and the request "web-01": change one of them; each machine of a cluster needs a name of its own`},
		{name: "a network without the server's address", body: func(s *talosSite) map[string]any { return s.body(inMachine(itself)) }, status: http.StatusUnprocessableEntity,
			message: "params.networkFromConfig: the machine configuration sets up the network itself and does not name 192.0.2.17: the server may not come back. Give the address to one of its links, or say that its network is right as it is (networkFromConfig)"},
		{name: "such a network at Hetzner Cloud", options: talosOptions{account: cloud}, body: func(s *talosSite) map[string]any { return s.body(inMachine(itself)) }},
		{name: "such a network that is right", body: func(s *talosSite) map[string]any {
			return s.body(inMachine(itself), map[string]string{"networkFromConfig": "true"})
		}},
		{name: "a wrong value of networkFromConfig", body: func(s *talosSite) map[string]any {
			return s.body(file, map[string]string{"networkFromConfig": "yes"})
		}, status: http.StatusUnprocessableEntity, message: `params.networkFromConfig: "yes" is not true: leave it out to have the network in the machine configuration checked`},
		{name: "a system that ump does not install so", body: func(s *talosSite) map[string]any { return s.body("", map[string]string{"profile": "freebsd-15.1"}) }, status: http.StatusUnprocessableEntity,
			message: "params.profile: FreeBSD (freebsd-15.1) installs in two steps, through the UMP FreeBSD rescue system the first step writes to the disks; ump server reinstall does that"},
		{name: "two disks", options: talosOptions{disks: []string{disks.UseSystem, disks.UseSystem}}, body: func(s *talosSite) map[string]any { return s.body(file) }, status: http.StatusConflict,
			message: "Talos takes one disk, and the decision about the disks of worker-2345678 gives it 2: decide again"},
		{name: "one disk of two", options: talosOptions{disks: []string{disks.UseSystem, disks.UseErase}}, body: func(s *talosSite) map[string]any { return s.body(file) }},
		{name: "two disks for another system", options: talosOptions{disks: []string{disks.UseSystem, disks.UseSystem}}, body: func(s *talosSite) map[string]any { return s.body("", debian) }},
		{name: "a Secret made by hand", secret: byHand, body: func(s *talosSite) map[string]any { return s.body(file) }, status: http.StatusConflict,
			message: "the Secret robot-main-2345678-install was not made by meshi: change it there, or delete it"},
		{name: "a Secret made by hand, and another system", secret: byHand, body: func(s *talosSite) map[string]any { return s.body("", debian) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			onStores(t, func(t *testing.T, c client.WithWatch) {
				s := newTalosSite(t, c, tt.options)
				var theirs *corev1.Secret
				if tt.secret != nil {
					theirs = s.makeSecret(tt.secret)
				}
				before := s.revisions()
				check := s.dryRun(tt.body(s))
				if after := s.revisions(); !maps.Equal(after, before) || len(s.said()) != 0 || len(s.audit.Events()) != 0 {
					t.Errorf("the check wrote something: %v before, %v after; the log %q, the audit log %+v", before, after, s.said(), s.audit.Events())
				}
				rec := s.ask(tt.body(s))
				s.noPlanted(check, rec)
				left := s.secret()
				if theirs != nil && (left == nil || left.ResourceVersion != theirs.ResourceVersion) {
					t.Errorf("the Secret made by hand: %+v", left)
				}
				if tt.message == "" {
					expectStatus(t, check, http.StatusOK)
					expectStatus(t, rec, http.StatusAccepted)
					return
				}
				code := map[int]string{http.StatusConflict: CodeConflict, http.StatusUnprocessableEntity: CodeInvalid}[tt.status]
				expectMessage(t, check, tt.status, code, tt.message)
				expectMessage(t, rec, tt.status, code, tt.message)
				if s.request() != nil || theirs == nil && left != nil {
					t.Errorf("a refused install left the request %+v and the Secret %v", s.request(), left != nil)
				}
			})
		})
	}
}

// TestMachineConfigElsewhere: only an install has a machine configuration, and
// only an install can be checked without starting it.
func TestMachineConfigElsewhere(t *testing.T) {
	file := talosFile(t, "worker")
	s := newTalosSite(t, newEnv(t).client, talosOptions{})
	reboot := s.ask(map[string]any{"action": "reboot", "machineConfig": file})
	expectMessage(t, reboot, http.StatusUnprocessableEntity, CodeInvalid, "machineConfig: only install takes one")
	param := s.ask(s.body(file, map[string]string{"machineConfig": "a word"}))
	expectError(t, param, http.StatusUnprocessableEntity, CodeInvalid, "params.machineConfig")
	unnamed := s.body(file)
	delete(unnamed, "confirm")
	confirm := s.ask(unnamed)
	expectMessage(t, confirm, http.StatusUnprocessableEntity, CodeInvalid, "confirm: type the host's name to confirm ("+hostName+")")
	for _, action := range []string{"reboot", "inspect", "release"} {
		rec := s.as("s-alice", http.MethodPost, s.actions+"?dryRun=true", map[string]any{"action": action, "confirm": hostName})
		expectMessage(t, rec, http.StatusBadRequest, CodeBadRequest, "dryRun: only install can be checked without starting it")
	}
	yes := s.as("s-alice", http.MethodPost, s.actions+"?dryRun=yes", s.body(file))
	expectMessage(t, yes, http.StatusBadRequest, CodeBadRequest, `dryRun: must be true or false, not "yes"`)
	if s.request() != nil || s.secret() != nil {
		t.Errorf("there is the request %+v, and a Secret: %v", s.request(), s.secret() != nil)
	}

	// Whoever may not install may not check either, and the refusal is recorded.
	denied := s.as("s-carol", http.MethodPost, s.actions+"?dryRun=true", s.body(file))
	expectError(t, denied, http.StatusForbidden, CodeForbidden)
	if len(s.audit.Named(audit.AccessDenied)) != 1 {
		t.Errorf("the audit log has %+v", s.audit.Events())
	}
	s.noPlanted(reboot, param, confirm, yes, denied)

	// false is as without it
	expectStatus(t, s.as("s-alice", http.MethodPost, s.actions+"?dryRun=false", s.body(file)), http.StatusAccepted)
}

// TestInstallTalosCheck: the check says what the file is, without a secret, and
// needs no typed name.
func TestInstallTalosCheck(t *testing.T) {
	worker := talosFile(t, "worker")
	for _, tt := range []struct {
		name string
		file string
		more map[string]string
		want string
	}{
		{"a worker", worker, nil, `{"machineConfig":{"type":"worker","cluster":"example","endpoint":"https://192.0.2.10:6443","volumes":false}}`},
		{"a control plane", talosFile(t, "controlplane"), nil, `{"machineConfig":{"type":"controlplane","cluster":"example","endpoint":"https://192.0.2.10:6443","volumes":false}}`},
		{"volumes of its own", worker + "---\napiVersion: v1alpha1\nkind: UserVolumeConfig\nname: data\nprovisioning:\n    diskSelector:\n        match: \"!system_disk\"\n    minSize: 10GiB\n", nil,
			`{"machineConfig":{"type":"worker","cluster":"example","endpoint":"https://192.0.2.10:6443","volumes":true}}`},
		{"another system", "", map[string]string{"profile": "ubuntu-24.04"}, `{"machineConfig":null}`},
	} {
		s := newTalosSite(t, newEnv(t).client, talosOptions{})
		before := s.revisions()
		body := s.body(tt.file, tt.more)
		wrong := maps.Clone(body)
		wrong["confirm"] = "another-host"
		for _, rec := range []*httptest.ResponseRecorder{s.dryRun(body), s.as("s-alice", http.MethodPost, s.actions+"?dryRun=true", wrong)} {
			expectStatus(t, rec, http.StatusOK)
			if got := strings.TrimSpace(rec.Body.String()); got != tt.want {
				t.Errorf("%s: %s", tt.name, got)
			}
			s.noPlanted(rec)
		}
		if after := s.revisions(); !maps.Equal(after, before) || len(s.said()) != 0 || len(s.audit.Events()) != 0 {
			t.Errorf("%s: %v before, %v after; the log %q, the audit log %+v", tt.name, before, after, s.said(), s.audit.Events())
		}
	}
}

// TestInstallTalos: the file of an install is in its Secret, byte for byte, and
// nowhere else, whatever meshi itself had left there.
func TestInstallTalos(t *testing.T) {
	file := "# a comment, and a line that ends as on Windows\r\n" + talosFile(t, "controlplane")
	onStores(t, func(t *testing.T, c client.WithWatch) {
		for _, tt := range []struct {
			name   string
			secret func(s *talosSite) func(*corev1.Secret)
		}{
			{"nothing there", nil},
			{"a leftover without an owner", func(s *talosSite) func(*corev1.Secret) {
				return func(sec *corev1.Secret) { sec.Labels = hostsecret.Labels(s.getHost(s.ns, hostName)) }
			}},
			{"a leftover of an earlier host", func(s *talosSite) func(*corev1.Secret) {
				return func(sec *corev1.Secret) {
					sec.Labels = hostsecret.Labels(s.getHost(s.ns, hostName))
					sec.OwnerReferences = []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: hostName, UID: "4cc1e5a0-0000-4000-8000-000000000001"}}
				}
			}},
			{"the file of an install that has ended", func(s *talosSite) func(*corev1.Secret) {
				return func(sec *corev1.Secret) {
					h := s.getHost(s.ns, hostName)
					sec.Labels = hostsecret.Labels(h)
					sec.OwnerReferences = []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: hostName, UID: h.UID}}
				}
			}},
		} {
			t.Run(tt.name, func(t *testing.T) {
				if strings.HasSuffix(tt.name, "earlier host") && strings.HasSuffix(t.Name(), "the_store/"+strings.ReplaceAll(tt.name, " ", "_")) && testenv.OnDatabase() {
					t.Skip("a database takes no object of an owner that is gone")
				}
				s := newTalosSite(t, c, talosOptions{})
				if tt.secret != nil {
					s.makeSecret(tt.secret(s))
				}
				rec := s.ask(s.body(file))
				expectStatus(t, rec, http.StatusAccepted)
				req, sec := s.request(), s.secret()
				if req == nil || sec == nil {
					t.Fatalf("the request %+v, and a Secret: %v", req, sec != nil)
				}
				if op := decode[OperationAnswer](t, rec).Operation; op.ID != req.ID || op.Action != v1alpha1.ActionInstall {
					t.Errorf("the answer %+v", op)
				}
				if string(sec.Data["machineConfig"]) != file || string(sec.Data["operation"]) != req.ID || len(sec.Data) != 2 || sec.Immutable == nil || !*sec.Immutable ||
					!hostsecret.Managed(sec, s.getHost(s.ns, hostName), installSecret) {
					t.Errorf("the Secret: the operation %q, labels %v, owners %+v, immutable %v", sec.Data["operation"], sec.Labels, sec.OwnerReferences, sec.Immutable)
				}
				s.noPlanted(rec)
				if log := s.said(); len(log) != 1 || !strings.Contains(log[0], "operation requested") {
					t.Errorf("the log %q", log)
				}
			})
		}
	})
}

// TestInstallTalosAtOnce: of two people who ask for an install of the same
// server at the same moment one gets it, and the file is that one's.
func TestInstallTalosAtOnce(t *testing.T) {
	files := map[string]string{"s-alice": talosFile(t, "worker"), "s-bob": talosFile(t, "controlplane")}
	onStores(t, func(t *testing.T, c client.WithWatch) {
		s := newTalosSite(t, c, talosOptions{})
		for round := range 5 {
			answers := map[string]*httptest.ResponseRecorder{}
			var mu sync.Mutex
			var wg sync.WaitGroup
			for who, file := range files {
				body := s.body(file)
				wg.Go(func() {
					rec := s.as(who, http.MethodPost, s.actions, body)
					mu.Lock()
					defer mu.Unlock()
					answers[who] = rec
				})
			}
			wg.Wait()
			winner := ""
			for who, rec := range answers {
				switch rec.Code {
				case http.StatusAccepted:
					if winner != "" {
						t.Fatalf("round %d: both got the install", round)
					}
					winner = who
				case http.StatusConflict:
				default:
					t.Fatalf("round %d: %s got %d: %s", round, who, rec.Code, rec.Body)
				}
			}
			req, sec := s.request(), s.secret()
			if winner == "" || req == nil || sec == nil || req.RequestedBy != "user:"+strings.TrimPrefix(winner, "s-") ||
				string(sec.Data["operation"]) != req.ID || string(sec.Data["machineConfig"]) != files[winner] {
				t.Fatalf("round %d: %q won; the request %+v, and a Secret: %v", round, winner, req, sec != nil)
			}
			s.noPlanted(answers["s-alice"], answers["s-bob"])
			expectStatus(t, s.as("s-alice", http.MethodDelete, s.actions+"/"+req.ID, nil), http.StatusAccepted)
		}
	})
}

// TestInstallTalosNotStored: where the file cannot be stored, the API takes its
// request back, and says what came of both.
func TestInstallTalosNotStored(t *testing.T) {
	const (
		cancelled = "the machine configuration could not be stored, and the install was cancelled: ask again"
		stuck     = "the machine configuration could not be stored, and the install could not be cancelled either: look at the host, and cancel it there"
		withdrawn = "the install was cancelled meanwhile: ask again"
	)
	file := talosFile(t, "worker")
	resource := schema.GroupResource{Resource: "secrets"}
	timeout := &url.Error{Op: "Post", URL: "https://192.0.2.1:6443/api", Err: context.DeadlineExceeded}
	quoting := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, installSecret, field.ErrorList{field.Invalid(field.NewPath("data"), file, "is too long")})
	// setRequest gives the host another request, or none.
	setRequest := func(ctx context.Context, c client.Client, namespace, id string) error {
		var h v1alpha1.MeshiHost
		if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: hostName}, &h); err != nil {
			return err
		}
		delete(h.Annotations, v1alpha1.AnnotationOperation)
		if id != "" {
			req := v1alpha1.OperationRequest{ID: id, Action: v1alpha1.ActionInstall, RequestedBy: "user:bob", RequestedAt: t0, Params: map[string]string{"profile": "talos-1.15", "hostname": "web-01"}}
			h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
		}
		return c.Update(ctx, &h)
	}
	for _, tt := range []struct {
		name string
		// create is what the store does with the Secret, in the place of making
		// it; its first argument makes it. nil: as usual.
		create func(make func() error) error
		// before is done when the API begins to store the file.
		before func(ctx context.Context, c client.WithWatch, namespace string) error
		// kept says that the store refuses to take the request back; busy, how
		// often the controller writes the host right before the API does.
		kept    bool
		busy    int
		status  int
		code    string
		message string
		// request and secret are the operations that the host's request and the
		// Secret are for afterwards: "" none, "own" this one.
		request, secret string
	}{
		{name: "stored, and no answer", create: func(make func() error) error { return errors.Join(make(), timeout) }, status: http.StatusAccepted, request: "own", secret: "own"},
		{name: "forbidden", create: func(func() error) error {
			return apierrors.NewForbidden(resource, installSecret, errors.New("no right"))
		},
			status: http.StatusInternalServerError, code: CodeInternal, message: cancelled},
		{name: "refused, quoting it", create: func(func() error) error { return quoting }, status: http.StatusInternalServerError, code: CodeInternal, message: cancelled},
		{name: "the database is full", create: func(func() error) error {
			return inprocess.Failure(http.StatusInternalServerError, "the disk is full")
		}, status: http.StatusInternalServerError, code: CodeInternal, message: cancelled},
		{name: "never an answer", create: func(func() error) error { return timeout }, status: http.StatusInternalServerError, code: CodeInternal, message: cancelled},
		{name: "refused, and the request stays", create: func(func() error) error { return quoting }, kept: true,
			status: http.StatusInternalServerError, code: CodeInternal, message: stuck, request: "own"},
		{name: "refused, while the controller writes the host", create: func(func() error) error { return quoting }, busy: 10,
			status: http.StatusInternalServerError, code: CodeInternal, message: cancelled},
		{name: "cancelled meanwhile", before: func(ctx context.Context, c client.WithWatch, namespace string) error {
			return setRequest(ctx, c, namespace, "")
		},
			status: http.StatusConflict, code: CodeConflict, message: withdrawn},
		{name: "cancelled, and asked for again", before: func(ctx context.Context, c client.WithWatch, namespace string) error {
			if err := setRequest(ctx, c, namespace, "the-second"); err != nil {
				return err
			}
			var h v1alpha1.MeshiHost
			if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: hostName}, &h); err != nil {
				return err
			}
			return c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: installSecret, Labels: hostsecret.Labels(&h),
				OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: hostName, UID: h.UID}}},
				Data: map[string][]byte{"machineConfig": []byte("the second's"), "operation": []byte("the-second")}})
		}, status: http.StatusConflict, code: CodeConflict, message: withdrawn, request: "the-second", secret: "the-second"},
		{name: "one made by hand meanwhile", before: func(ctx context.Context, c client.WithWatch, namespace string) error {
			return c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: installSecret}, Data: map[string][]byte{"operation": []byte("by-hand")}})
		}, status: http.StatusConflict, code: CodeConflict, message: "the Secret robot-main-2345678-install was not made by meshi: change it there, or delete it", secret: "by-hand"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			onStores(t, func(t *testing.T, c client.WithWatch) {
				asked, begun, writes := false, false, 0
				s := newTalosSite(t, c, talosOptions{funcs: interceptor.Funcs{
					Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
						if tt.create == nil || o.GetName() != installSecret {
							return c.Create(ctx, o, opts...)
						}
						return tt.create(func() error { return c.Create(ctx, o, opts...) })
					},
					Patch: func(ctx context.Context, c client.WithWatch, o client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if tt.kept && patch.Type() == types.JSONPatchType {
							return apierrors.NewInternalError(errors.New("etcd is slow"))
						}
						if asked && writes < tt.busy {
							writes++
							var h v1alpha1.MeshiHost
							if err := c.Get(ctx, client.ObjectKeyFromObject(o), &h); err != nil {
								return err
							}
							h.Labels = map[string]string{"writes": strconv.Itoa(writes)}
							if err := c.Update(ctx, &h); err != nil {
								return err
							}
						}
						err := c.Patch(ctx, o, patch, opts...)
						asked = asked || err == nil
						return err
					},
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
						if asked && !begun && tt.before != nil {
							begun = true
							if err := tt.before(ctx, c, key.Namespace); err != nil {
								return err
							}
						}
						return c.Get(ctx, key, o, opts...)
					},
				}})
				rec := s.ask(s.body(file))
				if tt.message == "" {
					expectStatus(t, rec, tt.status)
				} else {
					expectMessage(t, rec, tt.status, tt.code, tt.message)
				}
				s.noPlanted(rec)
				if writes != tt.busy {
					t.Errorf("the controller wrote the host %d times, want %d", writes, tt.busy)
				}
				own := ""
				for _, line := range s.logs.all() {
					if _, rest, ok := strings.Cut(line, `"id"="`); ok && own == "" {
						own, _, _ = strings.Cut(rest, `"`)
					}
				}
				request, secret := "", ""
				if req := s.request(); req != nil {
					request = req.ID
				}
				if sec := s.secret(); sec != nil {
					secret = string(sec.Data["operation"])
				}
				for what, id := range map[string]struct{ got, want string }{"the request": {request, tt.request}, "the Secret": {secret, tt.secret}} {
					if want := strings.Replace(id.want, "own", own, 1); id.got != want {
						t.Errorf("%s is that of %q, want %q (its own is %s)", what, id.got, want, own)
					}
				}
				if told := strings.Contains(strings.Join(s.logs.all(), "\n"), "the machine configuration of an install could not be stored"); told != (tt.status == http.StatusInternalServerError || tt.secret == "by-hand") {
					t.Errorf("the log %q", s.logs.all())
				}
			})
		})
	}
}

// TestInstallTalosStorageSilent: while ump's storage does not answer, nobody
// knows what a published profile is for: only the file itself is looked at, and
// the install's check does the rest.
func TestInstallTalosStorageSilent(t *testing.T) {
	st := osprofiletest.New()
	st.Fail(http.StatusInternalServerError)
	s := newTalosSite(t, newEnv(t).client, talosOptions{storage: st})
	wrong := s.ask(s.body("machine: {}"))
	expectError(t, wrong, http.StatusUnprocessableEntity, CodeInvalid, "machineConfig: the machine configuration")
	expectStatus(t, s.dryRun(s.body("")), http.StatusOK)
	rec := s.ask(s.body(talosFile(t, "worker")))
	expectStatus(t, rec, http.StatusAccepted)
	if sec := s.secret(); sec == nil || string(sec.Data["operation"]) != s.request().ID {
		t.Errorf("a Secret: %v", sec != nil)
	}
	s.noPlanted(wrong, rec)
}

// TestInstallTalosOwnProfile: a Talos profile of one's own is as a published
// one.
func TestInstallTalosOwnProfile(t *testing.T) {
	s := newTalosSite(t, newEnv(t).client, talosOptions{})
	p := ownProfile(s.ns, "lab", func(p *v1alpha1.MeshiOSProfile) {
		p.Spec.YAML = "os: talos-1.15\ndisks:\n  parts:\n    - {type: image, target: [first], size: all}\n"
	})
	if err := s.client.Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	own := map[string]string{"profile": "lab", "profileSource": "own"}
	expectMessage(t, s.ask(s.body("", own)), http.StatusUnprocessableEntity, CodeInvalid,
		"machineConfig: is required: Talos needs a machine configuration, as talosctl gen config writes one for each kind of machine")
	expectStatus(t, s.ask(s.body(talosFile(t, "worker"), own)), http.StatusAccepted)
	if got := decode[OSProfile](t, s.as("s-alice", http.MethodGet, "/api/v1/osprofiles/"+s.ns+"/lab", nil)); !got.Installable || got.Reason != "" || got.KeepReason == "" {
		t.Errorf("the profile %+v", got)
	}
}
