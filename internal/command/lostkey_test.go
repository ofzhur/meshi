// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/secrets"
)

// lostValue is in every secret of the tests below.
const lostValue = "planted-lost-value-4711"

// secretOf is a Secret with the value lostValue at each of the keys.
func secretOf(namespace, name string, labels map[string]string, keys ...string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: labels}, Data: map[string][]byte{}}
	for _, k := range keys {
		s.Data[k] = []byte(lostValue)
	}
	return s
}

// ownSecret is one that meshi writes for itself.
func ownSecret(item string) *corev1.Secret {
	s := secretOf("meshi", secrets.KubernetesSecretName(item), map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}, "value")
	s.Annotations = map[string]string{secrets.AnnotationSystemItem: item}
	return s
}

func account(name string, change func(a *v1alpha1.MeshiAccount)) *v1alpha1.MeshiAccount {
	a := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}}
	a.Spec.Type = v1alpha1.ProviderHetznerRobot
	a.Spec.CredentialsRef.Name = name + "-credentials"
	change(a)
	return a
}

func hostOf(account, id string, change func(h *v1alpha1.MeshiHost)) *v1alpha1.MeshiHost {
	h := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: v1alpha1.HostName(account, id)}}
	h.Spec.AccountRef.Name, h.Spec.ServerID = account, id
	change(h)
	return h
}

// create makes an object with its status.
func create(t *testing.T, c client.Client, o client.Object) {
	t.Helper()
	want := o.DeepCopyObject().(client.Object)
	if err := c.Create(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if _, plain := o.(*corev1.Secret); plain {
		return
	}
	want.SetResourceVersion(o.GetResourceVersion())
	want.SetUID(o.GetUID())
	if err := c.Status().Update(t.Context(), want); err != nil {
		t.Fatal(err)
	}
}

// fleet puts one of everything that has a secret into the database, and
// what has none beside it.
func (s *site) fleet() {
	t := s.t
	managed := func(account string) map[string]string {
		return map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: account}
	}
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	s.store(func(c client.Client) {
		for _, o := range []client.Object{
			account("robot-main", func(a *v1alpha1.MeshiAccount) {
				a.Annotations = map[string]string{v1alpha1.AnnotationSSHKey: v1alpha1.SSHKeyGenerated + " SHA256:placeholder"}
				a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "robot-main-ssh"}, PasswordRef: &v1alpha1.SecretReference{Name: "robot-main-ssh-password"}}
				a.Status.KeysAtISP = []v1alpha1.KeyAtISP{{FingerprintMD5: "aa:bb", Name: "meshi-default-robot-main-aabb0000"}}
			}),
			secretOf("default", "robot-main-credentials", managed("robot-main"), "login", "password"),
			secretOf("default", "robot-main-ssh", managed("robot-main"), v1alpha1.SSHPrivateKey),
			secretOf("default", "robot-main-ssh-password", managed("robot-main"), "password"),
			// two accounts with one Secret
			account("cloud-a", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Type, a.Spec.CredentialsRef.Name = v1alpha1.ProviderHetznerCloud, "shared-token"
			}),
			account("cloud-b", func(a *v1alpha1.MeshiAccount) {
				a.Spec.Type, a.Spec.CredentialsRef.Name, a.Spec.Paused = v1alpha1.ProviderHetznerCloud, "shared-token", true
			}),
			secretOf("default", "shared-token", nil, "token"),
			// one whose Secret was missing before
			account("robot-old", func(*v1alpha1.MeshiAccount) {}),

			hostOf("robot-main", "1001", func(h *v1alpha1.MeshiHost) {
				h.Spec.Login = &v1alpha1.HostLogin{User: "root", Port: 22, Auth: v1alpha1.LoginPassword, HostKey: "SHA256:" + strings.Repeat("A", 43)}
			}),
			secretOf("default", v1alpha1.HostLoginSecretName("robot-main-1001"), managed("robot-main"), "password"),
			hostOf("robot-main", "1002", func(h *v1alpha1.MeshiHost) {
				h.Status.Provider = v1alpha1.ProviderInfo{ServerName: "db-1"}
				h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Since: now}
			}),
			hostOf("cloud-a", "1003", func(h *v1alpha1.MeshiHost) {
				h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: "install", StartedAt: &now}
			}),
			// neither needs what is lost
			hostOf("robot-old", "1004", func(h *v1alpha1.MeshiHost) {
				h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Since: now}
				h.Status.LastOperation = &v1alpha1.OperationStatus{ID: "1", Action: v1alpha1.ActionInstall, State: v1alpha1.OperationRunning, Step: "install", StartedAt: &now}
			}),
		} {
			create(t, c, o)
		}
		for name, change := range map[string]func(u *authv1alpha1.MeshiUser){
			"alice": func(u *authv1alpha1.MeshiUser) {
				u.Status.Password = &authv1alpha1.PasswordStatus{ChangedAt: &now}
				u.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true, EnrolledAt: &now}
				u.Status.State = authv1alpha1.UserActive
			},
			"bob": func(u *authv1alpha1.MeshiUser) {
				u.Status.Password = &authv1alpha1.PasswordStatus{ChangedAt: &now}
				u.Status.State = authv1alpha1.UserActive
			},
			"carol": func(*authv1alpha1.MeshiUser) {},
		} {
			user(t, c, name, change)
		}
		uid := func(name string) types.UID {
			var u authv1alpha1.MeshiUser
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: name}, &u); err != nil {
				t.Fatal(err)
			}
			return u.UID
		}
		for _, item := range []string{secrets.UserItem(uid("alice")), secrets.UserItem(uid("bob")), secrets.ResetItem(uid("bob")), secrets.ItemBootstrap, secrets.ItemKeyring, secrets.UserItem("somebody-deleted")} {
			create(t, c, ownSecret(item))
		}
	})
	s.want(0, `.*made a new Secret.*`, `secret.set`, lostValue, "secret", "set", "meshi-idp-corp", "client-secret")
	s.want(0, `.*added a key.*`, `secret.set`, lostValue, "secret", "set", "meshi-idp-corp", "ca.pem")
}

