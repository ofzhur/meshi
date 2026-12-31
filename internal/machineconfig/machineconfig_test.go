// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package machineconfig

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr/funcr"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apifield "k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostsecret"
	"github.com/ofzhur/meshi/internal/secrets"
)

const (
	hostName   = "robot-main-2345678"
	secretName = hostName + "-install"
	hostUID    = "uid-of-the-host"
	// id is the operation of the tests' install, and later that of another
	// one after it.
	id    = "5e0a1b2c3d4e5f60"
	later = "77aa88bb99cc00dd"
)

// file is a machine configuration with secrets that no error may hold.
func file(t *testing.T) []byte {
	t.Helper()
	cluster, err := installtest.NewTalos("worker")
	if err != nil {
		t.Fatal(err)
	}
	config, err := cluster.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// noSecret fails for a text with the planted secret of a file in it.
func noSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, planted := range []string{installtest.PlantedToken, base64.StdEncoding.EncodeToString([]byte(installtest.PlantedToken))} {
		if strings.Contains(text, planted) {
			t.Errorf("%s holds a secret of the file: %s", what, text)
		}
	}
}

// host is one with an install that waits; change makes another of it.
func host(change ...func(*v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: hostName, UID: hostUID}}
	asks(id)(h)
	for _, f := range change {
		f(h)
	}
	return h
}

// asks has the host's annotation ask for the install with this ID; "" for none.
func asks(id string) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Annotations = nil
		if id != "" {
			req := v1alpha1.OperationRequest{ID: id, Action: v1alpha1.ActionInstall, Params: map[string]string{v1alpha1.ParamProfile: "talos-1.15", v1alpha1.ParamHostname: "web-01"}}
			h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
		}
	}
}

// last gives the host a last operation.
func last(id string, state v1alpha1.OperationState) func(*v1alpha1.MeshiHost) {
	return func(h *v1alpha1.MeshiHost) {
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: id, Action: v1alpha1.ActionInstall, State: state}
	}
}

// made is the Secret that meshi makes for the operation id of the host.
func made(id string, config []byte, change ...func(*corev1.Secret)) *corev1.Secret {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: secretName, UID: "uid-of-the-secret", Labels: hostsecret.Labels(host()),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: hostName, UID: hostUID}}},
		Data: map[string][]byte{v1alpha1.InstallSecretConfig: config, v1alpha1.InstallSecretOperation: []byte(id)},
	}
	for _, f := range change {
		f(sec)
	}
	return sec
}

func byHand(s *corev1.Secret)        { s.Labels, s.OwnerReferences = nil, nil }
func ownerless(s *corev1.Secret)     { s.OwnerReferences = nil }
func ofAnEarlier(s *corev1.Secret)   { s.OwnerReferences[0].UID = "an-earlier-one" }
func ofMeshiItself(s *corev1.Secret) { s.Labels[secrets.LabelSystemSecret] = "true" }

// newStore is a store with these objects, which is asked through funcs.
func newStore(t *testing.T, funcs interceptor.Funcs, objects ...client.Object) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, v1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(funcs).WithObjects(objects...).Build()
}

// stored is the ID that the Secret in the store is for; "none" without one.
func stored(t *testing.T, c client.Reader) string {
	t.Helper()
	sec, err := hostsecret.Read(t.Context(), c, host(), secretName)
	if err != nil {
		t.Fatal(err)
	}
	if sec == nil {
		return "none"
	}
	return string(sec.Data[v1alpha1.InstallSecretOperation])
}

// failing is a store that reads nothing, for the reason err.
func failing(err error) interceptor.Funcs {
	return interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
		return err
	}}
}

