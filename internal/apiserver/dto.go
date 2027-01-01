// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/sshkey"
	"github.com/ofzhur/meshi/internal/sshlogin"
)

// The API's objects (docs/api.md). Unknown objects and times are null;
// strings are "", lists [] and maps {}, never null.

// Host is a MeshiHost as the API shows it.
type Host struct {
	Namespace      string            `json:"namespace"`
	Name           string            `json:"name"`
	Account        string            `json:"account"`
	Provider       string            `json:"provider"`
	ServerID       string            `json:"serverID"`
	ServerName     string            `json:"serverName"`
	Kind           string            `json:"kind"`
	Product        string            `json:"product"`
	Location       string            `json:"location"`
	ProviderStatus string            `json:"providerStatus"`
	Arch           string            `json:"arch"`
	IPv4           string            `json:"ipv4"`
	IPv6           string            `json:"ipv6"`
	Power          string            `json:"power"`
	Phase          string            `json:"phase"`
	Maintenance    bool              `json:"maintenance"`
	Description    string            `json:"description"`
	Labels         map[string]string `json:"labels"`
	Hardware       *Hardware         `json:"hardware"`
	// Price is what the host costs: spec.price where it is set (source
	// manual), else the provider's (source provider).
	Price *Price `json:"price"`
	// ProviderPrice is the provider's price (status.price), also where
	// spec.price wins over it.
	ProviderPrice *Price    `json:"providerPrice"`
	Consumer      *Consumer `json:"consumer"`
	// Since is when the server came, a date (YYYY-MM-DD): spec.since
	// where it is set (sinceSource manual), else the UTC date of
	// firstSeen (firstSeen); null without either ("").
	Since       *string    `json:"since"`
	SinceSource string     `json:"sinceSource"`
	FirstSeen   *time.Time `json:"firstSeen"`
	LastSeen    *time.Time `json:"lastSeen"`
	// RemovedAt is when the account's listing lost the server (the Listed
	// condition's change to False); null while it lists it.
	RemovedAt      *time.Time `json:"removedAt"`
	DetailsUpdated *time.Time `json:"detailsUpdated"`
	LastOperation  *Operation `json:"lastOperation"`
	// Acquisition says whether the account's acquisition keeps the host
	// from being Available.
	Acquisition HostAcquisition `json:"acquisition"`
	// Disks is what meshi saw last on the server's disks; null when nobody
	// looked yet.
	Disks *DisksSummary `json:"disks"`
	// Rescue says whether the server waits in the provider's rescue system,
	// or why not; null while nobody ever moved it there or asked for that,
	// where its account does not require it.
	Rescue *HostRescue `json:"rescue"`
	// MoveFailed says why the last acquire-rescue of the host did not go
	// through, while its server waits in no rescue system and nobody asked again;
	// "" for any other, and where somebody cancelled it.
	MoveFailed string `json:"moveFailed"`
	// Archive is the host's archive; null when it is not archived.
	Archive *HostArchive `json:"archive"`
	// Hold is who holds the host as it is, and why; null when nobody
	// does.
	Hold *HostHold `json:"hold"`
	// HistoryAt is the time of the last entry of the host's history
	// (status.history); null without one. A new entry changes it, so a
	// watcher of hosts, whose events carry no history, knows to read the
	// detail again; but times are to the second, and an entry recorded in
	// the same second as the one before leaves it as it was.
	HistoryAt  *time.Time  `json:"historyAt"`
	Conditions []Condition `json:"conditions"`
	CreatedAt  time.Time   `json:"createdAt"`

	// waitsForMove says that Rescue.Before is to be filled in (Server.places).
	waitsForMove bool
}

// HostArchive is a host's spec.archive.
type HostArchive struct {
	Reason     string     `json:"reason"`
	ArchivedBy string     `json:"archivedBy"`
	ArchivedAt *time.Time `json:"archivedAt"`
	// Price is what the host cost when it was archived (its effective
	// price then); an archive written without one (with kubectl) shows
	// the effective price now.
	Price *Price `json:"price"`
	// Since is when the server came, as of the archive (YYYY-MM-DD); as
	// Price, else the effective date now. null without either.
	Since       *string `json:"since"`
	SinceSource string  `json:"sinceSource"`
}