// The lines about what fleet has and somebody enters again.
const lostList = `  account default/cloud-a: the credentials at the ISP\n` +
	`  account default/cloud-b \(paused\): the credentials at the ISP\n` +
	`  account default/robot-main: the credentials at the ISP, the SSH key that meshi made, the SSH password\n` +
	`  host default/robot-main-1001: the password of its own login\n` +
	`  user alice: the password, the authenticator app, the recovery codes\n` +
	`  user bob: the password, a one-time password\n` +
	`  secret meshi/meshi-idp-corp, from 'meshi secret set': ca\.pem, client-secret\n`

// And the ones about what nobody enters again.
const lostOthers = `  the first administrator's one-time password\n` +
	`  the keys of the sessions: whoever is signed in has to sign in again\n` +
	`  the secret meshi/meshi-auth-users-somebody-deleted, which nothing uses any more\n`

// TestDatabaseForgetKey: the command says by name what is lost before it
// does anything, deletes that and nothing else, and says what to do then.
func TestDatabaseForgetKey(t *testing.T) {
	s := newSite(t)
	s.fleet()
	id, keyFile := s.keyID(), s.file("meshi.db.key")
	revisions := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		s.store(func(c client.Client) {
			var accounts v1alpha1.MeshiAccountList
			var users authv1alpha1.MeshiUserList
			if err := errors.Join(c.List(t.Context(), &accounts), c.List(t.Context(), &users)); err != nil {
				t.Fatal(err)
			}
			for _, a := range accounts.Items {
				out[a.Name] = a.ResourceVersion
			}
			for _, u := range users.Items {
				out[u.Name] = u.ResourceVersion
			}
		})
		return out
	}
	before := revisions()

	// A name that leads nowhere is a wrong one, and no database is made there.
	s.want(1, "", `^meshi database forget-key: there is no database \S+/none\.db: name the one that meshi uses\n$`, "", "database", "forget-key", "--yes", "--database=sqlite:"+s.file("none.db"))
	if made, err := filepath.Glob(s.file("none*")); err != nil || len(made) != 0 {
		t.Errorf("there is %v (%v)", made, err)
	}

	// The key is there.
	s.want(1, "", `^meshi database forget-key: the key is not lost: the key file \S+/meshi\.db\.key has every key that the database needs, the key `+id+`\.`, "", "database", "forget-key", "--yes")
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		stop := s.start()
		s.want(1, "", `^meshi database forget-key: meshi runs on the database \S+: stop it first, as this deletes secrets that it uses\. `+
			`It has opened them with a key from the file \S+/meshi\.db\.key: look there first, the key may not be lost\n$`, "", "database", "forget-key", "--yes")
		stop()
	}

	// Another key file is named, and then there is none.
	other := filepath.Join(t.TempDir(), "other.key")
	if err := os.WriteFile(other, []byte(strings.Repeat("A", 43)+"=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.want(1, "", `^meshi database forget-key: the key is not lost: the database needs the key `+id+`, and the file \S+/meshi\.db\.key has it: name it with --database-key-file`, "", "database", "forget-key", "--yes", "--database-key-file="+other)
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	s.want(1, "", `^meshi database forget-key: the key file \S+/other\.key is not the one of this database: it has the key \w{8}, and the database needs the key `+id+`\.`, "", "database", "forget-key", "--yes", "--database-key-file="+other)

	// What somebody is told who has not said yes.
	s.want(1, "", `^The database \S+/meshi\.db needs the key `+id+`, and there is no key file \S+/meshi\.db\.key\.\n`+
		`First look for a copy of the file [^\n]*\n`+
		`Without the key, nobody can read these any more:\n`+lostList+lostOthers+
		`In the rescue system, [^\n]*: default/robot-main-1002 \(db-1\)\.\n`+
		`With an operation under way, [^\n]*: default/cloud-a-1003\.\n`+
		`meshi database forget-key: nothing has changed\. With --yes, what is listed above is deleted \(12 secrets\), and has to be entered anew\. `+
		`Everything else stays: 4 accounts, 4 hosts, 3 users\. A copy of the database until now is kept beside it\n$`,
		"", "database", "forget-key")
	if left := s.beside(); !slices.Equal(left, []string{"meshi.db", "meshi.db.lock"}) {
		t.Errorf("without --yes there is %q", left)
	}

	out := s.want(0, `12 secrets have been deleted, which nobody could open without the key `+id+`\. Everything else is as it was: 4 accounts, 4 hosts, 3 users\.\n`+
		`The database until now is kept as \S+/meshi\.db\.before-\w+\. If the key turns up, [^\n]*\n`+
		`The new key \w{8} is in the file \S+/meshi\.db\.key\. Keep a copy of that file now, in another place than the backups of the database\.\n`+
		`Start meshi, and enter these anew:\n`+lostList+
		`Users: [^\n]*'meshi token show admin'\.\n`+
		`Accounts, in the UI: [^\n]*\n`+
		`The ISP still has these public keys [^\n]*: meshi-default-robot-main-aabb0000\.\n`+
		`Hosts with a login of their own, [^\n]*\n`+
		`Secrets: 'meshi secret set NAME KEY < file'\.\n`+
		`In the rescue system, [^\n]*: default/robot-main-1002 \(db-1\)\. [^\n]*\n`+
		`With an operation under way: default/cloud-a-1003\. [^\n]*\n`,
		`^\{[^\n]*"event":"database\.key\.forgotten","outcome":"success",`+byWhom+`,"source":\{\},"target":\{"kind":"Database","name":"\S+/meshi\.db"\},"reason":"meshi database forget-key","details":\{"kept":"\S+/meshi\.db\.before-\w+","keyID":"`+id+`","newKeyID":"\w{8}","secrets":"12"\}\}\n$`,
		"", "database", "forget-key", "--yes")
	if made := regexp.MustCompile(`The new key (\w{8}) `).FindStringSubmatch(out); made == nil || made[1] == id {
		t.Errorf("the new key is %v", made)
	}

	asked := map[string]bool{}
	s.store(func(c client.Client) {
		var left corev1.SecretList
		var accounts v1alpha1.MeshiAccountList
		var hosts v1alpha1.MeshiHostList
		var users authv1alpha1.MeshiUserList
		if err := errors.Join(c.List(t.Context(), &left), c.List(t.Context(), &accounts), c.List(t.Context(), &hosts), c.List(t.Context(), &users)); err != nil {
			t.Fatal(err)
		}
		if len(left.Items) != 0 || len(accounts.Items) != 4 || len(hosts.Items) != 4 {
			t.Errorf("there are %d secrets, %d accounts and %d hosts", len(left.Items), len(accounts.Items), len(hosts.Items))
		}
		for _, a := range accounts.Items {
			asked[a.Name] = a.Annotations[v1alpha1.AnnotationSyncRequested] != ""
		}
		for _, h := range hosts.Items {
			if h.Name == "robot-main-1002" && (h.Status.Waiting == nil || h.Status.Waiting.State != v1alpha1.WaitingReady) {
				t.Errorf("the host in the rescue system: %+v", h.Status.Waiting)
			}
			if h.Name == "robot-main-1001" && h.Spec.Login == nil {
				t.Error("the host has lost its login")
			}
		}
		for _, u := range users.Items {
			if u.Status.Password != nil || u.Status.MFA != nil {
				t.Errorf("the user %s still has a password (%v) or a second factor (%v)", u.Name, u.Status.Password, u.Status.MFA)
			}
		}
	})
	if !asked["robot-main"] || !asked["cloud-a"] || !asked["cloud-b"] || asked["robot-old"] {
		t.Errorf("asked for a sync are %v", asked)
	}
	for name, now := range revisions() {
		if lost := !slices.Contains([]string{"robot-old", "carol"}, name); lost == (now == before[name]) {
			t.Errorf("%s has lost something: %v; its revision was %s and is %s", name, lost, before[name], now)
		}
	}
	s.want(0, `.*alice +NoCredentials .*bob +NoCredentials .*`, `^$`, "", "user", "list")

	// Once more: nothing is lost now.
	s.want(0, `The database \S+/meshi\.db holds no secrets, so it has lost none\. Nothing has changed\.\n`, `^$`, "", "database", "forget-key", "--yes")
	if left := s.beside(); len(left) != 4 { // the database, its lock and key, and one copy
		t.Errorf("beside the database is %q", left)
	}

	// The key turns up: with it beside the new one everything is back.
	kept, err := filepath.Glob(s.file("meshi.db.before-*"))
	if err != nil || len(kept) != 1 {
		t.Fatalf("kept are %v (%v)", kept, err)
	}
	// The restore keeps a database too, and may do it in the same second.
	was := s.file("was.db")
	if err := os.Rename(kept[0], was); err != nil {
		t.Fatal(err)
	}
	made, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, append(made, key...), 0o600); err != nil {
		t.Fatal(err)
	}
	s.want(0, `.*is now what is in the backup.*`, `database.restored`, "", "database", "restore", was, "--yes")
	s.store(func(c client.Client) {
		var got corev1.Secret
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "robot-main-credentials"}, &got); err != nil || string(got.Data["password"]) != lostValue {
			t.Errorf("with the key, the account's password has %d bytes (%v)", len(got.Data["password"]), err)
		}
	})
	if strings.Contains(s.said.String(), lostValue) || strings.Contains(s.said.String(), strings.TrimSpace(string(key))) {
		t.Error("a secret or the key is in what the commands say, or in the audit log")
	}
}

