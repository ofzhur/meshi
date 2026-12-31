// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	authv1alpha1 "github.com/ofzhur/meshi/api/auth/v1alpha1"
	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/controllers"
	"github.com/ofzhur/meshi/internal/hostlogin"
	"github.com/ofzhur/meshi/internal/secrets"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// The kinds that databaseForgetKey reads or counts, as the database names
// them.
const (
	kindAccounts = "meshiaccounts.infrastructure.cluster.x-k8s.io"
	kindHosts    = "meshihosts.infrastructure.cluster.x-k8s.io"
	kindUsers    = "meshiusers.auth.meshi.zhurko.de"
	kindSecrets  = "secrets"
	kindLeases   = "leases.coordination.k8s.io"
)

// forgetWord is what a person types to have a lost key forgotten.
const forgetWord = "forget"

// usesKey is Command.stopped of databaseForgetKey. The running meshi has
// read the key, so the first thing to look at is its key file.
func usesKey(files Files) string {
	text := "this deletes secrets that it uses"
	if files.KeyFile != "" {
		text += fmt.Sprintf(". It has opened them with a key from the file %s: look there first, the key may not be lost", files.KeyFile)
	}
	return text
}

func databaseForgetKey(ctx context.Context, e *Env, c Call, a *Answer) error {
	if e.Postgres != nil {
		return postgresForgetKey(ctx, e, c, a)
	}
	if c.NewKey != "" {
		return errNewKeyHere
	}
	lost, err := e.File.Lost(ctx, e.KeyFile, kindAccounts, kindHosts, kindUsers)
	if err != nil {
		return err
	}
	if len(lost.Keys) == 0 {
		a.line("The database %s holds no secrets, so it has lost none. Nothing has changed.", e.Database)
		if lost.NoKeyFile {
			a.line("There is no key file %s: meshi makes one at its next start.", lost.KeyFile)
		}
		return nil
	}
	l, err := readLosses(lost)
	if err != nil {
		return fmt.Errorf("reading the database %s: %w", e.Database, err)
	}
	if !c.Yes {
		var before Answer
		l.introduce(&before, e.Database)
		return question{
			before: before.Output,
			text: fmt.Sprintf("what is listed above is deleted (%s), and has to be entered anew. Everything else stays%s. A copy of the database until now is kept beside it",
				counted(len(lost.Secrets), "secret"), l.stays()),
			word: forgetWord,
		}
	}
	opts := e.Options
	opts.KeyFile = e.KeyFile
	now := e.Now()
	done, err := e.File.ForgetKey(ctx, opts, now, l.amendments(now)...)
	if done == nil {
		return err
	}
	details := map[string]string{"keyID": strings.Join(done.Keys, ","), "secrets": fmt.Sprint(done.Secrets), "kept": done.Kept}
	if done.New != "" {
		details["newKeyID"] = done.New
	}
	e.Audit.Record(ctx, audit.Event{
		Event: audit.DatabaseKeyForgotten, Outcome: audit.Success, Actor: c.actor(), Target: e.database(), Reason: c.reason(), Details: details,
	})
	a.line("%s deleted, which nobody could open without the key %s. Everything else is as it was%s.", had(done.Secrets, "secret"), strings.Join(done.Keys, " and the key "), l.stays())
	a.line("The database until now is kept as %s. If the key turns up, add it to the key file, in a line of its own, and restore that with 'meshi database restore'. Remove it when you are sure that you need neither.", done.Kept)
	switch {
	case done.New != "":
		a.line("The new key %s is in the file %s. Keep a copy of that file now, in another place than the backups of the database.", done.New, done.KeyFile)
	case err == nil:
		a.line("The key file %s stays as it is: it has the key of the other secrets.", done.KeyFile)
	}
	l.finish(a)
	return err
}