// TestSecretKinds: each Secret that may be there under the name, as Check, Load
// and Tidy take it.
func TestSecretKinds(t *testing.T) {
	config := file(t)
	for _, tt := range []struct {
		name    string
		sec     *corev1.Secret
		refused bool   // by Check
		loads   bool   // by Load, for the operation id
		left    string // after Tidy, while the host asks for id
		ended   string // and once id has ended
	}{
		{name: "none", left: "none", ended: "none"},
		{name: "this install's", sec: made(id, config), loads: true, left: id, ended: "none"},
		{name: "another install's", sec: made(later, config), left: "none", ended: "none"},
		{name: "an earlier host's", sec: made(id, config, ofAnEarlier), left: "none", ended: "none"},
		{name: "without an owner", sec: made(id, config, ownerless), left: "none", ended: "none"},
		{name: "made by hand for this install", sec: made(id, config, byHand), refused: true, loads: true, left: id, ended: id},
		{name: "made by hand for another", sec: made(later, config, byHand), refused: true, left: later, ended: later},
		{name: "one meshi writes for itself", sec: made(id, config, ofMeshiItself), refused: true, left: id, ended: id},
		{name: "without a file", sec: made(id, nil), left: id, ended: "none"},
		{name: "without an operation", sec: made("", config), left: "none", ended: "none"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			objects := []client.Object{host()}
			if tt.sec != nil {
				objects = append(objects, tt.sec)
			}
			c := newStore(t, interceptor.Funcs{}, objects...)
			if err := Check(t.Context(), c, host()); tt.refused != errors.Is(err, hostsecret.ErrNotManaged) || !tt.refused && err != nil {
				t.Errorf("Check: %v", err)
			} else if tt.refused && err.Error() != "the Secret "+secretName+" was not made by meshi: change it there, or delete it" {
				t.Errorf("Check: %v", err)
			}
			got, err := Load(t.Context(), c, host(), id)
			if tt.loads && (err != nil || string(got) != string(config)) || !tt.loads && (got != nil || !errors.Is(err, ErrGone)) {
				t.Errorf("Load: %d bytes, %v", len(got), err)
			}
			if got, err := Load(t.Context(), c, host(), ""); got != nil || !errors.Is(err, ErrGone) {
				t.Errorf("Load without an ID: %d bytes, %v", len(got), err)
			}
			if err := Tidy(t.Context(), c, c, host()); err != nil || stored(t, c) != tt.left {
				t.Errorf("Tidy left %s: %v", stored(t, c), err)
			}
			objects[0] = host(asks(""), last(id, v1alpha1.OperationSucceeded))
			if tt.sec != nil {
				tt.sec.ResourceVersion = ""
			}
			c = newStore(t, interceptor.Funcs{}, objects...)
			if err := Tidy(t.Context(), c, c, host()); err != nil || stored(t, c) != tt.ended {
				t.Errorf("Tidy left %s after the end: %v", stored(t, c), err)
			}
		})
	}
}

// TestTidyNeeds: the Secret stays for as long as its install waits or runs, by
// what the store says of the host and not by the caller's copy.
func TestTidyNeeds(t *testing.T) {
	config := file(t)
	for _, tt := range []struct {
		name string
		now  *v1alpha1.MeshiHost
		want string
	}{
		{"asked for", host(), id},
		{"asked for, and running", host(last(id, v1alpha1.OperationRunning)), id},
		{"cancelled, and cleaning up", host(asks(""), last(id, v1alpha1.OperationRunning)), id},
		{"not started, as the record says", host(asks(""), last(id, v1alpha1.OperationPending)), id},
		{"running, and another one waits", host(asks(later), last(id, v1alpha1.OperationRunning)), id},
		{"failed, and another one waits", host(asks(later), last(id, v1alpha1.OperationFailed)), "none"},
		{"withdrawn", host(asks("")), "none"},
		{"a request that nobody can read", host(func(h *v1alpha1.MeshiHost) { h.Annotations[v1alpha1.AnnotationOperation] = "{" }), "none"},
		{"no host", nil, id}, // it goes with the host
	} {
		objects := []client.Object{made(id, config)}
		if tt.now != nil {
			objects = append(objects, tt.now)
		}
		c := newStore(t, interceptor.Funcs{}, objects...)
		if err := Tidy(t.Context(), c, c, host()); err != nil || stored(t, c) != tt.want {
			t.Errorf("%s: Tidy left %s: %v", tt.name, stored(t, c), err)
		}
	}
}