// beside are the files whose names begin with the database's.
func (s *site) beside() []string {
	s.t.Helper()
	files, err := filepath.Glob(s.file("meshi.db*"))
	if err != nil {
		s.t.Fatal(err)
	}
	for i := range files {
		files[i] = filepath.Base(files[i])
	}
	return files
}

// TestDatabaseForgetOneKey: the list has what one of two keys has sealed,
// and the key file stays as it is.
func TestDatabaseForgetOneKey(t *testing.T) {
	s := newSite(t)
	keyFile := s.file("meshi.db.key")
	s.want(0, `.*`, `secret.set`, lostValue, "secret", "set", "first", "value")
	lost := s.keyID()
	first, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	// The way of a person who has given the database a new key by hand: a
	// line before the old one, which seals from now on.
	if err := os.WriteFile(keyFile, append([]byte(strings.Repeat("A", 43)+"=\n"), first...), 0o600); err != nil {
		t.Fatal(err)
	}
	s.want(0, `.*`, `secret.set`, lostValue, "secret", "set", "second", "value")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("A", 43)+"=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.want(1, "", `^The database \S+ needs the key `+lost+`, which is not in the key file \S+\.\n.*any more:\n  secret meshi/first, from 'meshi secret set': value\nmeshi database forget-key: nothing has changed\. With --yes, what is listed above is deleted \(1 secret\)[^\n]*stays: [^\n]*1 secret\.`,
		"", "database", "forget-key")
	s.want(0, `1 secret has been deleted, .*\nThe key file \S+/meshi\.db\.key stays as it is: it has the key of the other secrets\.\nStart meshi, .*  secret meshi/first, .*`, `"event":"database\.key\.forgotten"`, "", "database", "forget-key", "--yes")
	if b, err := os.ReadFile(keyFile); err != nil || !bytes.Equal(b, []byte(strings.Repeat("A", 43)+"=\n")) {
		t.Errorf("the key file has changed (%v)", err)
	}
	s.store(func(c client.Client) {
		var got corev1.Secret
		if err := c.Get(context.WithoutCancel(t.Context()), client.ObjectKey{Namespace: "meshi", Name: "second"}, &got); err != nil || string(got.Data["value"]) != lostValue {
			t.Errorf("the other Secret has %d bytes (%v)", len(got.Data["value"]), err)
		}
	})
}

