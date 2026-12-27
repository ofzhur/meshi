// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/ofzhur/ump/pkg/provider"
	_ "github.com/ofzhur/ump/pkg/provider/all" // registers ump's provider types
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// Where meshi keeps its objects, as Info names it.
const (
	StorageKubernetes = "kubernetes"
	StorageSQLite     = "sqlite"
	StoragePostgres   = "postgres"
)

// Info is the answer of GET /api/v1/info: the server, and who asked.
type Info struct {
	Version string `json:"version"`
	// Role is the shared token's role, else the highest role the
	// principal holds in some namespace (admin, operator, viewer, then
	// user-admin); "" when it holds none.
	Role             string `json:"role"`
	AuthMode         string `json:"authMode"`
	DefaultNamespace string `json:"defaultNamespace"`
	// Namespaces are those the principal reads, sorted. With
	// inventory.read in all namespaces: those with accounts, hosts or OS
	// profiles, and the default one. Else the namespaces it holds it in
	// (those meshi watches).
	Namespaces []string `json:"namespaces"`
	// MultiNamespace says that the UI shows namespaces: --multi-namespace
	// is set, meshi watches more than one namespace, or accounts, hosts or
	// OS profiles are in more than one of the namespaces the principal
	// reads. Else everything the principal sees is in one namespace, and
	// the UI leaves it out.
	MultiNamespace bool `json:"multiNamespace"`
	// ReadOnly says that the principal holds no permission that changes
	// anything, in any namespace.
	ReadOnly bool `json:"readOnly"`
	// Storage is where meshi keeps its objects: StorageKubernetes,
	// StorageSQLite or StoragePostgres.
	Storage string `json:"storage"`
	// AcquisitionDefault says whether an account created here without an
	// acquisition setting has its hosts acquired before they are
	// Available (--acquisition-for-new-accounts).
	AcquisitionDefault bool `json:"acquisitionDefault"`
	// Terminal says that meshi gives terminals on hosts (terminal.enabled) and
	// that a signed-in person asked: a shared token opens none. On which hosts
	// the person may, their permission hosts.shell says.
	Terminal bool `json:"terminal"`
	// Principal is who asked.
	Principal PrincipalInfo `json:"principal"`
	// Auth says how people sign in here.
	Auth InfoAuth `json:"auth"`
}

// InfoAuth says how people sign in to the server.
type InfoAuth struct {
	// Sessions says that sign-in sessions are on for this host: auth.yaml
	// sets publicURL, the request is for its host, and the server serves
	// the sign-in routes.
	Sessions bool `json:"sessions"`
	// Methods are the sign-in methods that are on, in this order: token
	// (a shared token is set), local, oidc and github (with sessions on
	// this host), none (auth mode none).
	Methods []string `json:"methods"`
	// BelowFloor are the settings of auth.yaml weaker than their floor,
	// for principals with access.read only.
	BelowFloor []config.BelowFloor `json:"belowFloor,omitempty"`
	// People says how people get accounts of their own here, for the shared
	// admin token only.
	People *PeopleSetup `json:"people,omitempty"`
}

// writePermissions are the permissions that change something; a
// principal without any of them is read-only.
var writePermissions = []authz.Permission{
	authz.HostsOperate, authz.HostsUpdate, authz.AccountsSync, authz.HostsInstall, authz.HostsForce, authz.HostsDelete, authz.AccountsWrite, authz.AccessManage,
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, _ := authz.FromContext(ctx)
	inUse, err := s.namespacesInUse(ctx)
	if err != nil {
		return err
	}
	names := s.infoNamespaces(p, inUse)
	readOnly := true
	for _, perm := range writePermissions {
		if all, in := p.Namespaces(perm); all || len(in) > 0 {
			readOnly = false
			break
		}
	}
	writeJSON(w, http.StatusOK, Info{
		Version:          s.opts.Version,
		Role:             roleOf(p),
		AuthMode:         s.opts.AuthMode,
		DefaultNamespace: s.opts.DefaultNamespace,
		Namespaces:       names,
		MultiNamespace:   s.multiNamespace(p, inUse),
		ReadOnly:         readOnly,
		Storage:          s.opts.Storage,
		Terminal:         s.terminalFor(p),
		Principal:        principalInfoOf(p),
		Auth:             s.infoAuth(r, p),

		AcquisitionDefault: s.opts.AcquisitionForNewAccounts,
	})
	return nil
}