// losses are the lost secrets by what they are for, and what follows from
// each: for people who have only seen them as an account's credentials or
// their own password.
type losses struct {
	lost *sqlstore.Lost
	// onServer says that the database is on a server, and several machines may
	// have a meshi on it.
	onServer bool
	// tokens says that the shared tokens are lost, which are in the database there
	// and in files else.
	tokens bool
	// accounts, hosts and users have lost something, users by their UID.
	accounts []lossOf[*v1alpha1.MeshiAccount]
	hosts    []lossOf[*v1alpha1.MeshiHost]
	users    []lossOf[*authv1alpha1.MeshiUser]
	// others are lines for the secrets of nobody in particular, which nobody
	// enters again.
	others []string
	// given are the ones of 'meshi secret set', with the keys in them.
	given []givenSecret
	// waiting are hosts that wait in the rescue system for a key that goes,
	// and busy those whose operation can go on no more.
	waiting, busy []string
}

// lossOf is an object with what it has lost, each part in words.
type lossOf[T any] struct {
	object T
	what   []string
	// password says of a user that it is not only the one-time password of a
	// reset, sshKey of an account that its SSH key is among them, and login and
	// config of a host that what it logs in with is, or the machine
	// configuration of its install.
	password, sshKey, login, config bool
}

type givenSecret struct {
	name string
	keys []string
}

// readLosses finds out what the Secrets in lost are for. A Secret that two
// accounts name is lost for both.
func readLosses(lost *sqlstore.Lost) (*losses, error) {
	l := &losses{lost: lost}
	gone := map[types.NamespacedName]*corev1.Secret{}
	marked := map[string]*corev1.Secret{} // meshi's own, by what they are
	used := map[*corev1.Secret]bool{}
	for _, o := range lost.Secrets {
		s, err := typed[corev1.Secret](o)
		if err != nil {
			return nil, err
		}
		gone[types.NamespacedName{Namespace: s.Namespace, Name: s.Name}] = s
		if item := s.Annotations[secrets.AnnotationSystemItem]; item != "" && s.Labels[secrets.LabelSystemSecret] == secrets.SystemSecretValue {
			marked[item] = s
		}
	}
	take := func(s *corev1.Secret) bool {
		if s != nil {
			used[s] = true
		}
		return s != nil
	}
	named := func(namespace, name string) bool {
		return take(gone[types.NamespacedName{Namespace: namespace, Name: name}])
	}
	item := func(name string) bool { return take(marked[name]) }
	withoutKey := map[string]bool{} // accounts whose SSH key is lost
	withoutISP := map[string]bool{} // and whose credentials
	for _, o := range lost.Objects[kindAccounts] {
		acct, err := typed[v1alpha1.MeshiAccount](o)
		if err != nil {
			return nil, err
		}
		loss := lossOf[*v1alpha1.MeshiAccount]{object: acct}
		name := acct.Namespace + "/" + acct.Name
		if named(acct.Namespace, acct.Spec.CredentialsRef.Name) {
			loss.what = append(loss.what, "the credentials at the ISP")
			withoutISP[name] = true
		}
		if in := acct.Spec.Inspection; in != nil {
			if in.SSHKeyRef != nil && named(acct.Namespace, in.SSHKeyRef.Name) {
				key := "the SSH key"
				if strings.HasPrefix(acct.Annotations[v1alpha1.AnnotationSSHKey], v1alpha1.SSHKeyGenerated+" ") {
					key += " that meshi made"
				}
				loss.what, loss.sshKey = append(loss.what, key), true
				withoutKey[name] = true
			}
			if in.PasswordRef != nil && named(acct.Namespace, in.PasswordRef.Name) {
				loss.what = append(loss.what, "the SSH password")
			}
		}
		if len(loss.what) > 0 {
			l.accounts = append(l.accounts, loss)
		}
	}
	for _, o := range lost.Objects[kindHosts] {
		h, err := typed[v1alpha1.MeshiHost](o)
		if err != nil {
			return nil, err
		}
		loss := lossOf[*v1alpha1.MeshiHost]{object: h}
		if hostlogin.NeedsSecret(h) && named(h.Namespace, v1alpha1.HostLoginSecretName(h.Name)) {
			what := "the password of its own login"
			if v1alpha1.LoginAuth(h.Spec.Login) == v1alpha1.LoginKey {
				what = "the private key of its own login"
			}
			loss.what, loss.login = append(loss.what, what), true
		}
		if installs(h) && named(h.Namespace, v1alpha1.HostInstallSecretName(h.Name)) {
			loss.what, loss.config = append(loss.what, "the machine configuration of its install"), true
		}
		if len(loss.what) > 0 {
			l.hosts = append(l.hosts, loss)
		}
		account := h.Namespace + "/" + h.Spec.AccountRef.Name
		if v1alpha1.WaitsInRescue(h) && withoutKey[account] {
			l.waiting = append(l.waiting, hostText(h))
		}
		if loss.config || v1alpha1.OperationActive(h) && (withoutKey[account] || withoutISP[account]) {
			l.busy = append(l.busy, hostText(h))
		}
	}
	for _, o := range lost.Objects[kindUsers] {
		u, err := typed[authv1alpha1.MeshiUser](o)
		if err != nil {
			return nil, err
		}
		loss := lossOf[*authv1alpha1.MeshiUser]{object: u}
		if item(secrets.UserItem(u.UID)) {
			loss.what, loss.password = append(loss.what, "the password"), true
			if m := u.Status.MFA; m != nil && m.TOTP {
				loss.what = append(loss.what, "the authenticator app", "the recovery codes")
			}
		}
		if item(secrets.ResetItem(u.UID)) {
			loss.what = append(loss.what, "a one-time password")
		}
		if len(loss.what) > 0 {
			l.users = append(l.users, loss)
		}
	}
	if item(secrets.ItemBootstrap) {
		l.others = append(l.others, "the first administrator's one-time password")
	}
	if item(secrets.ItemKeyring) {
		l.others = append(l.others, "the keys of the sessions: whoever is signed in has to sign in again")
	}
	if l.tokens = item(secrets.ItemTokens); l.tokens {
		l.others = append(l.others, "the shared tokens for the API and the UI: where people sign in with them, the next start of meshi makes new ones")
	}
	for _, o := range lost.Secrets {
		s := gone[types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}]
		_, account := s.Labels[v1alpha1.LabelManagedBy]
		_, system := s.Labels[secrets.LabelSystemSecret]
		switch {
		case used[s]:
		case account || system:
			l.others = append(l.others, fmt.Sprintf("the secret %s/%s, which nothing uses any more", s.Namespace, s.Name))
		default:
			l.given = append(l.given, givenSecret{name: s.Namespace + "/" + s.Name, keys: dataKeys(s)})
		}
	}
	return l, nil
}