// TestForgetKeyOfInstall: an install of Talos that waits or runs has lost its
// machine configuration, which nobody enters again: its host is named, with
// what to do, and so is the Secret of an install that has ended.
func TestForgetKeyOfInstall(t *testing.T) {
	s := newSite(t)
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	installOf := func(id string, state v1alpha1.OperationState) *v1alpha1.OperationStatus {
		return &v1alpha1.OperationStatus{ID: id, Action: v1alpha1.ActionInstall, State: state, Step: v1alpha1.StepRunInstaller, StartedAt: &now}
	}
	configOf := func(host string) *corev1.Secret {
		return secretOf("default", v1alpha1.HostInstallSecretName(host), map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelHost: host}, v1alpha1.InstallSecretConfig, v1alpha1.InstallSecretOperation)
	}
	s.store(func(c client.Client) {
		for _, o := range []client.Object{
			account("robot-main", func(*v1alpha1.MeshiAccount) {}),
			// one that runs, with a login that is lost too
			hostOf("robot-main", "2001", func(h *v1alpha1.MeshiHost) {
				h.Spec.Login = &v1alpha1.HostLogin{User: "root", Port: 22, Auth: v1alpha1.LoginPassword, HostKey: "SHA256:" + strings.Repeat("A", 43)}
				h.Status.LastOperation = installOf("1", v1alpha1.OperationRunning)
			}),
			secretOf("default", v1alpha1.HostLoginSecretName("robot-main-2001"), map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelHost: "robot-main-2001"}, "password"),
			configOf("robot-main-2001"),
			// one that waits
			hostOf("robot-main", "2002", func(h *v1alpha1.MeshiHost) {
				req := v1alpha1.OperationRequest{ID: "2", Action: v1alpha1.ActionInstall, RequestedAt: now.Time,
					Params: map[string]string{v1alpha1.ParamProfile: "talos-1.15", v1alpha1.ParamHostname: "web-02"}}
				h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
			}),
			configOf("robot-main-2002"),
			// and one that has ended, also where something else waits by now
			hostOf("robot-main", "2003", func(h *v1alpha1.MeshiHost) {
				req := v1alpha1.OperationRequest{ID: "3", Action: v1alpha1.ActionReboot, RequestedAt: now.Time}
				h.Annotations = map[string]string{v1alpha1.AnnotationOperation: req.String()}
				h.Status.LastOperation = installOf("1", v1alpha1.OperationFailed)
			}),
			configOf("robot-main-2003"),
		} {
			create(t, c, o)
		}
	})
	if err := os.Remove(s.file("meshi.db.key")); err != nil {
		t.Fatal(err)
	}
	const list = `  host default/robot-main-2001: the password of its own login, the machine configuration of its install\n` +
		`  host default/robot-main-2002: the machine configuration of its install\n`
	s.want(1, "", `any more:\n`+list+`  the secret default/robot-main-2003-install, which nothing uses any more\n`+
		`With an operation under way, which fails unless what it needs is there again in time: default/robot-main-2001, default/robot-main-2002\.\n`+
		`meshi database forget-key: nothing has changed\. With --yes, what is listed above is deleted \(4 secrets\)`, "", "database", "forget-key")
	s.want(0, `4 secrets have been deleted, .*\nStart meshi, and enter these anew:\n`+list+
		`Hosts with a login of their own, in the UI: Change login…\n`+
		`Hosts with an install of Talos: ask for the install again, with the machine configuration\. The one under way fails without it\.\n`+
		`With an operation under way: default/robot-main-2001, default/robot-main-2002\. Look at them first: meshi tries for a while to finish or to undo what it has begun\.\n`,
		`"event":"database\.key\.forgotten"`, "", "database", "forget-key", "--yes")
	if strings.Contains(s.said.String(), lostValue) {
		t.Error("a secret is in what the commands say, or in the audit log")
	}
}