// namespacesInUse are the namespaces meshi watches that hold accounts,
// hosts or OS profiles, sorted. Hosts count whatever their phase, archived ones
// too. It reads the manager's cache, and logs once when the namespaces
// in use turn several, or one again, so that an operator sees why the
// UI shows namespaces. Reading and logging are one step under inUseMu:
// requests that straddle a change of the cache log it in the cache's
// order, once.
func (s *Server) namespacesInUse(ctx context.Context) ([]string, error) {
	s.inUseMu.Lock()
	defer s.inUseMu.Unlock()
	nss := map[string]bool{}
	var accounts v1alpha1.MeshiAccountList
	if err := s.opts.Client.List(ctx, &accounts); err != nil {
		return nil, err
	}
	for i := range accounts.Items {
		nss[accounts.Items[i].Namespace] = true
	}
	var hosts v1alpha1.MeshiHostList
	if err := s.opts.Client.List(ctx, &hosts); err != nil {
		return nil, err
	}
	for i := range hosts.Items {
		nss[hosts.Items[i].Namespace] = true
	}
	var profiles v1alpha1.MeshiOSProfileList
	if err := s.opts.Client.List(ctx, &profiles); err != nil {
		return nil, err
	}
	for i := range profiles.Items {
		nss[profiles.Items[i].Namespace] = true
	}
	names := make([]string, 0, len(nss))
	for ns := range nss {
		if w := s.opts.WatchNamespaces; len(w) == 0 || slices.Contains(w, ns) {
			names = append(names, ns)
		}
	}
	sort.Strings(names)
	s.logNamespacesInUse(names)
	return names, nil
}

// logNamespacesInUse logs, once per change, that accounts, hosts or OS
// profiles are in several namespaces, or all in one again: unless
// --multi-namespace or several watched namespaces show namespaces
// anyway, the UI changes with it for those who read them all. The caller
// holds inUseMu.
func (s *Server) logNamespacesInUse(names []string) {
	if s.opts.MultiNamespace || len(s.opts.WatchNamespaces) > 1 {
		return
	}
	now := strings.Join(names, ",")
	last := s.inUse
	s.inUse = now
	switch several := len(names) > 1; {
	case now == last:
	case several:
		s.opts.Log.Info("accounts, hosts and OS profiles are in several namespaces: the UI shows namespaces", "namespaces", names)
	case strings.Contains(last, ","):
		s.opts.Log.Info("accounts, hosts and OS profiles are in one namespace again: the UI leaves namespaces out", "namespaces", names)
	}
}

// infoNamespaces are the namespaces Info lists for p, given the
// namespaces in use.
func (s *Server) infoNamespaces(p *authz.Principal, inUse []string) []string {
	all, granted := p.Namespaces(authz.InventoryRead)
	if !all {
		names := []string{}
		for _, ns := range granted {
			if w := s.opts.WatchNamespaces; len(w) == 0 || slices.Contains(w, ns) {
				names = append(names, ns)
			}
		}
		return names
	}
	names := slices.Clone(inUse)
	if !slices.Contains(names, s.opts.DefaultNamespace) {
		names = append(names, s.opts.DefaultNamespace)
		sort.Strings(names)
	}
	return names
}

// multiNamespace is Info's multiNamespace for p: the flag, several
// watched namespaces, or accounts, hosts and OS profiles in several
// namespaces that p reads. The namespaces p may not read do not count, so that it learns
// nothing of them; a user-admin without inventory.read counts none.
func (s *Server) multiNamespace(p *authz.Principal, inUse []string) bool {
	if s.opts.MultiNamespace || len(s.opts.WatchNamespaces) > 1 {
		return true
	}
	all, granted := p.Namespaces(authz.InventoryRead)
	if all {
		return len(inUse) > 1
	}
	n := 0
	for _, ns := range inUse {
		if slices.Contains(granted, ns) {
			n++
		}
	}
	return n > 1
}