// TestReadFails: a store that does not answer is no missing file.
func TestReadFails(t *testing.T) {
	why := apierrors.NewServiceUnavailable("the store is away")
	c := newStore(t, failing(why), host())
	_, err := Load(t.Context(), c, host(), id)
	for what, err := range map[string]error{"Check": Check(t.Context(), c, host()), "Load": err, "Tidy": Tidy(t.Context(), c, c, host())} {
		if !apierrors.IsServiceUnavailable(err) || errors.Is(err, ErrGone) || errors.Is(err, hostsecret.ErrNotManaged) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// TestPut: what Put makes of what is there, and of a host whose request is
// another one by now.
func TestPut(t *testing.T) {
	config := file(t)
	for _, tt := range []struct {
		name string
		now  *v1alpha1.MeshiHost
		sec  *corev1.Secret
		err  error
		left string
	}{
		{name: "nothing there", now: host(), left: id},
		{name: "the record is there already", now: host(asks(""), last(id, v1alpha1.OperationRunning)), left: id},
		{name: "stored before", now: host(), sec: made(id, config), left: id},
		{name: "another file for it", now: host(), sec: made(id, []byte("machine: {}")), left: id},
		{name: "an earlier install's", now: host(), sec: made(later, config), left: id},
		{name: "an earlier host's", now: host(), sec: made(later, config, ofAnEarlier), left: id},
		{name: "without an owner", now: host(), sec: made(later, config, ownerless), left: id},
		{name: "made by hand", now: host(), sec: made(later, config, byHand), err: hostsecret.ErrNotManaged, left: later},
		{name: "made by hand for it", now: host(), sec: made(id, config, byHand), err: hostsecret.ErrNotManaged, left: id},
		{name: "cancelled", now: host(asks("")), err: ErrWithdrawn, left: "none"},
		{name: "ended", now: host(asks(""), last(id, v1alpha1.OperationFailed)), err: ErrWithdrawn, left: "none"},
		{name: "cancelled, and a second install has its own", now: host(asks(later)), sec: made(later, config), err: ErrWithdrawn, left: later},
		{name: "the host is gone", err: ErrWithdrawn, left: "none"},
		{name: "another host of the name, with a copy of the request", now: host(func(h *v1alpha1.MeshiHost) { h.UID = "another-one" }), err: ErrWithdrawn, left: "none"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var objects []client.Object
			if tt.now != nil {
				objects = append(objects, tt.now)
			}
			if tt.sec != nil {
				objects = append(objects, tt.sec)
			}
			c := newStore(t, interceptor.Funcs{}, objects...)
			// (the caller's copy is of the moment of its request)
			if err := Put(t.Context(), c, c, host(), id, config); !errors.Is(err, tt.err) || tt.err == nil && err != nil {
				t.Errorf("Put: %v", err)
			}
			if got := stored(t, c); got != tt.left {
				t.Errorf("there is %s", got)
			}
			if tt.err != nil {
				return
			}
			var sec corev1.Secret
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: secretName}, &sec); err != nil {
				t.Fatal(err)
			}
			if string(sec.Data[v1alpha1.InstallSecretConfig]) != string(config) || len(sec.Data) != 2 || !hostsecret.Managed(&sec, host(), secretName) {
				t.Errorf("the Secret has the labels %v, the owners %v and %d values", sec.Labels, sec.OwnerReferences, len(sec.Data))
			}
			if tt.name != "stored before" && (sec.Immutable == nil || !*sec.Immutable || sec.Type != corev1.SecretTypeOpaque) {
				t.Errorf("the Secret is of the type %q, immutable %v", sec.Type, sec.Immutable)
			}
		})
	}
}

// TestPutAgain: a write that another one was faster than, or whose answer never
// came, is no end; a refusal is one, and quotes nothing.
func TestPutAgain(t *testing.T) {
	config := file(t)
	resource := schema.GroupResource{Resource: "secrets"}
	kind := schema.GroupKind{Kind: "Secret"}
	timeout := fmt.Errorf("reading the answer: %w", context.DeadlineExceeded)
	for _, tt := range []struct {
		name string
		// fails is what the first calls of Create end with, and stores says
		// that they store the Secret all the same.
		fails  []error
		stores bool
		calls  int
		want   string // Put's error
		left   string
	}{
		{name: "stored, and timed out", fails: []error{timeout}, stores: true, calls: 1, left: id},
		{name: "timed out", fails: []error{timeout}, calls: 2, left: id},
		{name: "the API server failed", fails: []error{apierrors.NewInternalError(errors.New("etcd is slow"))}, calls: 2, left: id},
		{name: "another one was faster", fails: []error{apierrors.NewAlreadyExists(resource, secretName), apierrors.NewConflict(resource, secretName, errors.New("changed"))}, calls: 3, left: id},
		{name: "four times", fails: []error{timeout, timeout, timeout, timeout}, calls: 5, left: id},
		{name: "again and again", fails: []error{timeout, timeout, timeout, timeout, timeout}, calls: 5, left: "none",
			want: "making the Secret " + secretName + ": reading the answer: context deadline exceeded"},
		{name: "refused, quoting it", calls: 1, left: "none", fails: []error{apierrors.NewInvalid(kind, secretName, apifield.ErrorList{apifield.Invalid(apifield.NewPath("data"), string(config), "is too long")})},
			want: "making the Secret " + secretName + ": the API server refused it (Invalid)"},
		{name: "forbidden", fails: []error{apierrors.NewForbidden(resource, secretName, errors.New("no"))}, calls: 1, left: "none",
			want: "making the Secret " + secretName + `: secrets "` + secretName + `" is forbidden: no`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				c := newStore(t, interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
					calls++
					if calls > len(tt.fails) {
						return c.Create(ctx, o, opts...)
					}
					if tt.stores {
						if err := c.Create(ctx, o, opts...); err != nil {
							return err
						}
					}
					return tt.fails[calls-1]
				}}, host())
				err := Put(t.Context(), c, c, host(), id, config)
				if tt.want == "" && err != nil || tt.want != "" && (err == nil || err.Error() != tt.want) {
					t.Errorf("Put: %v", err)
				}
				if err != nil {
					noSecret(t, "the error", fmt.Sprintf("%v %+v %q", err, err, err))
				}
				if got := stored(t, c); calls != tt.calls || got != tt.left {
					t.Errorf("after %d calls there is %s", calls, got)
				}
			})
		})
	}
}

