// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"cmp"
	"fmt"
	"slices"
)

// What a host's own login logs in with (HostLogin.Auth).
const (
	// LoginAccountKey: the account's key, with the login's user and port.
	LoginAccountKey = "AccountKey"
	// LoginPassword: the password in the host's login Secret.
	LoginPassword = "Password"
	// LoginKey: the private key in the host's login Secret.
	LoginKey = "Key"
)

// The user and port of a login that names none, a host's own and an
// account's.
const (
	DefaultLoginUser = "root"
	DefaultLoginPort = 22
)

// LoginSecretLogin is the key of a host's login Secret (HostLoginSecretName)
// that says which login the Secret is for (LoginText).
const LoginSecretLogin = "login"

// HostLogin is how meshi logs in to one server's own system, instead of
// the SSH settings of the host's account. It counts as a whole: with the
// account's password and only a port or a host key of the host, whoever may
// change the host would choose where the password goes that opens every
// server of the account. The password or the private key is not in it, but
// in the Secret <host>-login.
//
// +kubebuilder:validation:XValidation:rule="self.auth != 'Password' || (has(self.hostKey) && size(self.hostKey) > 0)",message="a password needs hostKey: it goes only to a host key that somebody confirmed"
type HostLogin struct {
	// User is the login name; root by default.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[^\p{Z}\x00-\x1f\x7f-\x9f]+$`
	// +kubebuilder:default=root
	// +optional
	User string `json:"user,omitempty"`
	// Port is the SSH port; 22 by default.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=22
	// +optional
	Port int32 `json:"port,omitempty"`
	// Auth is what meshi logs in with: AccountKey (the account's key, with
	// this user and port), Password (the password in the Secret
	// <host>-login; the account's key, when it has one, is tried first) or
	// Key (the private key in that Secret, and not the account's).
	// +kubebuilder:validation:Enum=AccountKey;Password;Key
	// +kubebuilder:default=AccountKey
	// +optional
	Auth string `json:"auth,omitempty"`
	// HostKey is the SHA256 fingerprint of the server's SSH host key that
	// somebody confirmed for this login ("SHA256:..."; of a host
	// certificate, the certificate's key). The login goes to no other key. A
	// password needs it; without it, a login with a key trusts the key that
	// the server showed meshi before, or else the first one it shows.
	// +kubebuilder:validation:Pattern=`^(SHA256:[A-Za-z0-9+/]{43})?$`
	// +optional
	HostKey string `json:"hostKey,omitempty"`
}

// HostLoginSecretName is the name of the Secret with the password or the
// private key of a host's own login: <host>-login. The name is fixed, so
// that whoever may change a host cannot have meshi send another Secret of
// the namespace to the server.
func HostLoginSecretName(host string) string { return cutName(host + "-login") }

// LoginAuth is what a host's own login logs in with: LoginAccountKey where
// it does not say.
func LoginAuth(l *HostLogin) string { return cmp.Or(l.Auth, LoginAccountKey) }

// LoginText says which login a host's login Secret is for, in the Secret's
// key LoginSecretLogin: "<auth> <user> <port> <hostKey>", without the last
// word where the login has no host key. meshi sends what a Secret holds to
// no other login, so that whoever may change the host, but not read
// Secrets, cannot have it sent to a user, port or key of their own.
func LoginText(l *HostLogin) string {
	text := fmt.Sprintf("%s %s %d", LoginAuth(l), cmp.Or(l.User, DefaultLoginUser), cmp.Or(l.Port, DefaultLoginPort))
	if l.HostKey != "" {
		text += " " + l.HostKey
	}
	return text
}