// roleOf is Info's role of p: the shared token's role, else the highest
// role p holds in some namespace; "" for none.
func roleOf(p *authz.Principal) string {
	if p == nil {
		return ""
	}
	if p.TokenRole != "" {
		return string(p.TokenRole)
	}
	g := p.Grants()
	for _, role := range []authz.Role{authz.RoleAdmin, authz.RoleOperator, authz.RoleViewer, authz.RoleUserAdmin} {
		for _, rg := range g.Roles {
			if rg.Role == role && len(rg.Namespaces) > 0 {
				return string(role)
			}
		}
	}
	return ""
}

// infoAuth is Info's auth for a request of p.
func (s *Server) infoAuth(r *http.Request, p *authz.Principal) InfoAuth {
	site := s.site.Load()
	c := site.config
	out := InfoAuth{Methods: []string{}, People: s.peopleSetup(r, p, site)}
	if s.opts.AuthMode == AuthModeNone {
		out.Methods = append(out.Methods, string(authz.MethodNone))
	} else {
		if roles, err := s.tokens.Store().Enabled(r.Context()); len(roles) > 0 || err != nil {
			out.Methods = append(out.Methods, string(authz.MethodToken))
		}
		out.Sessions = site.publicURL != "" && len(s.opts.AuthRoutes) > 0 && onPublicURLHost(r, site.publicURL)
		if out.Sessions {
			if c.File.Local.Enabled {
				out.Methods = append(out.Methods, string(authz.MethodLocal))
			}
			var oidc, github bool
			for _, pr := range c.Providers {
				if pr.Preset == config.PresetGitHub {
					github = true
				} else {
					oidc = true
				}
			}
			if oidc {
				out.Methods = append(out.Methods, string(authz.MethodOIDC))
			}
			if github {
				out.Methods = append(out.Methods, string(authz.MethodGitHub))
			}
		}
	}
	if p.Can(authz.AccessRead, authz.AllNamespaces) {
		out.BelowFloor = slices.Clone(c.BelowFloor)
	}
	return out
}

// onPublicURLHost says whether r is for the host of publicURL, ports
// aside, as cookies ignore them.
func onPublicURLHost(r *http.Request, publicURL string) bool {
	u, err := url.Parse(publicURL)
	return err == nil && u.Host != "" && normalizeHost(r.Host) == normalizeHost(u.Host)
}

// ProviderType is a provider type meshi takes accounts of, and the
// settings its credentials hold.
type ProviderType struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Kind        string          `json:"kind"`
	Fields      []ProviderField `json:"fields"`
}

// ProviderField is one setting of a provider type.
type ProviderField struct {
	Key      string   `json:"key"`
	Label    string   `json:"label"`
	Help     string   `json:"help"`
	Secret   bool     `json:"secret"`
	Required bool     `json:"required"`
	Default  string   `json:"default"`
	Choices  []string `json:"choices"`
}

// ProviderTypes are the supported provider types as ump's registry
// describes them; hidden settings are left out.
func ProviderTypes() []ProviderType {
	out := []ProviderType{}
	for _, name := range v1alpha1.SupportedProviderTypes {
		t, ok := provider.Lookup(string(name))
		if !ok {
			continue
		}
		pt := ProviderType{Name: t.Name, Description: t.Description, Kind: string(t.Kind), Fields: []ProviderField{}}
		for _, f := range t.Fields {
			if f.Hidden {
				continue
			}
			pt.Fields = append(pt.Fields, ProviderField{
				Key: f.Key, Label: f.Label, Help: f.Help, Secret: f.Secret, Required: f.Required,
				Default: f.Default, Choices: append([]string{}, f.Choices...),
			})
		}
		out = append(out, pt)
	}
	return out
}

func (s *Server) handleProviderTypes(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, ProviderTypes())
	return nil
}

// Summary is the answer of GET /api/v1/summary.
type Summary struct {
	Hosts       HostCounts    `json:"hosts"`
	Capacity    Capacity      `json:"capacity"`
	MonthlyCost []Cost        `json:"monthlyCost"`
	Accounts    AccountCounts `json:"accounts"`
}