// TestForgetKeyOfReset: a user who has lost the one-time password of a reset
// only keeps the password and the second factor.
func TestForgetKeyOfReset(t *testing.T) {
	s := newSite(t)
	keyFile := s.file("meshi.db.key")
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	var uid types.UID
	s.store(func(c client.Client) {
		user(t, c, "alice", func(u *authv1alpha1.MeshiUser) {
			u.Status.Password = &authv1alpha1.PasswordStatus{ChangedAt: &now}
			u.Status.MFA = &authv1alpha1.MFAStatus{TOTP: true, EnrolledAt: &now}
			u.Status.State = authv1alpha1.UserActive
		})
		var u authv1alpha1.MeshiUser
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: "alice"}, &u); err != nil {
			t.Fatal(err)
		}
		uid = u.UID
		create(t, c, ownSecret(secrets.UserItem(uid)))
	})
	first, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, append([]byte(strings.Repeat("A", 43)+"=\n"), first...), 0o600); err != nil {
		t.Fatal(err)
	}
	s.store(func(c client.Client) { create(t, c, ownSecret(secrets.ResetItem(uid))) })
	if err := os.WriteFile(keyFile, first, 0o600); err != nil {
		t.Fatal(err)
	}
	s.want(0, `1 secret has been deleted, .*\n  user alice: a one-time password\n.*`, `"event":"database\.key\.forgotten"`, "", "database", "forget-key", "--yes")
	s.want(0, `.*alice +Active .*`, `^$`, "", "user", "list")
	s.store(func(c client.Client) {
		var u authv1alpha1.MeshiUser
		var own corev1.Secret
		if err := errors.Join(c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: "alice"}, &u),
			c.Get(t.Context(), client.ObjectKey{Namespace: "meshi", Name: secrets.KubernetesSecretName(secrets.UserItem(uid))}, &own)); err != nil {
			t.Fatal(err)
		}
		if u.Status.Password == nil || u.Status.MFA == nil || !u.Status.MFA.TOTP || string(own.Data["value"]) != lostValue {
			t.Errorf("alice has the password %v, the second factor %v, and %d bytes of them", u.Status.Password, u.Status.MFA, len(own.Data["value"]))
		}
	})
}