// HostRescue is where a host's server is, seen from the provider's rescue
// system: what its status.waiting says, without the keys of that system and
// those of the server's own, and the move that is asked for or under way.
type HostRescue struct {
	// State is Ready, Moving, NoAnswer or NotThere (v1alpha1.InRescueStates),
	// and Message what holds. Where the host's account requires that its
	// servers wait there, the condition InRescue says the same.
	State   string `json:"state"`
	Message string `json:"message"`
	// Runs says of a server that is NotThere whether it may run a rescue system
	// all the same: Rescue, Unknown, Leaving or one a later meshi wrote; "" for
	// any other.
	Runs string `json:"runs"`
	// Since is since when the state holds, ReadyAt when the rescue system last
	// let meshi in, to about half an hour.
	Since   *time.Time `json:"since"`
	ReadyAt *time.Time `json:"readyAt"`
	// By is who moved the server there, or took it out; "" where nobody asked
	// for it, and meshi where it moves the server back by itself.
	By string `json:"by"`
	// Returns are the times at which meshi began to move the server back by
	// itself after it restarted, the oldest first: the last three. It does so at
	// most three times within 24 hours.
	Returns []time.Time `json:"returns"`
	// Undecided says of a server that restarted while it waited, and whose
	// account has it wait there, that meshi has yet to say whether it moves the
	// server back.
	Undecided bool `json:"undecided"`
	// OwnSystemKnown says whether meshi knows a host key of the server's own
	// system as it was shut down for the rescue system: meshi moves back no
	// server that does not show one of those.
	OwnSystemKnown bool `json:"ownSystemKnown"`
	// Clean says whether the server's own system shut down before the server was
	// started into the rescue system; nil where nobody knows, and where that system
	// may have run since.
	Clean *bool `json:"clean"`
	// Before is how many acquire-rescues of the account's hosts wait that
	// start before this host's; null when this host has none that waits for
	// its turn.
	Before *int `json:"before"`
}

// HostHold is a host's spec.hold.
type HostHold struct {
	// Reason is InUse (a person left the server alone), Install (it runs
	// a system installed on it outside a cluster) or one a later meshi
	// wrote.
	Reason string `json:"reason"`
	// OperationID, By and Note are "" and At is null for what a hold set
	// with kubectl leaves out.
	OperationID string     `json:"operationID"`
	By          string     `json:"by"`
	At          *time.Time `json:"at"`
	Note        string     `json:"note"`
}

// HostDetail is a Host with what only its own page shows.
type HostDetail struct {
	Host
	Details []DetailSection `json:"details"`
	// ReverseDNS are the reverse DNS entries of the host's public
	// addresses (status.reverseDNS): the primary IPv4 first, then the
	// other addresses that have one; [] before they were read.
	ReverseDNS []PTRRecord `json:"reverseDNS"`
	Inspection *Inspection `json:"inspection"`
	// Login is the host's own login (spec.login); null when meshi logs in
	// with the account's SSH settings.
	Login               *HostLogin `json:"login"`
	AccountCapabilities []string   `json:"accountCapabilities"`
	// InspectionConfigured says whether meshi has something to log in to
	// the server with: a login of the host's own, or the account's.
	InspectionConfigured bool `json:"inspectionConfigured"`
	// SSH is where a terminal on the host logs in; null for an archived host.
	// It is the same whether meshi gives terminals or not, and whoever asks.
	SSH *HostSSH `json:"ssh"`
	// AcquisitionRecord is the record of the host's acquisitions; null
	// before there is one.
	AcquisitionRecord *AcquisitionRecord `json:"acquisitionRecord"`
	// GiveBack is how the host is given back, or how that ended the last time;
	// null while nobody ever ordered it (status.giveBack).
	GiveBack *HostGiveBack `json:"giveBack"`
	// AccountExists says whether the host's account is there: an
	// archived host outlives it.
	AccountExists bool `json:"accountExists"`
	// History is the host's life, oldest first (status.history).
	History []HistoryEntry `json:"history"`
	// Installs are the installs of an operating system on the host,
	// oldest first (status.installs).
	Installs []HostInstall `json:"installs"`
}