// HostCounts count hosts by what they are.
type HostCounts struct {
	Total      int            `json:"total"`
	ByPhase    map[string]int `json:"byPhase"`
	ByProvider map[string]int `json:"byProvider"`
	ByLocation map[string]int `json:"byLocation"`
	ByPower    map[string]int `json:"byPower"`
	// ByAcquisition counts the hosts acquisition keeps from being
	// Available, neither archived nor Missing: waiting, inProgress, failed
	// and ruledOut.
	ByAcquisition map[string]int `json:"byAcquisition"`
	// WaitDecision counts the hosts that wait for a decision about their
	// disks (the filter disks=decide), neither archived nor Missing.
	WaitDecision int `json:"waitDecision"`
	// ByRescue counts the hosts by where their servers are, seen from the
	// provider's rescue system (the filter rescue), neither archived nor
	// Missing: Ready, Moving, NoAnswer and NotThere. A host whose server
	// nobody moved there, or asked to move, counts only where its account
	// requires that.
	ByRescue map[string]int `json:"byRescue"`
	// AvailableReady counts the Available hosts whose servers wait in the
	// provider's rescue system, ready for an install; the other Available ones
	// run their own systems, or are off.
	AvailableReady int `json:"availableReady"`
	// Unpriced counts the hosts that count in the monthly cost (those
	// that are neither archived nor Missing) but have no price: neither
	// one set by hand nor the provider's. Robot states none.
	Unpriced int `json:"unpriced"`
	// Archived counts the archived hosts, which no other number counts.
	Archived int `json:"archived"`
	// ArchivedListed counts the archived hosts whose server the account
	// still lists (a cancelled Robot server until its term ends): the
	// ISP may still bill them. Those of a deleted account do not count:
	// nothing lists them any more.
	ArchivedListed int `json:"archivedListed"`
}

// Capacity sums the hardware of the hosts that are neither archived nor
// Missing.
type Capacity struct {
	Cores       int64 `json:"cores"`
	Threads     int64 `json:"threads"`
	MemoryBytes int64 `json:"memoryBytes"`
	DiskBytes   int64 `json:"diskBytes"`
}

// Cost is what hosts cost a month in one currency.
type Cost struct {
	Currency string  `json:"currency"`
	Amount   float64 `json:"amount"`
}

// AccountCounts count accounts by their state.
type AccountCounts struct {
	Total   int `json:"total"`
	Ready   int `json:"ready"`
	Failing int `json:"failing"`
}

// hoursPerMonth is what an hourly price is multiplied by.
const hoursPerMonth = 730

var phases = []v1alpha1.HostPhase{v1alpha1.HostPending, v1alpha1.HostAvailable, v1alpha1.HostMaintenance, v1alpha1.HostHeld, v1alpha1.HostClaimed, v1alpha1.HostMissing}
var powerStates = []v1alpha1.PowerState{v1alpha1.PowerOn, v1alpha1.PowerOff, v1alpha1.PowerUnknown}

// handleSummary counts the hosts and accounts of the namespaces where the
// principal holds inventory.read.
func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	scope := listScope(r)
	var hosts v1alpha1.MeshiHostList
	if err := scope.list(ctx, s.opts.Client, &hosts); err != nil {
		return err
	}
	var accounts v1alpha1.MeshiAccountList
	if err := scope.list(ctx, s.opts.Client, &accounts); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, summarize(hosts.Items, accounts.Items))
	return nil
}

