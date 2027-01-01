// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authtest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/manager"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/testenv"
)

// talosFile is a machine configuration for a machine of the cluster, with
// every secret that a real one has, and one in a comment. Each of them must not
// leak, nor the file: as it is, within a text of JSON, and in base64, by itself
// and as the part of the file that it is. What meshi quotes of a wrong value
// ends before the first of them.
func (in *installation) talosFile(cluster *installtest.Talos) (file, token string) {
	in.t.Helper()
	base, err := cluster.MachineConfig()
	if err != nil {
		in.t.Fatal(err)
	}
	file = "# " + strings.Repeat("a machine configuration, ", 6) + "as talosctl gen config writes it\n# note\n" + string(base)
	words := map[string]string{}
	put := func(label, old, text string) string {
		word := in.sentinel(label, strings.ReplaceAll(label, " ", "-"))
		words[label] = word
		was := file
		if file = strings.Replace(file, old, strings.ReplaceAll(text, "WORD", word), 1); file == was {
			in.t.Fatalf("the machine configuration has no place for the %s", label)
		}
		return word
	}
	put("word in a comment", "# note\n", "# WORD\n")
	token = put("machine token", installtest.PlantedToken, "WORD")
	put("bootstrap token", installtest.PlantedToken, "WORD")
	const name = "    clusterName: example\n"
	put("cluster secret", name, name+"    secret: WORD\n")
	put("secretbox secret", name, name+"    secretboxEncryptionSecret: WORD\n")
	put("key of the cluster's authority", name, name+"    ca:\n        crt: \"\"\n        key: WORD\n")
	put("key of the service accounts", name, name+"    serviceAccount:\n        key: WORD\n")
	if _, key, ok := strings.Cut(file, "key: \""); ok {
		words["key of the machines' authority"], _, _ = strings.Cut(key, "\"")
	}
	whole := base64.StdEncoding.EncodeToString([]byte(file))
	for label, word := range words {
		at := strings.Index(file, word)
		in.secret(label, word, base64.StdEncoding.EncodeToString([]byte(word)), whole[(at+2)/3*4:(at+len(word))/3*4])
	}
	quoted, _ := json.Marshal(file)
	in.secret("whole machine configuration", file, whole, strings.Trim(string(quoted), `"`))
	return file, token
}

// everything is every text in which a word of a machine configuration could
// be by now: what the leak check of every test searches, the metrics, and each
// object of each kind in the namespaces of the installation. Of the Secrets it
// has the values as they are, but for the machine configuration in one of the
// names in places: that is the place for it, as long as its install waits or runs.
// In the same way own, a secret of the test's account, is left out of a Secret's
// values.
func (in *installation) everything(r *replica, own string, places []string) map[string]string {
	in.t.Helper()
	src := in.leakSources()
	code, metrics, err := plainGet(r.metrics + "/metrics")
	if err != nil || code != http.StatusOK || !strings.Contains(metrics, "meshi_") {
		in.t.Errorf("the metrics: %d %v", code, err)
	}
	src["the metrics"] = metrics

	lists := []client.ObjectList{&corev1.EventList{}, &eventsv1.EventList{}, &coordinationv1.LeaseList{}}
	scheme := in.client.Scheme()
	// A database does not keep the kinds for Cluster API.
	forClusters := []string{"MeshiClusterList", "MeshiMachineList", "MeshiMachineTemplateList"}
	for gvk := range scheme.AllKnownTypes() {
		if gvk.GroupVersion() != v1alpha1.GroupVersion && gvk.GroupVersion() != authv1alpha1.GroupVersion ||
			testenv.OnDatabase() && slices.Contains(forClusters, gvk.Kind) {
			continue
		}
		if o, err := scheme.New(gvk); err != nil {
			in.t.Fatal(err)
		} else if list, ok := o.(client.ObjectList); ok {
			lists = append(lists, list)
		}
	}
	if len(lists) < 3+7 {
		in.t.Errorf("only %d kinds of objects are looked at", len(lists))
	}
	// (the client must not log what it reads)
	ctx := logr.NewContext(context.Background(), logr.Discard())
	for _, ns := range append([]string{in.ns}, in.inv...) {
		for _, list := range lists {
			if err := in.client.List(ctx, list, client.InNamespace(ns)); err != nil {
				in.t.Fatalf("listing %T: %v", list, err)
			}
			raw, err := json.Marshal(list)
			if err != nil {
				in.t.Fatal(err)
			}
			src[fmt.Sprintf("a %T of %s", list, ns)] = string(raw)
		}
		var secrets corev1.SecretList
		if err := in.client.List(ctx, &secrets, client.InNamespace(ns)); err != nil {
			in.t.Fatal(err)
		}
		for i := range secrets.Items {
			sec := &secrets.Items[i]
			var text strings.Builder
			for key, value := range sec.Data {
				if key != v1alpha1.InstallSecretConfig || !slices.Contains(places, sec.Name) {
					fmt.Fprintf(&text, "%s: %s\n", key, strings.ReplaceAll(string(value), own, "..."))
				}
			}
			sec.Data = nil
			raw, err := json.Marshal(sec)
			if err != nil {
				in.t.Fatal(err)
			}
			src["the Secret "+sec.Name] = text.String() + string(raw)
		}
	}
	return src
}