// HostSSH is where a terminal on a host logs in, and what stands in its way.
type HostSSH struct {
	User    string `json:"user"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	// Whose says whose login that is: host, account, installed or rescue.
	Whose string `json:"whose"`
	// HostKey is the SHA256 fingerprint that the server must show; "" where
	// meshi knows none.
	HostKey string `json:"hostKey"`
	// Login is the text that a terminal's first message gives back, so that meshi
	// logs in to nothing else than what the person saw: "root 22 SHA256:...";
	// "" without a host key.
	Login string `json:"login"`
	// LookedAt says that an administrator confirmed this very login before, and
	// that it went through.
	LookedAt bool `json:"lookedAt"`
	// ConfirmedLogin is the login that an administrator confirmed last, in the
	// form of Login; "" when nobody did. With another Login than this one it says
	// what changed.
	ConfirmedLogin string `json:"confirmedLogin"`
	// TerminalProblem says why a terminal cannot work now: operation,
	// half-written, no-ipv4, no-ssh or no-login; "" where nothing is known to
	// stand in the way. TerminalMessage is its sentence for people.
	TerminalProblem string `json:"terminalProblem"`
	TerminalMessage string `json:"terminalMessage"`
}

// newHostSSH converts the login of a host's terminal; account is nil where it is
// gone.
func newHostSSH(h *v1alpha1.MeshiHost, account *v1alpha1.MeshiAccount) *HostSSH {
	if h.Spec.Archive != nil {
		return nil
	}
	if account == nil {
		account = &v1alpha1.MeshiAccount{}
	}
	login := sshlogin.ShellOf(h, account)
	out := &HostSSH{User: login.User, Address: login.Address, Port: login.Port, Whose: login.Whose, HostKey: login.HostKey, Login: login.Text()}
	out.ConfirmedLogin = h.Annotations[v1alpha1.AnnotationTerminalLogin]
	out.LookedAt = out.Login != "" && out.ConfirmedLogin == out.Login
	out.TerminalProblem, out.TerminalMessage = terminalProblem(h, account, login)
	return out
}

// PTRRecord is the reverse DNS entry of one address; name "" when it
// has none.
type PTRRecord struct {
	Address string `json:"address"`
	Name    string `json:"name"`
}

// HistoryEntry is one event in a host's life.
type HistoryEntry struct {
	Time        *time.Time `json:"time"`
	Type        string     `json:"type"`
	Phase       string     `json:"phase"`
	Action      string     `json:"action"`
	State       string     `json:"state"`
	OperationID string     `json:"operationID"`
	By          string     `json:"by"`
	Message     string     `json:"message"`
}

// Hardware is what is known of a host's hardware.
type Hardware struct {
	Source      string   `json:"source"`
	Arch        string   `json:"arch"`
	CPU         CPU      `json:"cpu"`
	MemoryBytes int64    `json:"memoryBytes"`
	Disks       []Disk   `json:"disks"`
	NICs        []NIC    `json:"nics"`
	Description []string `json:"description"`
	// DMI is what the firmware says of the machine; nil when an
	// inspection read none.
	DMI *HostDMI `json:"dmi"`
	// Firmware is uefi or bios; "" when unknown.
	Firmware string `json:"firmware"`
	// BMC is the machine's IPMI controller as an acquisition found it;
	// nil when none looked.
	BMC         *HostBMC   `json:"bmc"`
	CollectedAt *time.Time `json:"collectedAt"`
}

// HostDMI is what the firmware's SMBIOS tables say of the machine.
type HostDMI struct {
	SystemVendor  string `json:"systemVendor"`
	SystemProduct string `json:"systemProduct"`
	SystemSerial  string `json:"systemSerial"`
	SystemUUID    string `json:"systemUUID"`
	BoardVendor   string `json:"boardVendor"`
	BoardProduct  string `json:"boardProduct"`
	BoardSerial   string `json:"boardSerial"`
	BIOSVendor    string `json:"biosVendor"`
	BIOSVersion   string `json:"biosVersion"`
	BIOSDate      string `json:"biosDate"`
}

// HostBMC is the machine's baseboard management controller (IPMI).
type HostBMC struct {
	// Present is yes, no or unknown.
	Present string `json:"present"`
	MAC     string `json:"mac"`
	IPv4    string `json:"ipv4"`
}

// CPU is a host's processor.
type CPU struct {
	Model   string `json:"model"`
	Cores   int32  `json:"cores"`
	Threads int32  `json:"threads"`
	Type    string `json:"type"`
}

// Disk is one local disk.
type Disk struct {
	Name             string `json:"name"`
	SizeBytes        int64  `json:"sizeBytes"`
	Type             string `json:"type"`
	Model            string `json:"model"`
	Serial           string `json:"serial"`
	WWN              string `json:"wwn"`
	FirmwareRevision string `json:"firmwareRevision"`
	// Health is ok, failed or unknown; "" when not checked.
	Health        string `json:"health"`
	HealthMessage string `json:"healthMessage"`
}

// NIC is one network interface.
type NIC struct {
	Name      string `json:"name"`
	MAC       string `json:"mac"`
	SpeedMbps int32  `json:"speedMbps"`
}

// Price is what a host costs per period.
type Price struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
	Period   string  `json:"period"`
	// Source is manual (spec.price) or provider (status.price).
	Source string `json:"source"`
}

// Consumer is the object that claimed a host.
type Consumer struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
}

// Operation is an operation asked of a host. Never its checkpoint, its
// parameters or the steps that started.
type Operation struct {
	ID          string `json:"id"`
	Action      string `json:"action"`
	State       string `json:"state"`
	Message     string `json:"message"`
	RequestedBy string `json:"requestedBy"`
	// Reason is why meshi asked for it by itself: restarted (a server that
	// waited in the rescue system restarted, and meshi moves it back), new
	// server (it is one, and meshi moves it there); "" for what somebody asked
	// for.
	Reason      string     `json:"reason"`
	RequestedAt *time.Time `json:"requestedAt"`
	StartedAt   *time.Time `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
	// Step is the step of an operation of several steps: the one under
	// way (forward or cleanup), or the one it ended at; "" for an
	// operation of one step.
	Step string `json:"step"`
	// StepIndex and StepCount are, while it runs, the step's place (from
	// 1) among the action's steps, or among its cleanup's steps while it
	// cleans up, and how many there are; 0 otherwise.
	StepIndex int `json:"stepIndex"`
	StepCount int `json:"stepCount"`
	// Progress is the last progress line of an operation of several
	// steps while it runs; the controller empties it at the end.
	Progress string `json:"progress"`
	// Cleanup says that it runs its cleanup.
	Cleanup bool `json:"cleanup"`
}