// TestPutEnded: an install that ended while its file was stored keeps none, and
// where that cannot be deleted either, the log says so without a word of the
// file.
func TestPutEnded(t *testing.T) {
	config := file(t)
	for _, stuck := range []bool{false, true} {
		var log strings.Builder
		ctx := logf.IntoContext(t.Context(), funcr.New(func(_, args string) { log.WriteString(args + "\n") }, funcr.Options{Verbosity: 10}))
		c := newStore(t, interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				if err := c.Create(ctx, o, opts...); err != nil {
					return err
				}
				var h v1alpha1.MeshiHost
				if err := c.Get(ctx, client.ObjectKeyFromObject(host()), &h); err != nil {
					return err
				}
				h.Annotations = nil
				return c.Update(ctx, &h)
			},
			Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
				if stuck {
					return errors.New("the store is full")
				}
				return c.Delete(ctx, o, opts...)
			},
		}, host())
		if err := Put(ctx, c, c, host(), id, config); err != nil {
			t.Errorf("stuck %v: %v", stuck, err)
		}
		want := map[bool]string{false: "none", true: id}[stuck]
		if got := stored(t, c); got != want || stuck != strings.Contains(log.String(), "may be left over") || stuck != strings.Contains(log.String(), "the store is full") {
			t.Errorf("stuck %v: there is %s, and the log says %s", stuck, got, log.String())
		}
		noSecret(t, "the log", log.String())
	}
}

// TestVolumes: which files give Talos volumes that may lie on another disk than
// its own.
func TestVolumes(t *testing.T) {
	config := string(file(t))
	document := func(kind, more string) string { return "apiVersion: v1alpha1\nkind: " + kind + "\nname: data\n" + more }
	for _, tt := range []struct {
		name, text string
		want       bool
	}{
		{"none", config, false},
		{"disks", strings.Replace(config, "machine:\n", "machine:\n    disks:\n        - device: /dev/sdb\n", 1), true},
		{"no disks", strings.Replace(config, "machine:\n", "machine:\n    disks: []\n", 1), false},
		{"disks that are nothing", strings.Replace(config, "machine:\n", "machine:\n    disks:\n", 1), false},
		{"another key's disks", strings.Replace(config, "cluster:\n", "cluster:\n    disks: [sda]\n", 1), false},
		{"a user volume", config + "---\n" + document("UserVolumeConfig", "provisioning:\n    minSize: 1GiB\n"), true},
		{"a raw volume", config + "---\n" + document("RawVolumeConfig", ""), true},
		{"an existing volume", config + "---\n" + document("ExistingVolumeConfig", ""), true},
		{"a swap volume", config + "---\n" + document("SwapVolumeConfig", ""), true},
		{"before the main one", document("UserVolumeConfig", "") + "---\n" + config, true},
		{"EPHEMERAL on the system disk", config + "---\n" + document("VolumeConfig", "provisioning:\n    maxSize: 50GiB\n"), false},
		{"EPHEMERAL with a disk", config + "---\n" + document("VolumeConfig", "provisioning:\n    diskSelector:\n        match: '!system_disk'\n"), true},
		{"a document of another kind", config + "---\n" + document("HostnameConfig", ""), false},
		{"empty documents", "---\n---\n" + config + "---\n", false},
	} {
		if got := Volumes([]byte(tt.text)); got != tt.want {
			t.Errorf("%s: %v", tt.name, got)
		}
	}
}

// TestWords: what of ump's sentences a person gets to read.
func TestWords(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{errors.New("install: the machine configuration has no machine.type"), "the machine configuration has no machine.type"},
		{fmt.Errorf("%w: Talos takes one disk", install.ErrNotCovered), "Talos takes one disk"},
		{fmt.Errorf("install: %w: no", install.ErrNotCovered), "no"},
		{errors.New("install: a machine configuration (MachineConfig, NetworkFromConfig) is Talos's"), "a machine configuration (MachineConfig, NetworkFromConfig) is Talos's"},
		{errors.New("say that it is right (NetworkFromConfig)"), "say that it is right (networkFromConfig)"},
	} {
		if got := Words(tt.err); got != tt.want {
			t.Errorf("%v: %s", tt.err, got)
		}
	}
	for text, want := range map[string]string{
		"{":                                  "the machine configuration ",
		"apiVersion: v1\nkind: Config\n":     "the machine configuration ",
		"token: " + installtest.PlantedToken: "the machine configuration: ",
	} {
		_, err := install.ReadMachineConfig([]byte(text))
		if err == nil || !strings.HasPrefix(Words(err), want) {
			t.Errorf("%q: %v", text, err)
			continue
		}
		noSecret(t, "ump's sentence", Words(err))
	}
}