// TestLeakMachineConfig installs Talos with a machine configuration that has
// a planted word in each of its secrets: on one server the install goes
// through, on one it fails while the installer writes, and on one somebody
// cancels it. Before that it sends the file in every wrong way: one that
// cannot be right, by somebody who may not install, to a host with a Secret in
// the way, as a parameter, as the confirmation and as an OS profile, in a body
// that ends in the middle of it; and to a store that refuses the Secret and
// quotes it, and to one at which meshi panics. After each of them, and after each
// install, no word of the file is in an answer, the log, the audit log, the
// metrics, a request to the ISP or to ump's storage, an object or a file of the
// database; and none is stored in the end.
func TestLeakMachineConfig(t *testing.T) {
	needEnv(t)
	t.Parallel()
	in := newInstallation(t, "leak-config")
	in.metrics = true
	inv := in.inv[0]

	type server struct {
		id          int64
		address     string
		srv         *installtest.Machine
		file, token string
		name, host  string // the host, and its path in the API
	}
	through, fails, cancelled := &server{id: 52000091}, &server{id: 52000092}, &server{id: 52000093}
	servers := []*server{through, fails, cancelled}
	cloudToken := in.sentinel("cloud token", "cloud-token")
	var listed []fakehetzner.CloudServer
	for i, s := range servers {
		s.address = fmt.Sprintf("198.51.100.%d", 91+i)
		s.name = v1alpha1.HostName("config-cloud", fmt.Sprint(s.id))
		s.host = "/api/v1/hosts/" + inv + "/" + s.name
		listed = append(listed, fakehetzner.CloudServer{ID: s.id, Name: fmt.Sprintf("config-%d", i), Type: "cx22", Location: "nbg1", IPv4: s.address, Image: "debian-12"})
	}
	cloud := fakehetzner.NewCloud(cloudToken, listed)
	cloud.SetActionDuration(0)
	for _, s := range servers {
		cluster, err := installtest.NewTalos("controlplane")
		if err != nil {
			t.Fatal(err)
		}
		s.file, s.token = in.talosFile(cluster)
		o := installtest.Options{
			Address: s.address, BootTime: 20 * time.Millisecond, ImageVersion: controller.DefaultRescueVersion, RunTime: 50 * time.Millisecond, Talos: cluster,
		}
		switch s {
		case fails:
			o.Install = installtest.Fail
		case cancelled:
			o.RunTime = time.Hour
		}
		if s.srv, err = installtest.Start(o); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.srv.Close() })
		if err := cloud.SetMachine(s.id, s.srv); err != nil {
			t.Fatal(err)
		}
	}
	// before the leak check, which a cleanup registered earlier runs
	t.Cleanup(func() { in.secret("root password of a rescue system", cloud.RescuePasswords()...) })
	unseen := func(string, string) {}
	in.providerURLs = map[v1alpha1.ProviderType]string{v1alpha1.ProviderHetznerCloud: in.recordRequests(cloud, unseen)}
	storage := in.recordRequests(osprofiletest.New(), unseen)
	a := in.startReplica("a", func(o *manager.Options) {
		o.UmpStorage = storage
		*o = o.WithTesting(manager.Testing{
			SkipNameValidation: true, AuthConfigInterval: 100 * time.Millisecond, PasswordHash: cheapHash,
			Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				for _, s := range servers {
					if strings.HasPrefix(addr, s.address+":") {
						return s.srv.Dial(ctx, network, addr)
					}
				}
				return nil, fmt.Errorf("a test connects to %s", addr)
			},
		})
	})
	expect(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/accounts", map[string]any{
		"namespace": inv, "name": "config-cloud", "type": "hetzner-cloud", "credentials": map[string]string{"token": cloudToken},
		"inspection": map[string]any{"passwordToNewHostKey": true},
		// the hosts are Available without a login
		"acquisition": map[string]any{"enabled": false},
	}), http.StatusCreated)

	var places []string
	for _, s := range servers {
		places = append(places, v1alpha1.HostInstallSecretName(s.name))
	}
	look := func(after string) {
		t.Helper()
		in.search(in.everything(a, cloudToken, places))
		in.checkDatabase("")
		if t.Failed() {
			t.Fatalf("after %s", after)
		}
	}
	type operation struct{ ID, State, Step, Progress, Message string }
	last := func(s *server) (op operation) {
		t.Helper()
		var h struct{ LastOperation *operation }
		if in.bearer(a, in.adminToken, http.MethodGet, s.host, nil).decode(t, &h); h.LastOperation != nil {
			op = *h.LastOperation
		}
		return op
	}
	// decides has somebody decide to erase the disks, whatever they hold, and
	// returns what the install names of it
	decides := func(s *server) string {
		t.Helper()
		var plan struct{ Hash, ResourceVersion string }
		wish := func(more map[string]any) map[string]any {
			more["way"], more["allow"] = "erase", "anything"
			return more
		}
		// refused while meshi refreshes the host, or tidies up after an operation
		eventually(t, "the decision for "+s.name, time.Minute, func() error {
			got := in.bearer(a, in.adminToken, http.MethodPost, s.host+"/disks/plan", wish(map[string]any{}))
			if got.code != http.StatusOK {
				return fmt.Errorf("%v", got)
			}
			got.decode(t, &plan)
			got = in.bearer(a, in.adminToken, http.MethodPut, s.host+"/disks/decision", wish(map[string]any{
				"hash": plan.Hash, "resourceVersion": plan.ResourceVersion, "confirm": s.name,
			}))
			if got.code != http.StatusOK {
				return fmt.Errorf("%v", got)
			}
			return nil
		})
		return plan.Hash
	}
	body := func(s *server, decision string, change func(body map[string]any, params map[string]string)) map[string]any {
		params := map[string]string{"profile": "talos-1.15", "hostname": "web-01", "decision": decision}
		out := map[string]any{"action": "install", "confirm": s.name, "params": params, "machineConfig": s.file}
		if change != nil {
			change(out, params)
		}
		return out
	}
	// asks sends an install and checks its answer; while the host has another
	// operation to end, it asks again
	asks := func(s *server, token, query string, body map[string]any, code int, says string) *answer {
		t.Helper()
		var got *answer
		eventually(t, says, time.Minute, func() error {
			got = in.bearer(a, token, http.MethodPost, s.host+"/actions"+query, body)
			in.record(fmt.Sprint(got.hdr))
			if got.code != code || !strings.Contains(got.body, says) {
				return fmt.Errorf("want %d %s: %v", code, says, got)
			}
			return nil
		})
		return got
	}
	starts := func(s *server, decision string) (id string) {
		t.Helper()
		var op struct{ Operation operation }
		asks(s, in.adminToken, "", body(s, decision, nil), http.StatusAccepted, `"operation"`).decode(t, &op)
		return op.Operation.ID
	}
	ends := func(s *server, id string) operation {
		t.Helper()
		var op operation
		eventuallyEvery(t, "the install "+id, 5*time.Minute, 500*time.Millisecond, func() error {
			if op = last(s); op.ID != id || op.State != "Succeeded" && op.State != "Failed" {
				return fmt.Errorf("last operation %s", in.mask(fmt.Sprintf("%+v", op)))
			}
			return nil
		})
		return op
	}
	// stored says whether a machine configuration is kept for a host
	stored := func(s *server) bool {
		t.Helper()
		var list corev1.SecretList
		if err := in.client.List(logr.NewContext(context.Background(), logr.Discard()), &list, client.InNamespace(inv)); err != nil {
			t.Fatal(err)
		}
		for i := range list.Items {
			if list.Items[i].Name == v1alpha1.HostInstallSecretName(s.name) {
				return true
			}
		}
		return false
	}
	nothingStored := func(s *server) {
		t.Helper()
		eventually(t, "the machine configuration of "+s.name+" deleted", time.Minute, func() error {
			if stored(s) {
				return fmt.Errorf("it is there")
			}
			return nil
		})
	}

	t.Log("checks that start nothing, of a file that is right and of wrong ones")
	s := through
	decision := decides(s)
	got := asks(s, in.adminToken, "?dryRun=true", body(s, decision, nil), http.StatusOK, `"endpoint"`)
	if want := `{"machineConfig":{"type":"controlplane","cluster":"example","endpoint":"https://192.0.2.10:6443","volumes":false}}`; strings.TrimSpace(got.body) != want {
		t.Errorf("the check says %s, want %s", in.mask(got.body), want)
	}
	look("a check")
	wrongType := in.sentinel("value of a wrong type of machine", "wrong-type")
	wrong := []struct{ what, file, says string }{
		{"a wrong type", strings.Replace(s.file, "type: controlplane", "type: "+wrongType, 1), "machine.type is neither controlplane nor worker"},
		{"a wrong key", strings.Replace(s.file, "    token: "+s.token, "    tokens: "+s.token, 1), "machine.token is missing or empty"},
		{"a list for a text", strings.Replace(s.file, "    token: "+s.token, "    token: ["+s.token+"]", 1), "machine.token"},
		{"a file that ends in a secret", s.file[:strings.Index(s.file, "key: \"")+40], "machineConfig"},
		{"a tab", strings.Replace(s.file, "    token: ", "\ttoken: ", 1), "machineConfig"},
		{"two of a key", s.file + "cluster:\n    token: " + s.token + "\n", "machineConfig"},
	}
	for _, w := range wrong {
		if w.file == s.file {
			t.Fatalf("%s: the file is the right one", w.what)
		}
		for _, query := range []string{"?dryRun=true", ""} {
			asks(s, in.adminToken, query, body(s, decision, func(b map[string]any, _ map[string]string) { b["machineConfig"] = w.file }), http.StatusUnprocessableEntity, w.says)
		}
	}
	look("wrong files")

	t.Log("requests that are refused, with the file in the place for it and elsewhere")
	asks(s, in.viewerToken, "", body(s, decision, nil), http.StatusForbidden, "")
	asks(s, in.viewerToken, "?dryRun=true", body(s, decision, nil), http.StatusForbidden, "")
	for _, param := range []string{"profile", "machineConfig", "hostname", "decision", "networkFromConfig"} {
		asks(s, in.adminToken, "", body(s, decision, func(b map[string]any, params map[string]string) {
			params[param] = s.file
			delete(b, "machineConfig")
		}), http.StatusUnprocessableEntity, "params")
		asks(s, in.viewerToken, "", body(s, decision, func(_ map[string]any, params map[string]string) { params[param] = s.file }), http.StatusForbidden, "")
	}
	asks(s, in.adminToken, "", body(s, decision, func(b map[string]any, _ map[string]string) { b["confirm"] = s.file }), http.StatusUnprocessableEntity, "confirm: ")
	asks(s, in.adminToken, "", body(s, decision, func(_ map[string]any, params map[string]string) { params["profile"] = "ubuntu-24.04" }), http.StatusUnprocessableEntity, "only Talos takes a machine configuration")
	asks(s, in.adminToken, "", body(s, decision, func(b map[string]any, _ map[string]string) { b["action"] = "refresh"; delete(b, "params") }), http.StatusUnprocessableEntity, "only install takes one")
	failed(t, in.bearer(a, in.adminToken, http.MethodPost, "/api/v1/osprofiles", map[string]any{"namespace": inv, "name": "config", "yaml": s.file}))
	look("requests that are refused")

	t.Log("a body that ends in the middle of the file")
	raw, err := json.Marshal(body(s, decision, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, end := range []int{bytes.Index(raw, []byte(s.token)) + len(s.token)/2, len(raw) - 1} {
		req, err := http.NewRequest(http.MethodPost, a.api+s.host+"/actions", bytes.NewReader(raw[:end]))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+in.adminToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusBadRequest {
			t.Errorf("a body cut at %d: %d %s, %v", end, resp.StatusCode, in.mask(string(answer)), err)
		}
		in.record(fmt.Sprint(resp.Header) + string(answer))
	}
	look("a body that is cut")

	t.Log("a Secret of that name that somebody made by hand")
	ctx := context.Background()
	byHand := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: inv, Name: v1alpha1.HostInstallSecretName(s.name)}, StringData: map[string]string{"note": "by hand"}}
	if err := in.client.Create(ctx, byHand); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"?dryRun=true", ""} {
		asks(s, in.adminToken, query, body(s, decision, nil), http.StatusConflict, "was not made by meshi: change it there, or delete it")
	}
	if err := in.client.Delete(ctx, byHand); err != nil {
		t.Fatal(err)
	}
	look("a Secret made by hand")

	t.Log("a store that refuses the Secret and quotes it")
	inBase64 := base64.StdEncoding.EncodeToString([]byte(s.file))
	quote := s.file + " " + inBase64
	for _, no := range []struct {
		code         int
		reason       metav1.StatusReason
		text, logged string
	}{
		{http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, "Secret is invalid: data: Invalid value: " + quote, "Invalid"},
		{http.StatusForbidden, metav1.StatusReasonForbidden, `admission webhook "secrets.example.com" denied the request: ` + quote, "Forbidden"},
		// many webhooks write their text into the reason
		{http.StatusForbidden, metav1.StatusReason(quote), `admission webhook "secrets.example.com" denied the request: ` + quote, "HTTP 403"},
		{http.StatusInternalServerError, metav1.StatusReasonInternalError, `Internal error occurred: failed calling webhook "secrets.example.com": failed to call webhook: an error on the server ("cannot handle ` + quote + `") has prevented the request from succeeding`, "InternalError"},
	} {
		refuses := func(req *http.Request) *http.Response {
			resp := storeAnswer(req, no.code, no.reason, no.text)
			// a webhook may warn as well, whatever it decides
			resp.Header.Set("Warning", `299 - "the Secret holds `+inBase64+`"`)
			return resp
		}
		decision = decides(s)
		a.wire.makesSecret.Store(&refuses)
		asks(s, in.adminToken, "", body(s, decision, nil), http.StatusInternalServerError, "the machine configuration could not be stored, and the install was cancelled: ask again")
		a.wire.makesSecret.Store(nil)
		in.waitLog("the API server refused it (" + no.logged + ")")
	}
	look("a store that refuses it")

	t.Log("a panic while the Secret is made")
	panics := func(*http.Request) *http.Response { panic("a test's panic") }
	decision = decides(s)
	a.wire.makesSecret.Store(&panics)
	asks(s, in.adminToken, "", body(s, decision, nil), http.StatusInternalServerError, "the server failed on POST")
	a.wire.makesSecret.Store(nil)
	in.waitLog("API handler panicked")
	// its request stays, as after a crash: without the file it comes to nothing
	eventually(t, "the install without its file cancelled", time.Minute, func() error {
		if got := in.bearer(a, in.adminToken, http.MethodDelete, s.host+"/actions/"+last(s).ID, nil); got.code != http.StatusAccepted {
			return fmt.Errorf("%v", got)
		}
		return nil
	})
	look("a panic")
	for _, s := range servers {
		if n := s.srv.Count("arm"); n != 0 || s.srv.System() != installtest.SystemRunning {
			t.Fatalf("a refused install did something to %s: %v", s.name, s.srv.Effects())
		}
	}

	t.Log("three installs: one goes through, one fails, one is cancelled")
	ids := map[*server]string{}
	for _, s := range servers {
		ids[s] = starts(s, decides(s))
	}
	if !stored(cancelled) {
		t.Error("the machine configuration of an install that runs is not stored")
	}
	in.checkDatabase(v1alpha1.HostInstallSecretName(cancelled.name))
	look("three installs began")
	asks(cancelled, in.adminToken, "", body(cancelled, strings.Repeat("0", 64), nil), http.StatusConflict, "")
	eventuallyEvery(t, "the installer on "+cancelled.name, 5*time.Minute, 500*time.Millisecond, func() error {
		if cancelled.srv.Count("install") == 0 {
			return fmt.Errorf("%s, %+v", cancelled.srv.Effects(), last(cancelled))
		}
		return nil
	})
	look("the installer began")
	expect(t, in.bearer(a, in.adminToken, http.MethodDelete, cancelled.host+"/actions/"+ids[cancelled], nil), http.StatusAccepted)
	for s, want := range map[*server]struct{ state, says string }{
		through:   {"Succeeded", "Talos (v1.15.0) is installed as web-01"},
		fails:     {"Failed", "writing the image failed"},
		cancelled: {"Failed", "cancelled"},
	} {
		if op := ends(s, ids[s]); op.State != want.state || !strings.Contains(op.Message, want.says) {
			t.Errorf("the install on %s %s: %s; want %s: %s", s.name, op.State, in.mask(op.Message), want.state, want.says)
		}
		nothingStored(s)
	}
	// what the test planted reached the installer
	var spec struct {
		Talos struct {
			MachineConfig install.MachineConfig `json:"machine_config"`
		}
	}
	if err := json.Unmarshal(through.srv.Spec(), &spec); err != nil || !strings.Contains(string([]byte(spec.Talos.MachineConfig)), through.token) {
		t.Errorf("the installer did not get the machine configuration: %v", err)
	}
	for _, path := range []string{through.host, through.host + "/disks", fails.host, cancelled.host, "/api/v1/hosts", "/api/v1/accounts/" + inv + "/config-cloud", "/api/v1/summary", "/api/v1/osprofiles"} {
		expect(t, in.bearer(a, in.adminToken, http.MethodGet, path, nil), http.StatusOK)
	}
	in.waitEvent("operation.succeeded of an install", func(e audit.Event) bool {
		return e.Event == audit.OperationSucceeded && e.Details["action"] == v1alpha1.ActionInstall
	})
	// and none of them has a place any more
	places = nil
	look("the ends of three installs")
}