// Condition is a Kubernetes condition.
type Condition struct {
	Type               string     `json:"type"`
	Status             string     `json:"status"`
	Reason             string     `json:"reason"`
	Message            string     `json:"message"`
	LastTransitionTime *time.Time `json:"lastTransitionTime"`
}

// DetailSection is a group of the provider's facts of a host.
type DetailSection struct {
	Name   string        `json:"name"`
	Fields []DetailField `json:"fields"`
}

// DetailField is one fact.
type DetailField struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
}

// Inspection is the state of a host's SSH inspection.
type Inspection struct {
	HostKey       string     `json:"hostKey"`
	LastInspected *time.Time `json:"lastInspected"`
	LastError     string     `json:"lastError"`
}

// Account is a MeshiAccount as the API shows it. Credentials are never
// in it.
type Account struct {
	Namespace         string             `json:"namespace"`
	Name              string             `json:"name"`
	Type              string             `json:"type"`
	Description       string             `json:"description"`
	Paused            bool               `json:"paused"`
	SyncInterval      string             `json:"syncInterval"`
	CredentialsSecret string             `json:"credentialsSecret"`
	HostLabels        map[string]string  `json:"hostLabels"`
	Inspection        *AccountInspection `json:"inspection"`
	SSH               *AccountSSH        `json:"ssh"`
	Ready             bool               `json:"ready"`
	Synced            bool               `json:"synced"`
	Message           string             `json:"message"`
	LastSyncTime      *time.Time         `json:"lastSyncTime"`
	LastSyncAttempt   *time.Time         `json:"lastSyncAttempt"`
	LastSyncError     string             `json:"lastSyncError"`
	Hosts             int32              `json:"hosts"`
	Capabilities      []string           `json:"capabilities"`
	Conditions        []Condition        `json:"conditions"`
	CreatedAt         time.Time          `json:"createdAt"`
	// Acquisition is null when the account does not set it (off).
	Acquisition *AccountAcquisition `json:"acquisition"`
	// KeysAtISP are the public keys meshi registered at the ISP, oldest
	// first.
	KeysAtISP []KeyAtISP `json:"keysAtISP"`
}

// KeyAtISP is a public key meshi registered at an account's ISP; its
// fingerprints and name, not the key.
type KeyAtISP struct {
	FingerprintMD5 string `json:"fingerprintMD5"`
	// FingerprintSHA256 is "" for a key that is not the account's.
	FingerprintSHA256 string     `json:"fingerprintSHA256"`
	Name              string     `json:"name"`
	RegisteredAt      *time.Time `json:"registeredAt"`
}

// AccountInspection is an account's inspection settings: the name of
// the Secret with the key, and whether there is a password; never the
// key or the password.
type AccountInspection struct {
	SSHKeySecret         string `json:"sshKeySecret"`
	PasswordSet          bool   `json:"passwordSet"`
	PasswordToNewHostKey bool   `json:"passwordToNewHostKey"`
	User                 string `json:"user"`
	Port                 int32  `json:"port"`
	Auto                 bool   `json:"auto"`
	RegisterKey          bool   `json:"registerKey"`
}

// AccountSSH is the public half of an account's SSH key and its
// fingerprints, or why it could not be read; never the private half.
type AccountSSH struct {
	PublicKey         string `json:"publicKey"`
	FingerprintSHA256 string `json:"fingerprintSHA256"`
	FingerprintMD5    string `json:"fingerprintMD5"`
	Generated         bool   `json:"generated"`
	Message           string `json:"message"`
	// AtISP is null while no sync has looked for the key at the ISP, and
	// with registerKey off.
	AtISP *SSHKeyAtISP `json:"atISP"`
}

// SSHKeyAtISP is what the last sync found out about an account's key at the
// ISP: its name there, and why the look or the registration failed.
type SSHKeyAtISP struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// Defaults of an account's inspection.
const (
	defaultInspectionUser = "root"
	defaultInspectionPort = 22
)

