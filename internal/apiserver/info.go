// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"math"
	"net/http"
	"slices"
	"sort"

	"github.com/ofzhur/ump/pkg/provider"
	_ "github.com/ofzhur/ump/pkg/provider/all" // registers ump's provider types
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Info is the answer of GET /api/v1/info.
type Info struct {
	Version          string   `json:"version"`
	Role             string   `json:"role"`
	AuthMode         string   `json:"authMode"`
	DefaultNamespace string   `json:"defaultNamespace"`
	Namespaces       []string `json:"namespaces"`
	ReadOnly         bool     `json:"readOnly"`
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	nss := map[string]bool{s.opts.DefaultNamespace: true}
	var accounts v1alpha1.MeshiAccountList
	if err := s.opts.Client.List(ctx, &accounts); err != nil {
		return err
	}
	for i := range accounts.Items {
		nss[accounts.Items[i].Namespace] = true
	}
	var hosts v1alpha1.MeshiHostList
	if err := s.opts.Client.List(ctx, &hosts); err != nil {
		return err
	}
	for i := range hosts.Items {
		nss[hosts.Items[i].Namespace] = true
	}
	names := make([]string, 0, len(nss))
	for ns := range nss {
		names = append(names, ns)
	}
	sort.Strings(names)
	role := RoleFrom(ctx)
	writeJSON(w, http.StatusOK, Info{
		Version:          s.opts.Version,
		Role:             string(role),
		AuthMode:         s.opts.AuthMode,
		DefaultNamespace: s.opts.DefaultNamespace,
		Namespaces:       names,
		ReadOnly:         role != RoleAdmin,
	})
	return nil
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
}

// Capacity sums the hardware of the hosts that are not Missing.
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

var phases = []v1alpha1.HostPhase{v1alpha1.HostPending, v1alpha1.HostAvailable, v1alpha1.HostMaintenance, v1alpha1.HostClaimed, v1alpha1.HostMissing}
var powerStates = []v1alpha1.PowerState{v1alpha1.PowerOn, v1alpha1.PowerOff, v1alpha1.PowerUnknown}

func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var opts []client.ListOption
	if ns := r.URL.Query().Get("namespace"); ns != "" {
		opts = append(opts, client.InNamespace(ns))
	}
	var hosts v1alpha1.MeshiHostList
	if err := s.opts.Client.List(ctx, &hosts, opts...); err != nil {
		return err
	}
	var accounts v1alpha1.MeshiAccountList
	if err := s.opts.Client.List(ctx, &accounts, opts...); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, summarize(hosts.Items, accounts.Items))
	return nil
}

// summarize counts hosts and accounts. Missing hosts count in the host
// counts only: not in the capacity and not in the cost (their servers
// are gone from the account).
func summarize(hosts []v1alpha1.MeshiHost, accounts []v1alpha1.MeshiAccount) Summary {
	sum := Summary{
		Hosts: HostCounts{
			ByPhase: map[string]int{}, ByProvider: map[string]int{}, ByLocation: map[string]int{}, ByPower: map[string]int{},
		},
		MonthlyCost: []Cost{},
	}
	for _, p := range phases {
		sum.Hosts.ByPhase[string(p)] = 0
	}
	for _, p := range powerStates {
		sum.Hosts.ByPower[string(p)] = 0
	}
	cost := map[string]float64{}
	for i := range hosts {
		h := &hosts[i]
		dto := NewHost(h)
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
		if p := dto.Price; p != nil && p.Currency != "" {
			amount := p.Amount
			if p.Period == "hour" {
				amount *= hoursPerMonth
			}
			cost[p.Currency] += amount
		}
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