// installs says whether an install of a host waits or runs.
func installs(h *v1alpha1.MeshiHost) bool {
	if v := h.Annotations[v1alpha1.AnnotationOperation]; v != "" {
		if req, err := v1alpha1.ParseOperationRequest(v); err == nil && req.Action == v1alpha1.ActionInstall {
			return true
		}
	}
	return v1alpha1.StepsActive(h) && h.Status.LastOperation.Action == v1alpha1.ActionInstall
}

// typed is o as an object of the type T.
func typed[T any](o *unstructured.Unstructured) (*T, error) {
	out := new(T)
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, out); err != nil {
		return nil, fmt.Errorf("%s %s/%s: %w", o.GetKind(), o.GetNamespace(), o.GetName(), err)
	}
	return out, nil
}

// hostText names a host, with its server's name at the ISP.
func hostText(h *v1alpha1.MeshiHost) string {
	text := h.Namespace + "/" + h.Name
	if title := v1alpha1.Title(h); title != h.Name {
		text += " (" + title + ")"
	}
	return text
}

// dataKeys are the names of the values that a Secret had, by who wrote
// them: the values themselves are gone.
func dataKeys(s *corev1.Secret) []string {
	keys := map[string]bool{}
	for _, m := range s.ManagedFields {
		var fields struct {
			Data map[string]any `json:"f:data"`
		}
		if m.FieldsV1 == nil || json.Unmarshal(m.FieldsV1.Raw, &fields) != nil {
			continue
		}
		for f := range fields.Data {
			if key, ok := strings.CutPrefix(f, "f:"); ok {
				keys[key] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(keys))
}

// stays says after a colon how many objects of each kind stay, and nothing
// when there are none.
func (l *losses) stays() string {
	kinds := maps.Clone(l.lost.Kinds)
	kinds[kindSecrets] -= len(l.lost.Secrets)
	delete(kinds, kindLeases)
	for _, n := range kinds {
		if n > 0 {
			return ": " + contents(kinds)
		}
	}
	return ""
}

// list says by name what somebody has to enter again.
func (l *losses) list(a *Answer) {
	for _, loss := range l.accounts {
		paused := ""
		if loss.object.Spec.Paused {
			paused = " (paused)"
		}
		a.line("  account %s/%s%s: %s", loss.object.Namespace, loss.object.Name, paused, strings.Join(loss.what, ", "))
	}
	for _, loss := range l.hosts {
		a.line("  host %s: %s", hostText(loss.object), strings.Join(loss.what, ", "))
	}
	for _, loss := range l.users {
		a.line("  user %s: %s", loss.object.Name, strings.Join(loss.what, ", "))
	}
	for _, s := range l.given {
		a.line("  secret %s, from 'meshi secret set': %s", s.name, cmp.Or(strings.Join(s.keys, ", "), "its value"))
	}
}

// introduce says before anything is done what is lost, and what else it may
// be than a lost key.
func (l *losses) introduce(a *Answer, database string) {
	where := "which is not in the key file " + l.lost.KeyFile
	if l.lost.NoKeyFile {
		where = "and there is no key file " + l.lost.KeyFile
	}
	a.line("The database %s needs the key %s, %s.", database, strings.Join(l.lost.Keys, " and the key "), where)
	if l.onServer {
		a.line("First look for a copy of the file that has it: on every other machine that has or had a meshi on this database, also on one that is switched off, in your backups, on a disk that is not mounted, and where the flag --database-key-file of meshi names one. With that, nothing is lost.")
	} else {
		a.line("First look for a copy of the file that has it: in your backups, on another machine, on a disk that is not mounted, and where the flag --database-key-file of meshi names one. With that, nothing is lost.")
	}
	if l.lost.Led != "" {
		a.line("The meshi on %s has led last, until %s, and has not stopped in order since: look there first.", l.lost.Led, when(l.lost.LedAt))
	}
	if len(l.lost.Unread) > 0 {
		a.line("One of these may have it too, and this command cannot read them: %s.", strings.Join(l.lost.Unread, ", "))
	}
	if len(l.lost.Secrets) == 0 {
		a.line("Nothing is encrypted with the key, so nothing is lost without it. When somebody has just run this command on another machine, it is the new key from there: copy the key file from that machine, and all is well.")
		return
	}
	a.line("Without the key, nobody can read these any more:")
	l.list(a)
	for _, text := range l.others {
		a.line("  %s", text)
	}
	if len(l.waiting) > 0 {
		a.line("In the rescue system, where meshi cannot log in without the account's SSH key: %s.", strings.Join(l.waiting, ", "))
	}
	if len(l.busy) > 0 {
		a.line("With an operation under way, which fails unless what it needs is there again in time: %s.", strings.Join(l.busy, ", "))
	}
}

// finish says after it what to do for each of them.
func (l *losses) finish(a *Answer) {
	start := "Start meshi"
	if l.onServer {
		start = "Then start meshi on every machine"
	}
	if l.tokens {
		defer a.line("Shared tokens: the old ones are gone. Where people sign in with them, the next start makes new ones: 'meshi token show admin'. Else make one for each script that used one: 'meshi token rotate admin' or 'meshi token rotate viewer'.")
	}
	if len(l.accounts)+len(l.hosts)+len(l.users)+len(l.given) == 0 {
		a.line("%s: there is nothing to enter anew.", start)
		return
	}
	a.line("%s, and enter these anew:", start)
	l.list(a)
	if len(l.users) > 0 {
		tokens := " A shared token, where there is one, works as before: 'meshi token show admin'."
		if l.tokens {
			tokens = ""
		}
		a.line("Users: 'meshi user reset-password NAME --reason WHY' for an administrator, who resets the others in the UI.%s", tokens)
	}
	if len(l.accounts) > 0 {
		a.line("Accounts, in the UI: Edit, Rotate credentials, and New key… for an SSH key. Make new credentials at the ISP, and delete the old ones there.")
	}
	if names := l.keysAtISP(); len(names) > 0 {
		a.line("The ISP still has these public keys of the lost ones; delete them there when no server needs them: %s.", strings.Join(names, ", "))
	}
	if slices.ContainsFunc(l.hosts, func(h lossOf[*v1alpha1.MeshiHost]) bool { return h.login }) {
		a.line("Hosts with a login of their own, in the UI: Change login…")
	}
	if slices.ContainsFunc(l.hosts, func(h lossOf[*v1alpha1.MeshiHost]) bool { return h.config }) {
		a.line("Hosts with an install of Talos: ask for the install again, with the machine configuration. The one under way fails without it.")
	}
	if len(l.given) > 0 {
		a.line("Secrets: 'meshi secret set NAME KEY < file'.")
	}
	if len(l.waiting) > 0 {
		a.line("In the rescue system, where meshi cannot log in any more: %s. Once the account has a new SSH key, move them there again.", strings.Join(l.waiting, ", "))
	}
	if len(l.busy) > 0 {
		credentials := ""
		if len(l.accounts) > 0 {
			credentials = ", and enter the account's credentials soon"
		}
		a.line("With an operation under way: %s. Look at them first%s: meshi tries for a while to finish or to undo what it has begun.", strings.Join(l.busy, ", "), credentials)
	}
}

// keysAtISP are the names of the public keys that meshi has registered at
// the ISPs of the accounts whose SSH key is lost.
func (l *losses) keysAtISP() []string {
	var out []string
	for _, loss := range l.accounts {
		if !loss.sshKey {
			continue
		}
		for _, k := range loss.object.Status.KeysAtISP {
			if k.Name != "" && !slices.Contains(out, k.Name) {
				out = append(out, k.Name)
			}
		}
	}
	return out
}

// amendments are what the objects say of the lost secrets, and what has
// meshi say it: a user without a password has none, and may be given one
// without a word about the second factor that is gone too. An account asks
// for a sync at the next start, which says what is missing; the next one of
// its own may be an hour away.
func (l *losses) amendments(now time.Time) []sqlstore.Amendment {
	accounts, users := map[types.UID]bool{}, map[types.UID]bool{}
	for _, loss := range l.accounts {
		accounts[loss.object.UID] = true
	}
	for _, loss := range l.users {
		users[loss.object.UID] = loss.password
	}
	return []sqlstore.Amendment{
		{Kind: kindAccounts, Manager: controllers.FieldManager, Change: func(o *unstructured.Unstructured) error {
			if accounts[o.GetUID()] {
				set := o.GetAnnotations()
				if set == nil {
					set = map[string]string{}
				}
				set[v1alpha1.AnnotationSyncRequested] = now.UTC().Format(time.RFC3339Nano)
				o.SetAnnotations(set)
			}
			return nil
		}},
		{Kind: kindUsers, Status: true, Manager: controllers.FieldManager, Change: func(o *unstructured.Unstructured) error {
			if users[o.GetUID()] {
				unstructured.RemoveNestedField(o.Object, "status", "password")
				unstructured.RemoveNestedField(o.Object, "status", "mfa")
			}
			return nil
		}},
	}
}