// NewHost converts a MeshiHost.
func NewHost(h *v1alpha1.MeshiHost) Host {
	st := &h.Status
	price, priceSource := v1alpha1.EffectivePrice(h)
	since, sinceSource := v1alpha1.Since(h)
	out := Host{
		Namespace:      h.Namespace,
		Name:           h.Name,
		Account:        h.Spec.AccountRef.Name,
		Provider:       string(st.Provider.Type),
		ServerID:       h.Spec.ServerID,
		ServerName:     st.Provider.ServerName,
		Kind:           st.Provider.Kind,
		Product:        st.Provider.Product,
		Location:       st.Provider.Location,
		ProviderStatus: st.Provider.Status,
		Arch:           st.Provider.Arch,
		IPv4:           st.Addresses.IPv4,
		IPv6:           st.Addresses.IPv6,
		Power:          hostPower(h),
		Phase:          string(v1alpha1.ComputePhase(h)),
		Maintenance:    h.Spec.Maintenance,
		Description:    h.Spec.Description,
		Labels:         copyMap(h.Labels),
		Hardware:       newHardware(st.Hardware),
		Price:          newPrice(price, priceSource),
		ProviderPrice:  newPrice(st.Price, v1alpha1.SourceProvider),
		Consumer:       newConsumer(h),
		SinceSource:    sinceSource,
		FirstSeen:      timePtr(st.FirstSeen),
		LastSeen:       timePtr(st.LastSeen),
		DetailsUpdated: timePtr(st.DetailsUpdated),
		LastOperation:  hostOperation(h),
		Acquisition:    newHostAcquisition(h),
		Disks:          newDisksSummary(h),
		Rescue:         newRescue(h),
		waitsForMove:   v1alpha1.WaitsForMove(h),
		MoveFailed:     v1alpha1.MoveFailed(h),
		Archive:        newArchive(h),
		Hold:           newHold(h),
		Conditions:     newConditions(st.Conditions),
		CreatedAt:      h.CreationTimestamp.UTC(),
	}
	if c := meta.FindStatusCondition(st.Conditions, v1alpha1.ConditionListed); c != nil && c.Status == metav1.ConditionFalse {
		out.RemovedAt = timePtr(&c.LastTransitionTime)
	}
	if n := len(st.History); n > 0 {
		out.HistoryAt = timePtr(&st.History[n-1].Time)
	}
	if out.Provider == "" {
		out.Provider = h.Labels[v1alpha1.LabelProvider]
	}
	if out.Arch == "" && st.Hardware != nil {
		out.Arch = st.Hardware.Arch
	}
	if since != "" {
		out.Since = &since
	}
	return out
}

// newHold converts a host's spec.hold; nil when nobody holds it.
func newHold(h *v1alpha1.MeshiHost) *HostHold {
	hold := h.Spec.Hold
	if hold == nil {
		return nil
	}
	return &HostHold{Reason: hold.Reason, OperationID: hold.OperationID, By: hold.By, At: timePtr(hold.At), Note: hold.Note}
}

// newArchive converts a host's spec.archive; nil when it is not archived.
func newArchive(h *v1alpha1.MeshiHost) *HostArchive {
	a := h.Spec.Archive
	if a == nil {
		return nil
	}
	out := &HostArchive{Reason: a.Reason, ArchivedBy: a.ArchivedBy, ArchivedAt: timePtr(&a.ArchivedAt)}
	price, priceSource := a.Price, a.PriceSource
	if price == nil {
		price, priceSource = v1alpha1.EffectivePrice(h)
	}
	if priceSource == "" {
		priceSource = v1alpha1.SourceProvider
	}
	out.Price = newPrice(price, priceSource)
	since, sinceSource := a.Since, a.SinceSource
	if since == "" {
		since, sinceSource = v1alpha1.Since(h)
	}
	if since != "" {
		out.Since, out.SinceSource = &since, sinceSource
	}
	return out
}

// newHistory converts a host's status.history.
func newHistory(h *v1alpha1.MeshiHost) []HistoryEntry {
	out := make([]HistoryEntry, 0, len(h.Status.History))
	for i := range h.Status.History {
		e := &h.Status.History[i]
		out = append(out, HistoryEntry{
			Time: timePtr(&e.Time), Type: e.Type, Phase: string(e.Phase), Action: e.Action, State: e.State,
			OperationID: e.OperationID, By: e.By, Message: e.Message,
		})
	}
	return out
}

// NewHostDetail converts a MeshiHost with what its account (nil when it
// is gone) says.
func NewHostDetail(h *v1alpha1.MeshiHost, account *v1alpha1.MeshiAccount) HostDetail {
	out := HostDetail{
		Host:                NewHost(h),
		Details:             []DetailSection{},
		ReverseDNS:          []PTRRecord{},
		Login:               newHostLogin(h),
		SSH:                 newHostSSH(h, account),
		AccountCapabilities: []string{},
		AcquisitionRecord:   newAcquisitionRecord(h.Status.Acquisition),
		GiveBack:            newGiveBack(h),
		AccountExists:       account != nil,
		History:             newHistory(h),
		Installs:            newInstalls(h),
	}
	for _, s := range h.Status.Details {
		sec := DetailSection{Name: s.Name, Fields: []DetailField{}}
		for _, f := range s.Fields {
			sec.Fields = append(sec.Fields, DetailField{Key: f.Key, Label: f.Label, Value: f.Value})
		}
		out.Details = append(out.Details, sec)
	}
	for _, e := range h.Status.ReverseDNS {
		out.ReverseDNS = append(out.ReverseDNS, PTRRecord{Address: e.Address, Name: e.Name})
	}
	if in := h.Status.Inspection; in != nil {
		out.Inspection = &Inspection{HostKey: v1alpha1.KnownHostKey(h), LastInspected: timePtr(in.LastInspected), LastError: in.LastError}
	}
	if account != nil {
		out.AccountCapabilities = append(out.AccountCapabilities, account.Status.Capabilities...)
		out.InspectionConfigured = v1alpha1.NoLogin(h, account) == ""
	}
	return out
}

