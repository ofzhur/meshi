// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ProviderType is the ump provider type of an ISP account.
//
// +kubebuilder:validation:Enum=hetzner-robot;hetzner-cloud
type ProviderType string

const (
	// ProviderHetznerRobot is Hetzner's dedicated servers (Robot web service).
	ProviderHetznerRobot ProviderType = "hetzner-robot"
	// ProviderHetznerCloud is the servers of a Hetzner Cloud project.
	ProviderHetznerCloud ProviderType = "hetzner-cloud"
)

// SupportedProviderTypes are the provider types this version of meshi
// takes accounts of, in display order.
var SupportedProviderTypes = []ProviderType{ProviderHetznerRobot, ProviderHetznerCloud}

// SecretReference names a Secret in the namespace of the object that
// refers to it.
type SecretReference struct {
	// Name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// LocalReference names an object in the same namespace.
type LocalReference struct {
	// Name of the object.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// MeshiAccountSpec is an ISP account whose servers meshi keeps in its
// inventory.
//
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.type) || self.type == oldSelf.type",message="type is immutable"
type MeshiAccountSpec struct {
	// Type is the ump provider type of the account.
	Type ProviderType `json:"type"`

	// CredentialsRef names the Secret, in the account's namespace, whose
	// data keys are the settings of the provider type: login and password
	// for hetzner-robot, token for hetzner-cloud; url overrides the API's
	// base URL (a proxy, a test).
	CredentialsRef SecretReference `json:"credentialsRef"`

	// No "format: duration" on SyncInterval: the API server's check of
	// that format takes values such as 1d that metav1.Duration cannot
	// decode, and one such account would break every typed list and
	// watch of MeshiAccounts. The rule below takes what Go parses only.

	// SyncInterval is how often the account's servers are listed: a Go
	// duration (units h, m, s, ms, us, ns) of at least 1m, e.g. 15m or
	// 1h30m. The
	// default is the manager's (15m). Hetzner Robot allows 200 requests
	// an hour per account; a listing costs one plus one per server.
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:XValidation:rule=`self.matches('^[+]?(([0-9]+([.][0-9]*)?|[.][0-9]+)(ns|us|ms|s|m|h))+$') && duration(self) >= duration('1m')`,message="must be a Go duration of at least 1m (e.g. 15m, 1h30m)"
	// +optional
	SyncInterval *metav1.Duration `json:"syncInterval,omitempty"`

	// Paused stops the account's syncs and its hosts' operations.
	// +optional
	Paused bool `json:"paused,omitempty"`

	// Description is free text for the operators.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Description string `json:"description,omitempty"`

	// HostLabels are put on every MeshiHost of the account, for host
	// selectors: at most 64, each a valid label key and value. Keys
	// under meshi.zhurko.de are meshi's own and refused. A value that is
	// no valid label value is not put on the hosts (and taken off them).
	// Changes reach the hosts with the next sync.
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule=`self.all(k, !k.matches('^([^/]*[.])?meshi[.]zhurko[.]de(/|$)'))`,message="keys under meshi.zhurko.de are meshi's own"
	// +kubebuilder:validation:XValidation:rule=`self.all(k, k.size() <= 317 && k.matches('^([a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$'))`,message="keys must be label keys: an optional DNS subdomain and '/', then at most 63 letters, digits, '-', '_' or '.', beginning and ending with a letter or digit"
	// +kubebuilder:validation:XValidation:rule=`self.all(k, self[k].size() <= 63)`,message="values must be at most 63 characters"
	// +optional
	HostLabels map[string]string `json:"hostLabels,omitempty"`

	// Inspection, when set, lets meshi log in to the account's servers
	// over SSH with a key, a password or both and read what hardware
	// they have (read-only commands: id, uname, nproc, lscpu, lsmem,
	// lsblk, /proc and /sys), and look at what is on their disks, as root
	// and without writing to them. Hosts are inspected on request, and by
	// themselves when Auto is set.
	// +optional
	Inspection *InspectionSpec `json:"inspection,omitempty"`

	// Acquisition, when enabled, has each host of the account examined
	// before it is Available. Absent: hosts are Available once their
	// details were read.
	// +optional
	Acquisition *AcquisitionSpec `json:"acquisition,omitempty"`
}

// InspectionSpec configures the hardware inspection over SSH: meshi logs
// in with the key, the password, or the key first and then the
// password.
//
// +kubebuilder:validation:XValidation:rule="has(self.sshKeyRef) || has(self.passwordRef)",message="give sshKeyRef, passwordRef or both: meshi logs in with a key or a password"
type InspectionSpec struct {
	// SSHKeyRef names a Secret in the account's namespace holding the
	// private key under ssh-privatekey (type kubernetes.io/ssh-auth).
	// +optional
	SSHKeyRef *SecretReference `json:"sshKeyRef,omitempty"`

	// PasswordRef names a Secret in the account's namespace holding the
	// login password under password (type kubernetes.io/basic-auth, or
	// Opaque). With a key as well, meshi tries the key first. A password
	// is sent only to a server whose host key an earlier inspection
	// recorded, unless PasswordToNewHostKey is set.
	// +optional
	PasswordRef *SecretReference `json:"passwordRef,omitempty"`

	// PasswordToNewHostKey lets meshi send the password to a server
	// whose host key it has not recorded yet, trusting the key it sees
	// first. Someone between meshi and the server at that first
	// connection gets the password. Off: such a server gets no password
	// (the key, when there is one, is still tried). It also lets meshi
	// trust the first host key a rescue system of Hetzner Cloud shows,
	// which Hetzner Cloud does not report: acquire-rescue and install need
	// it there, and send no password. The setting
	// rescue.trustFirstHostKey of spec.acquisition allows that alone.
	// +optional
	PasswordToNewHostKey bool `json:"passwordToNewHostKey,omitempty"`

	// User is the login name; root by default.
	// +kubebuilder:default=root
	// +optional
	User string `json:"user,omitempty"`

	// Port is the SSH port; 22 by default.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +kubebuilder:default=22
	// +optional
	Port int32 `json:"port,omitempty"`

	// Auto has the sync worker ask for an inspection of every host of
	// the account whose hardware no inspection has read yet: listed,
	// powered on, with an IPv4 address and its details read, not
	// archived, not claimed, not held, not waiting for its acquisition
	// (which reads the hardware too), with no operation asked for, and not
	// within an hour of a failed inspection. A server that was there when
	// the account's acquisition was turned on it leaves to people until
	// somebody has looked at it. Acquisitions do not depend on it.
	// +optional
	Auto bool `json:"auto,omitempty"`

	// RegisterKey has the sync worker keep the public half of the key at the
	// ISP (Hetzner Robot's key management, a Hetzner Cloud project's SSH
	// keys), so that it can be chosen for new servers: each sync registers it
	// when it is not there. Off, only a rescue boot registers it. Without
	// SSHKeyRef it does nothing.
	// +optional
	RegisterKey bool `json:"registerKey,omitempty"`
}

// MeshiAccountStatus is what the last syncs of the account found.
type MeshiAccountStatus struct {
	// ObservedGeneration is the generation of the spec the last sync
	// worked from.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions: Ready (credentials resolved, the provider built, and
	// the provider did not refuse the credentials) and Synced (the last
	// sync went through).
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// LastSyncTime is when the last successful listing finished.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// LastSyncAttempt is when the last listing, successful or not, finished.
	// +optional
	LastSyncAttempt *metav1.Time `json:"lastSyncAttempt,omitempty"`

	// LastSyncError is the error of the last sync, at most 4096 bytes;
	// empty when it went through.
	// +optional
	LastSyncError string `json:"lastSyncError,omitempty"`

	// LastSyncRequest is the value of the sync-requested annotation the
	// last sync answered.
	// +optional
	LastSyncRequest string `json:"lastSyncRequest,omitempty"`

	// Hosts is the number of servers the last successful listing found.
	// +optional
	Hosts int32 `json:"hosts,omitempty"`

	// Capabilities are what ump says the account's provider can do
	// (inventory, describe, rename, rdns, power, rescue, hardware).
	// +optional
	Capabilities []string `json:"capabilities,omitempty"`

	// SSH is the account's SSH key as the sync worker last read it from
	// the Secret spec.inspection.sshKeyRef names: its public half and
	// fingerprints, for display; never the private half. Absent when the
	// account names no key Secret.
	// +optional
	SSH *AccountSSH `json:"ssh,omitempty"`

	// Acquisition is where the account's acquisition is. Only the sync
	// worker writes it.
	// +optional
	Acquisition *AccountAcquisitionStatus `json:"acquisition,omitempty"`

	// KeysAtISP are the public keys meshi registered at the ISP, oldest
	// first: Robot's key management, a Hetzner Cloud project's SSH keys. A
	// sync registers the account's key there with
	// spec.inspection.registerKey, and a rescue boot without it too, where
	// the ISP does not have it yet. They stay at the ISP after the account
	// has another key; meshi does not look whether they are still there. At
	// most 16 (MaxKeysAtISP); the oldest go. The sync worker and the host
	// controller write it.
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	// +optional
	KeysAtISP []KeyAtISP `json:"keysAtISP,omitempty"`
}

// MaxKeysAtISP is how many keys status.keysAtISP keeps; the oldest go
// first.
const MaxKeysAtISP = 16

// KeyAtISP is a public key meshi registered at the account's ISP.
type KeyAtISP struct {
	// FingerprintMD5 is the key's MD5 fingerprint (aa:bb:...), by which
	// Hetzner knows it.
	// +kubebuilder:validation:MaxLength=64
	FingerprintMD5 string `json:"fingerprintMD5"`
	// FingerprintSHA256 is the key's SHA256 fingerprint (SHA256:...).
	// +kubebuilder:validation:MaxLength=64
	// +optional
	FingerprintSHA256 string `json:"fingerprintSHA256,omitempty"`
	// Name is the key's name at the ISP: meshi-<namespace>-<account>- and
	// the first 8 hex digits of its MD5 fingerprint. A key that meshi
	// registered before its names had the digits is without them.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Name string `json:"name,omitempty"`
	// RegisteredAt is when meshi recorded it.
	// +optional
	RegisteredAt *metav1.Time `json:"registeredAt,omitempty"`
}

// AccountSSH is the public half of an account's SSH key, or why it
// could not be read.
type AccountSSH struct {
	// PublicKey is the public key as one authorized_keys line: type,
	// base64 and the comment meshi:<namespace>/<account>.
	// +optional
	PublicKey string `json:"publicKey,omitempty"`

	// FingerprintSHA256 is the key's SHA256 fingerprint (SHA256:...).
	// +optional
	FingerprintSHA256 string `json:"fingerprintSHA256,omitempty"`

	// FingerprintMD5 is the key's MD5 fingerprint (aa:bb:...), as Hetzner
	// Robot shows keys.
	// +optional
	FingerprintMD5 string `json:"fingerprintMD5,omitempty"`

	// Generated says that meshi made the key: the Secret is
	// <account>-ssh, managed by meshi for the account, and the
	// meshi.zhurko.de/ssh-key annotation says generated with this key's
	// fingerprint.
	// +optional
	Generated bool `json:"generated,omitempty"`

	// Message says why the key could not be read: the Secret is not
	// there, is one meshi writes for itself, has no ssh-privatekey, or
	// holds no usable key. Empty when it was read.
	// +optional
	Message string `json:"message,omitempty"`

	// AtISP is what the last sync found out about this key at the ISP.
	// Absent while no sync has looked, and with registerKey off.
	// +optional
	AtISP *SSHKeyAtISP `json:"atISP,omitempty"`
}

// SSHKeyAtISP is an account's key at its ISP, as the sync worker last found
// it or tried to register it (spec.inspection.registerKey).
type SSHKeyAtISP struct {
	// Name is the key's name at the ISP; empty: the ISP does not have
	// it, as far as meshi knows.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Name string `json:"name,omitempty"`
	// Message says why the last look or the registration failed; empty
	// when it went through.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Message string `json:"message,omitempty"`
}

// MeshiAccount is an ISP account (a Hetzner Robot web service user, a
// Hetzner Cloud project) whose servers meshi lists into its inventory as
// MeshiHosts.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:path=meshiaccounts,scope=Namespaced,categories=cluster-api;meshi,shortName=macct
// +kubebuilder:metadata:labels="cluster.x-k8s.io/provider=infrastructure-meshi"
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.type`
// +kubebuilder:printcolumn:name="Hosts",type=integer,JSONPath=`.status.hosts`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Synced",type=string,JSONPath=`.status.conditions[?(@.type=="Synced")].status`
// +kubebuilder:printcolumn:name="Last Sync",type=date,JSONPath=`.status.lastSyncTime`
// +kubebuilder:printcolumn:name="Paused",type=boolean,JSONPath=`.spec.paused`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type MeshiAccount struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// +required
	Spec   MeshiAccountSpec   `json:"spec"`
	Status MeshiAccountStatus `json:"status,omitempty"`
}

// MeshiAccountList is a list of MeshiAccounts.
//
// +kubebuilder:object:root=true
type MeshiAccountList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MeshiAccount `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MeshiAccount{}, &MeshiAccountList{})
}