// LoginUser is who logs in to a server's own system: the user of the host's
// login; else the administrator of a system meshi installed; else the
// account's user, root by default. The host's login goes first: whoever set
// one on a server that meshi installed knows of something else running there.
func LoginUser(h *MeshiHost, acct *MeshiAccount) string {
	user := ""
	switch in := acct.Spec.Inspection; {
	case h.Spec.Login != nil:
		user = h.Spec.Login.User
	case RunsInstalledSystem(h):
		user = LatestInstall(h).Admin
	case in != nil:
		user = in.User
	}
	return cmp.Or(user, DefaultLoginUser)
}

// LoginPort is the SSH port of a server's own system, in LoginUser's order:
// the port of the host's login; else 22 for a system meshi installed; else
// the account's port, 22 by default.
func LoginPort(h *MeshiHost, acct *MeshiAccount) int {
	var port int32
	switch in := acct.Spec.Inspection; {
	case h.Spec.Login != nil:
		port = h.Spec.Login.Port
	case RunsInstalledSystem(h):
	case in != nil:
		port = in.Port
	}
	return int(cmp.Or(port, DefaultLoginPort))
}

// KnownHostKey is the fingerprint of the host key that a login to a
// server's own system must see; "" when none is known. With a login of the
// host's own it is the key somebody confirmed for it, else the one that
// this login saw last, else the one that the account's login recorded.
// Without one it is the account's alone: a key that only the host's own
// login saw must not get the account's password.
func KnownHostKey(h *MeshiHost) string {
	if h.Spec.Login == nil {
		return recordedKeys(h).HostKey
	}
	return cmp.Or(HostKeys(h)...)
}

// HostKeys are the fingerprints of all the host keys known of a server's
// own system, each once: the one confirmed for the host's login, the one
// that login saw last, the one the account's login recorded. A system that
// shows one of them is the server's own, and not a rescue system. One that
// shows another need not be a rescue system: see SeenHostKeys.
func HostKeys(h *MeshiHost) []string {
	confirmed := ""
	if h.Spec.Login != nil {
		confirmed = h.Spec.Login.HostKey
	}
	return keysOf(confirmed, recordedKeys(h).LoginHostKey, recordedKeys(h).HostKey)
}

// SeenHostKeys are those of HostKeys that a login of meshi's saw. Only they
// can tell that a system is not the server's own: a key that a person
// confirmed and no login saw may be wrong, and a server whose data is
// mounted must not be reset for that.
func SeenHostKeys(h *MeshiHost) []string {
	return keysOf(recordedKeys(h).LoginHostKey, recordedKeys(h).HostKey)
}

// recordedKeys is a host's status.inspection; an empty one where nothing
// was recorded.
func recordedKeys(h *MeshiHost) InspectionStatus {
	if h.Status.Inspection == nil {
		return InspectionStatus{}
	}
	return *h.Status.Inspection
}

// keysOf are the fingerprints that are set, each once, in their order.
func keysOf(keys ...string) []string {
	var out []string
	for _, key := range keys {
		if key != "" && !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// noSSHThere is why meshi logs in to no server that runs a system without SSH
// (RunsWithoutSSH), and what a person does instead.
const noSSHThere = "Talos has no SSH: acquire-rescue restarts the server into the rescue system and looks at it there; " +
	"if another system runs on it by now, set a login of its own"

// NoLogin says why meshi has nothing to log in to a host's server with; ""
// when it has something. Whether the Secrets hold what they should shows
// only at the login. Where the system there has no SSH, what the account has is
// not for whatever answers.
func NoLogin(h *MeshiHost, acct *MeshiAccount) string {
	in, login := acct.Spec.Inspection, h.Spec.Login
	switch {
	case RunsWithoutSSH(h):
		return noSSHThere
	case login != nil && LoginAuth(login) == LoginAccountKey && (in == nil || in.SSHKeyRef == nil):
		return "the host's login uses the account's key, and the account has none"
	case login == nil && (in == nil || in.SSHKeyRef == nil && in.PasswordRef == nil):
		return "the account has no inspection settings (a key or a password for SSH), and the host has no login of its own"
	}
	return ""
}