// NewAccount converts a MeshiAccount; defaultSyncInterval is the
// manager's, for an account that sets none. What its hosts say is the
// caller's to fill in (AccountAcquisition.count).
func NewAccount(a *v1alpha1.MeshiAccount, defaultSyncInterval time.Duration) Account {
	out := Account{
		Namespace:         a.Namespace,
		Name:              a.Name,
		Type:              string(a.Spec.Type),
		Description:       a.Spec.Description,
		Paused:            a.Spec.Paused,
		SyncInterval:      effectiveSyncInterval(a, defaultSyncInterval).String(),
		CredentialsSecret: a.Spec.CredentialsRef.Name,
		HostLabels:        copyMap(a.Spec.HostLabels),
		Ready:             conditionTrue(a.Status.Conditions, v1alpha1.ConditionReady),
		Synced:            conditionTrue(a.Status.Conditions, v1alpha1.ConditionSynced),
		Message:           firstNotTrueMessage(a.Status.Conditions),
		LastSyncTime:      timePtr(a.Status.LastSyncTime),
		LastSyncAttempt:   timePtr(a.Status.LastSyncAttempt),
		LastSyncError:     a.Status.LastSyncError,
		Hosts:             a.Status.Hosts,
		Capabilities:      append([]string{}, a.Status.Capabilities...),
		Conditions:        newConditions(a.Status.Conditions),
		CreatedAt:         a.CreationTimestamp.UTC(),
		Acquisition:       newAccountAcquisition(a, defaultSyncInterval),
		KeysAtISP:         make([]KeyAtISP, 0, len(a.Status.KeysAtISP)),
	}
	for _, k := range a.Status.KeysAtISP {
		out.KeysAtISP = append(out.KeysAtISP, KeyAtISP{
			FingerprintMD5: k.FingerprintMD5, FingerprintSHA256: k.FingerprintSHA256, Name: k.Name, RegisteredAt: timePtr(k.RegisteredAt),
		})
	}
	if in := a.Spec.Inspection; in != nil {
		out.Inspection = &AccountInspection{
			SSHKeySecret: refName(in.SSHKeyRef), PasswordSet: in.PasswordRef != nil,
			PasswordToNewHostKey: in.PasswordToNewHostKey, User: in.User, Port: in.Port, Auto: in.Auto, RegisterKey: in.RegisterKey,
		}
		if out.Inspection.User == "" {
			out.Inspection.User = defaultInspectionUser
		}
		if out.Inspection.Port == 0 {
			out.Inspection.Port = defaultInspectionPort
		}
		// the key the sync worker last read; none once no key Secret is
		// named, whatever an older status says
		if st := a.Status.SSH; st != nil && in.SSHKeyRef != nil {
			out.SSH = statusSSH(a, st)
		}
	}
	return out
}

// statusSSH is the account's status.ssh as the API shows it. The line
// and both fingerprints are worked out again from the one key its
// publicKey holds (sshkey.Describe), never taken from the status as
// they are, so that the fingerprints shown are always those of the line
// the UI's copy button copies. A publicKey that is not exactly one key
// shows as nil, and so does a generated key the account no longer
// names (staleGeneratedKey). A message comes alone.
func statusSSH(a *v1alpha1.MeshiAccount, st *v1alpha1.AccountSSH) *AccountSSH {
	if st.Message != "" {
		return &AccountSSH{Message: st.Message}
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(st.PublicKey))
	if err != nil || strings.TrimSpace(string(rest)) != "" {
		return nil
	}
	if st.Generated && staleGeneratedKey(a, pub) {
		return nil
	}
	d := sshkey.Describe(pub, a.Namespace, a.Name)
	return &AccountSSH{PublicKey: d.Line, FingerprintSHA256: d.SHA256, FingerprintMD5: d.MD5, Generated: st.Generated, AtISP: newSSHKeyAtISP(a)}
}

// newSSHKeyAtISP is what the account's status says of its key at the ISP;
// nil with the setting off, whatever an older status says.
func newSSHKeyAtISP(a *v1alpha1.MeshiAccount) *SSHKeyAtISP {
	if st := a.Status.SSH; registersKey(a.Spec.Inspection) && st != nil && st.AtISP != nil {
		return &SSHKeyAtISP{Name: st.AtISP.Name, Message: st.AtISP.Message}
	}
	return nil
}

// staleGeneratedKey says whether pub, the key of a status.ssh that says
// generated, is not the key meshi made that the account names: sshKeyRef
// names another Secret than <account>-ssh, or the ssh-key annotation
// does not say generated with pub's fingerprint. Each key the API
// writes into <account>-ssh changes that annotation, and moving off the
// Secret removes it, so such a status is one the account controller
// read before the change and has not read again yet (or one written by
// someone else than meshi). A key changed with kubectl is not generated
// and shows as it is.
func staleGeneratedKey(a *v1alpha1.MeshiAccount, pub ssh.PublicKey) bool {
	return a.Spec.Inspection == nil || refName(a.Spec.Inspection.SSHKeyRef) != sshkey.SecretName(a.Name) ||
		a.Annotations[v1alpha1.AnnotationSSHKey] != sshkey.Annotation(true, pub)
}