// summarize counts hosts and accounts, checking each host in this
// order. Archived hosts count in hosts.archived only: in no other host
// count, not in the capacity, not in the cost and not as unpriced, even
// while the account still lists them. Missing hosts count in the host
// counts only: not in the capacity, not in the cost and not as unpriced
// (their servers are gone from the account), even with a price set by
// hand. The cost sums the others' effective price: spec.price where it
// is set, else the provider's.
func summarize(hosts []v1alpha1.MeshiHost, accounts []v1alpha1.MeshiAccount) Summary {
	sum := Summary{
		Hosts: HostCounts{
			ByPhase: map[string]int{}, ByProvider: map[string]int{}, ByLocation: map[string]int{}, ByPower: map[string]int{},
			ByAcquisition: map[string]int{}, ByRescue: rescueCounts(),
		},
		MonthlyCost: []Cost{},
	}
	for _, p := range phases {
		sum.Hosts.ByPhase[string(p)] = 0
	}
	for _, p := range powerStates {
		sum.Hosts.ByPower[string(p)] = 0
	}
	for _, s := range notAcquiredStates {
		sum.Hosts.ByAcquisition[s] = 0
	}
	// An archived host's Listed condition says what the listing said
	// while its account was there: once the account is gone, nothing
	// lists the server any more.
	syncing := make(map[types.NamespacedName]bool, len(accounts))
	for i := range accounts {
		syncing[types.NamespacedName{Namespace: accounts[i].Namespace, Name: accounts[i].Name}] = true
	}
	cost := map[string]float64{}
	for i := range hosts {
		h := &hosts[i]
		dto := NewHost(h)
		if dto.Phase == string(v1alpha1.HostArchived) {
			sum.Hosts.Archived++
			if meta.IsStatusConditionTrue(h.Status.Conditions, v1alpha1.ConditionListed) &&
				syncing[types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}] {
				sum.Hosts.ArchivedListed++
			}
			continue
		}
		sum.Hosts.Total++
		sum.Hosts.ByPhase[dto.Phase]++
		sum.Hosts.ByPower[dto.Power]++
		if dto.Provider != "" {
			sum.Hosts.ByProvider[dto.Provider]++
		}
		if dto.Location != "" {
			sum.Hosts.ByLocation[dto.Location]++
		}
		if dto.Phase == string(v1alpha1.HostMissing) {
			continue
		}
		if countsNotAcquired(h) {
			sum.Hosts.ByAcquisition[dto.Acquisition.State]++
		}
		if v1alpha1.WaitsForDecision(h) {
			sum.Hosts.WaitDecision++
		}
		if state, ok := v1alpha1.CountedRescueState(h); ok {
			sum.Hosts.ByRescue[state]++
			if state == v1alpha1.InRescueReady && dto.Phase == string(v1alpha1.HostAvailable) {
				sum.Hosts.AvailableReady++
			}
		}
		if hw := dto.Hardware; hw != nil {
			sum.Capacity.Cores += int64(hw.CPU.Cores)
			threads := hw.CPU.Threads
			if threads == 0 {
				threads = hw.CPU.Cores
			}
			sum.Capacity.Threads += int64(threads)
			sum.Capacity.MemoryBytes += hw.MemoryBytes
			for _, d := range hw.Disks {
				sum.Capacity.DiskBytes += d.SizeBytes
			}
		}
		p := dto.Price
		if p == nil || p.Currency == "" {
			sum.Hosts.Unpriced++
			continue
		}
		amount := p.Amount
		if p.Period == "hour" {
			amount *= hoursPerMonth
		}
		cost[p.Currency] += amount
	}
	for c, a := range cost {
		sum.MonthlyCost = append(sum.MonthlyCost, Cost{Currency: c, Amount: math.Round(a*100) / 100})
	}
	slices.SortFunc(sum.MonthlyCost, func(a, b Cost) int {
		switch {
		case a.Currency < b.Currency:
			return -1
		case a.Currency > b.Currency:
			return 1
		}
		return 0
	})
	for i := range accounts {
		a := &accounts[i]
		sum.Accounts.Total++
		switch {
		case accountFailing(a):
			sum.Accounts.Failing++
		case meta.IsStatusConditionTrue(a.Status.Conditions, v1alpha1.ConditionReady):
			sum.Accounts.Ready++
		}
	}
	return sum
}

// accountFailing says whether an account's provider could not be built
// or its last listing failed (a paused account is not failing).
func accountFailing(a *v1alpha1.MeshiAccount) bool {
	if meta.IsStatusConditionFalse(a.Status.Conditions, v1alpha1.ConditionReady) {
		return true
	}
	c := meta.FindStatusCondition(a.Status.Conditions, v1alpha1.ConditionSynced)
	return c != nil && c.Status == metav1.ConditionFalse && c.Reason != "Paused" && !a.Spec.Paused
}