// TestForgetKeyUnread: a file that may have the key by its name, and that
// this user may not read, is named before anything is asked.
func TestForgetKeyUnread(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("this process may read everything")
	}
	s := newSite(t)
	s.want(0, `.*`, `secret.set`, lostValue, "secret", "set", "meshi-idp-corp", "client-secret")
	id := s.keyID()
	if err := errors.Join(os.Remove(s.file("meshi.db.key")), os.WriteFile(s.file("old-key"), []byte("x"), 0)); err != nil {
		t.Fatal(err)
	}
	s.want(1, "", `^The database \S+ needs the key `+id+`, [^\n]*\nFirst look [^\n]*\n`+
		`One of these may have it too, and this command cannot read them: open \S+/old-key: permission denied\.\n`+
		`Without the key, nobody can read these any more:\n`, "", "database", "forget-key")
}

// TestForgetKeyOfBackup: when only a backup is left, and not its key, a
// person puts it in the place of the database. What restore refuses then
// works, and nothing of the backup itself changes.
func TestForgetKeyOfBackup(t *testing.T) {
	s := newSite(t)
	s.fleet()
	id, backup := s.keyID(), filepath.Join(t.TempDir(), "backup.db")
	s.want(0, `Wrote the backup .*`, `^$`, "", "database", "backup", backup)
	was, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range s.beside() {
		if err := os.Remove(s.file(name)); err != nil {
			t.Fatal(err)
		}
	}
	s.want(1, "", `cannot be restored, and nothing has changed: .*see 'meshi help database forget-key'\n$`, "", "database", "restore", backup, "--yes")
	if err := os.WriteFile(s.file("meshi.db"), was, 0o600); err != nil {
		t.Fatal(err)
	}
	s.want(0, `12 secrets have been deleted, which nobody could open without the key `+id+`\. .*4 accounts, 4 hosts, 3 users\..*`, `"event":"database\.key\.forgotten"`, "", "database", "forget-key", "--yes")
	s.want(0, `.*It is in order\.\n`, `^$`, "", "database", "check")
	if b, err := os.ReadFile(backup); err != nil || !bytes.Equal(b, was) {
		t.Errorf("the backup has changed (%v)", err)
	}
}

// TestForgetOnlySecrets: a database that has nothing but lost Secrets.
func TestForgetOnlySecrets(t *testing.T) {
	s := newSite(t)
	s.want(0, `.*`, `secret.set`, lostValue, "secret", "set", "meshi-idp-corp", "client-secret")
	if err := os.Remove(s.file("meshi.db.key")); err != nil {
		t.Fatal(err)
	}
	s.want(1, "", `Everything else stays\. A copy `, "", "database", "forget-key")
	s.want(0, `1 secret has been deleted, .* Everything else is as it was\.\n.*`, `"event":"database\.key\.forgotten"`, "", "database", "forget-key", "--yes")
}
