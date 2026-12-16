// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The permissions of meshi's API that actions need, as
// internal/auth/authz names them.
const (
	// PermissionHostsOperate runs operations; every action needs it.
	PermissionHostsOperate = "hosts.operate"
	// PermissionHostsUpdate changes what a host is; an action that
	// changes a setting of the server at the ISP needs it too.
	PermissionHostsUpdate = "hosts.update"
)

// The provider capabilities that actions need, as ump names them.
const (
	CapabilityDescribe   = "describe"
	CapabilityPower      = "power"
	CapabilityReverseDNS = "rdns"
)

// The parameters of set-rdns.
const (
	// ParamIP is the address whose entry is set: one of the host's
	// public addresses, or one inside its IPv6 prefix.
	ParamIP = "ip"
	// ParamName is the name the address is to point to; empty removes
	// the entry.
	ParamName = "name"
)

// The limits of an operation request's parameters.
const (
	// MaxParams is how many parameters a request may have.
	MaxParams = 16
	// MaxParamValueLength is the longest value of a parameter, in bytes.
	MaxParamValueLength = 256
	// MaxPTRNameLength is the longest reverse DNS name, without the
	// trailing dot.
	MaxPTRNameLength = 253
)

// paramKey is the form of a parameter's name: a lower-case letter, then
// letters and digits, at most 32 characters.
var paramKey = regexp.MustCompile(`^[a-z][a-zA-Z0-9]{0,31}$`)

// ActionParam is a parameter an action takes.
//
// +kubebuilder:object:generate=false
type ActionParam struct {
	// Name is the parameter's key in params.
	Name string
	// Required says the request must have it (it may still be empty
	// where Check takes "").
	Required bool
	// Check checks a value and returns it as the action uses it.
	Check func(value string) (string, error)
}

// ActionInfo is what an action needs and takes: the table the API and
// the host controller both check requests against.
//
// +kubebuilder:object:generate=false
type ActionInfo struct {
	// Permission is the permission of meshi's API the action needs. The
	// actions route needs hosts.operate whatever the action; an action
	// with another permission needs that one too.
	Permission string
	// Capability is the provider capability the action needs; "" for
	// none (an inspection logs in over SSH).
	Capability string
	// Params are the parameters it takes; none when empty.
	Params []ActionParam
}

// actionTable is LookupAction's table, one entry per action of Actions.
var actionTable = map[string]ActionInfo{
	ActionRefresh:      {Permission: PermissionHostsOperate, Capability: CapabilityDescribe},
	ActionInspect:      {Permission: PermissionHostsOperate},
	ActionPowerOn:      {Permission: PermissionHostsOperate, Capability: CapabilityPower},
	ActionPowerOff:     {Permission: PermissionHostsOperate, Capability: CapabilityPower},
	ActionPowerOffHard: {Permission: PermissionHostsOperate, Capability: CapabilityPower},
	ActionReboot:       {Permission: PermissionHostsOperate, Capability: CapabilityPower},
	ActionReset:        {Permission: PermissionHostsOperate, Capability: CapabilityPower},
	ActionSetRDNS: {
		Permission: PermissionHostsUpdate,
		Capability: CapabilityReverseDNS,
		Params: []ActionParam{
			{Name: ParamIP, Required: true, Check: CheckAddress},
			{Name: ParamName, Required: true, Check: CheckPTRName},
		},
	},
}

// LookupAction says what an action needs and takes; false for an action
// that is not one of Actions.
func LookupAction(action string) (ActionInfo, bool) {
	info, ok := actionTable[action]
	if !ok {
		return ActionInfo{}, false
	}
	info.Params = slices.Clone(info.Params)
	return info, true
}

// ParamNames are the names of the parameters an action takes.
func (a ActionInfo) ParamNames() []string {
	out := make([]string, 0, len(a.Params))
	for _, p := range a.Params {
		out = append(out, p.Name)
	}
	return out
}

// ParamProblem is what is wrong with an operation request's parameters.
type ParamProblem struct {
	// Field is "params" for the parameters as a whole, "params.<name>"
	// for one.
	Field string
	// Problem says what is wrong.
	Problem string
}

func (p ParamProblem) String() string { return p.Field + ": " + p.Problem }

// ParamProblems are what CheckParams found; as an error, "field:
// problem; field: problem".
type ParamProblems []ParamProblem

func (ps ParamProblems) Error() string {
	parts := make([]string, 0, len(ps))
	for _, p := range ps {
		parts = append(parts, p.String())
	}
	return strings.Join(parts, "; ")
}