// effectiveSyncInterval is the account's sync interval, or the default.
func effectiveSyncInterval(a *v1alpha1.MeshiAccount, def time.Duration) time.Duration {
	if a.Spec.SyncInterval != nil && a.Spec.SyncInterval.Duration > 0 {
		return a.Spec.SyncInterval.Duration
	}
	return def
}

// hostPower is a host's power; unknown when the provider did not say.
func hostPower(h *v1alpha1.MeshiHost) string {
	if h.Status.Power == "" {
		return string(v1alpha1.PowerUnknown)
	}
	return string(h.Status.Power)
}

func newHardware(hw *v1alpha1.HostHardware) *Hardware {
	if hw == nil {
		return nil
	}
	out := &Hardware{
		Source:      hw.Source,
		Arch:        hw.Arch,
		CPU:         CPU{Model: hw.CPU.Model, Cores: hw.CPU.Cores, Threads: hw.CPU.Threads, Type: hw.CPU.Type},
		MemoryBytes: quantityBytes(hw.Memory),
		Disks:       []Disk{},
		NICs:        []NIC{},
		Description: append([]string{}, hw.Description...),
		Firmware:    hw.Firmware,
		CollectedAt: timePtr(hw.CollectedAt),
	}
	if d := hw.DMI; d != nil {
		out.DMI = &HostDMI{
			SystemVendor: d.SystemVendor, SystemProduct: d.SystemProduct, SystemSerial: d.SystemSerial, SystemUUID: d.SystemUUID,
			BoardVendor: d.BoardVendor, BoardProduct: d.BoardProduct, BoardSerial: d.BoardSerial,
			BIOSVendor: d.BIOSVendor, BIOSVersion: d.BIOSVersion, BIOSDate: d.BIOSDate,
		}
	}
	if b := hw.BMC; b != nil {
		out.BMC = &HostBMC{Present: b.Present, MAC: b.MAC, IPv4: b.IPv4}
	}
	for i := range hw.Disks {
		d := &hw.Disks[i]
		out.Disks = append(out.Disks, Disk{
			Name: d.Name, SizeBytes: quantityBytes(&d.Size), Type: d.Type, Model: d.Model, Serial: d.Serial,
			WWN: d.WWN, FirmwareRevision: d.FirmwareRevision, Health: d.Health, HealthMessage: d.HealthMessage,
		})
	}
	for _, n := range hw.NICs {
		out.NICs = append(out.NICs, NIC{Name: n.Name, MAC: n.MAC, SpeedMbps: n.SpeedMbps})
	}
	return out
}

// quantityBytes is a size in bytes; 0 for none.
func quantityBytes(q *resource.Quantity) int64 {
	if q == nil {
		return 0
	}
	return q.Value()
}

// newPrice converts a price from source; nil when there is none or its
// amount is not a number.
func newPrice(p *v1alpha1.Price, source string) *Price {
	if p == nil {
		return nil
	}
	amount, ok := parseAmount(p.Amount)
	if !ok {
		return nil
	}
	return &Price{Amount: amount, Currency: p.Currency, Period: p.Period, Source: source}
}

// parseAmount reads a decimal amount ("39.00", "0,0532").
func parseAmount(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), ",", ".")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func newConsumer(h *v1alpha1.MeshiHost) *Consumer {
	ref := h.Spec.ConsumerRef
	if ref == nil {
		return nil
	}
	ns := ref.Namespace
	if ns == "" {
		ns = h.Namespace
	}
	return &Consumer{APIVersion: ref.APIVersion, Kind: ref.Kind, Namespace: ns, Name: ref.Name}
}

// hostOperation is a host's last operation: the request in its operation
// annotation while the host controller has not taken it up, else its
// status.lastOperation. The status shows a request only once the host
// controller records it; until then it holds the operation before. While
// an operation of several steps is under way (v1alpha1.StepsActive), it
// is that one: a request written meanwhile waits until it ended.
func hostOperation(h *v1alpha1.MeshiHost) *Operation {
	last := h.Status.LastOperation
	if req := operationRequest(h); req != nil && (last == nil || last.ID != req.ID) && !v1alpha1.StepsActive(h) {
		return pendingOperation(req)
	}
	return newOperation(last)
}

// operationRequest is the request in a host's operation annotation; nil
// without one, and for one that cannot be read (the host controller
// records that as a failed operation).
func operationRequest(h *v1alpha1.MeshiHost) *v1alpha1.OperationRequest {
	v := h.Annotations[v1alpha1.AnnotationOperation]
	if v == "" {
		return nil
	}
	req, err := v1alpha1.ParseOperationRequest(v)
	if err != nil {
		return nil
	}
	return req
}