// CheckParams checks an operation request's parameters against what its
// action takes: at most MaxParams, names of the form paramKey, values of
// at most MaxParamValueLength bytes of text without control characters,
// none the action does not take, every one it requires, each as its
// check takes it. It returns the parameters as the action uses them (a
// check may normalize a value), nil for none, or the problems. An
// unknown action takes no parameters.
func CheckParams(action string, params map[string]string) (map[string]string, ParamProblems) {
	info, _ := LookupAction(action)
	var problems ParamProblems
	add := func(field, format string, args ...any) {
		problems = append(problems, ParamProblem{Field: field, Problem: fmt.Sprintf(format, args...)})
	}
	if len(params) == 0 && len(info.Params) == 0 {
		return nil, nil
	}
	if len(info.Params) == 0 {
		add("params", "%s takes no parameters", actionName(action))
		return nil, problems
	}
	if len(params) > MaxParams {
		add("params", "at most %d parameters, not %d", MaxParams, len(params))
		return nil, problems
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	takes := info.ParamNames()
	for _, k := range keys {
		v := params[k]
		field := "params." + k
		switch {
		case !paramKey.MatchString(k):
			add("params", "%q is no parameter name: a lower-case letter, then letters and digits, at most 32 characters", truncateText(k, 64))
		case !slices.Contains(takes, k):
			add(field, "%s takes no parameter %s (it takes %s)", action, k, strings.Join(takes, " and "))
		case len(v) > MaxParamValueLength:
			add(field, "is longer than %d bytes", MaxParamValueLength)
		case !isText(v):
			add(field, "must be text without control characters")
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	out := make(map[string]string, len(info.Params))
	for _, p := range info.Params {
		v, ok := params[p.Name]
		if !ok {
			if p.Required {
				add("params."+p.Name, "is required")
			}
			continue
		}
		if p.Check != nil {
			checked, err := p.Check(v)
			if err != nil {
				add("params."+p.Name, "%v", err)
				continue
			}
			v = checked
		}
		out[p.Name] = v
	}
	if len(problems) > 0 {
		return nil, problems
	}
	return out, nil
}

// actionName is an action for messages: quoted when it is none of
// Actions.
func actionName(action string) string {
	if slices.Contains(Actions, action) {
		return action
	}
	return fmt.Sprintf("%q", truncateText(action, 64))
}

// isText says whether s is valid UTF-8 without control characters.
func isText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func truncateText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// CheckAddress checks an IP address parameter and returns it in its
// canonical form (lower-case IPv6, an IPv4-mapped IPv6 address as IPv4).
func CheckAddress(v string) (string, error) {
	a, err := netip.ParseAddr(v)
	if err != nil || a.Zone() != "" {
		return "", fmt.Errorf("%q is no IP address", truncateText(v, 64))
	}
	return a.Unmap().String(), nil
}

// CheckPTRName checks a name for a reverse DNS entry and returns it as it
// is to be set: "" (no entry) stays ""; otherwise one trailing dot is
// trimmed, and the rest must be a fully qualified host name: labels of 1
// to 63 letters, digits and hyphens, none starting or ending with a
// hyphen, at least two of them, the last not all digits (that would be
// an address), at most MaxPTRNameLength characters.
func CheckPTRName(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	name := strings.TrimSuffix(v, ".")
	shown := truncateText(v, 64)
	if name == "" {
		return "", fmt.Errorf("%q is no host name", shown)
	}
	if len(name) > MaxPTRNameLength {
		return "", fmt.Errorf("is longer than %d characters", MaxPTRNameLength)
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("%q is no fully qualified host name (such as host.example.com)", shown)
	}
	for _, l := range labels {
		switch {
		case l == "":
			return "", fmt.Errorf("%q has an empty label", shown)
		case len(l) > 63:
			return "", fmt.Errorf("%q has a label longer than 63 characters", shown)
		case strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-"):
			return "", fmt.Errorf("%q has a label that starts or ends with a hyphen", shown)
		case strings.IndexFunc(l, func(r rune) bool { return !isHostNameRune(r) }) >= 0:
			return "", fmt.Errorf("%q is no host name: letters, digits, hyphens and dots only", shown)
		}
	}
	if last := labels[len(labels)-1]; strings.IndexFunc(last, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
		return "", fmt.Errorf("%q ends in a number: a host name, not an address", shown)
	}
	return name, nil
}

func isHostNameRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
}

// HasAddress says whether addr is one of a host's public addresses: its
// primary IPv4, its IPv6 address or inside its IPv6 prefix, or an
// address of its reverse DNS entries (status.reverseDNS: the provider's
// other addresses of the server that have one).
func HasAddress(h *MeshiHost, addr netip.Addr) bool {
	addr = addr.Unmap()
	same := func(s string) bool {
		a, err := netip.ParseAddr(s)
		return err == nil && a.Unmap() == addr
	}
	st := &h.Status
	if same(st.Addresses.IPv4) {
		return true
	}
	if v6 := st.Addresses.IPv6; v6 != "" {
		if p, err := netip.ParsePrefix(v6); err == nil {
			if p.Contains(addr) {
				return true
			}
		} else if same(v6) {
			return true
		}
	}
	for _, e := range st.ReverseDNS {
		if same(e.Address) {
			return true
		}
	}
	return false
}

// PublicAddresses are a host's public addresses for messages: its IPv4
// and its IPv6 address or prefix.
func PublicAddresses(h *MeshiHost) string {
	var out []string
	for _, a := range []string{h.Status.Addresses.IPv4, h.Status.Addresses.IPv6} {
		if a != "" {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return "none known"
	}
	return strings.Join(out, ", ")
}