// pendingOperation is an operation request that has not started.
func pendingOperation(req *v1alpha1.OperationRequest) *Operation {
	op := &Operation{
		ID:          req.ID,
		Action:      req.Action,
		State:       string(v1alpha1.OperationPending),
		RequestedBy: req.RequestedBy,
		Reason:      req.Reason,
	}
	if !req.RequestedAt.IsZero() {
		at := req.RequestedAt.UTC()
		op.RequestedAt = &at
	}
	return op
}

func newOperation(op *v1alpha1.OperationStatus) *Operation {
	if op == nil {
		return nil
	}
	out := &Operation{
		ID:          op.ID,
		Action:      op.Action,
		State:       string(op.State),
		Message:     op.Message,
		RequestedBy: op.RequestedBy,
		Reason:      op.Reason,
		RequestedAt: timePtr(op.RequestedAt),
		StartedAt:   timePtr(op.StartedAt),
		FinishedAt:  timePtr(op.FinishedAt),
		Step:        op.Step,
		Progress:    op.Progress,
	}
	if op.State == v1alpha1.OperationRunning && op.Step != "" {
		out.StepIndex, out.StepCount, out.Cleanup = stepPlace(op)
	}
	return out
}

// stepPlace is where an operation of several steps under way is: its
// step's place (from 1; 0 when it is not there) among the action's steps
// in the table, or among its cleanup's steps while it cleans up, how
// many there are, and whether it cleans up. An acquire-rescue leaves the
// server in the rescue system or brings it back: it runs one of those steps.
func stepPlace(op *v1alpha1.OperationStatus) (int, int, bool) {
	if c := op.Cleanup; c != nil {
		return slices.Index(c.Steps, op.Step) + 1, len(c.Steps), true
	}
	info, _ := lookupAction(op.Action)
	names := info.StepNames()
	if op.Action == v1alpha1.ActionAcquireRescue {
		skipped := v1alpha1.StepStay
		if op.Params[v1alpha1.ParamThen] == v1alpha1.ThenWait {
			skipped = v1alpha1.StepBootBack
		}
		names = slices.DeleteFunc(names, func(name string) bool { return name == skipped })
	}
	return slices.Index(names, op.Step) + 1, len(names), false
}

func newConditions(cs []metav1.Condition) []Condition {
	out := make([]Condition, 0, len(cs))
	for i := range cs {
		c := &cs[i]
		out = append(out, Condition{
			Type:               c.Type,
			Status:             string(c.Status),
			Reason:             c.Reason,
			Message:            c.Message,
			LastTransitionTime: timePtr(&c.LastTransitionTime),
		})
	}
	return out
}

func conditionTrue(cs []metav1.Condition, t string) bool {
	return meta.IsStatusConditionTrue(cs, t)
}

// firstNotTrueMessage is the message (or, without one, the reason) of the
// first condition that is not True.
func firstNotTrueMessage(cs []metav1.Condition) string {
	for _, c := range cs {
		if c.Status != metav1.ConditionTrue {
			if c.Message != "" {
				return c.Message
			}
			return c.Reason
		}
	}
	return ""
}

// timePtr is t in UTC, nil when unset.
func timePtr(t *metav1.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// PrincipalInfo is who sent a request, as GET /api/v1/info shows it: the
// shape of GET /api/v1/session's principal (internal/auth/httpauth).
type PrincipalInfo struct {
	// Name is "user:alice", "token:admin", "proxy:alice@example.com" or
	// "anonymous".
	Name string `json:"name"`
	// Kind is User, Token, Proxy or Anonymous.
	Kind string `json:"kind"`
	// User is the MeshiUser's name (kind User).
	User        string `json:"user,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	// Method is token, local, oidc, github, proxy or none.
	Method string `json:"method"`
	// Provider is the identity provider's ID (methods oidc and github).
	Provider string `json:"provider,omitempty"`
	// Groups are the provider's groups at sign-in.
	Groups []string `json:"groups,omitempty"`
	// MFA says that a second factor was used at sign-in.
	MFA bool `json:"mfa"`
	// AuthTime is when the person signed in; absent for bearer tokens.
	AuthTime *time.Time `json:"authTime,omitempty"`
}

// principalInfoOf is p as Info shows it; anonymous for nil.
func principalInfoOf(p *authz.Principal) PrincipalInfo {
	if p == nil {
		return PrincipalInfo{Name: authz.NameAnonymous, Kind: string(authz.KindAnonymous), Method: string(authz.MethodNone)}
	}
	out := PrincipalInfo{
		Name:        p.Name,
		Kind:        string(p.Kind),
		User:        p.User,
		DisplayName: p.DisplayName,
		Method:      string(p.Method),
		Provider:    p.Provider,
		Groups:      slices.Clone(p.Groups),
		MFA:         p.MFA,
	}
	if !p.AuthTime.IsZero() {
		t := p.AuthTime.UTC()
		out.AuthTime = &t
	}
	return out
}
