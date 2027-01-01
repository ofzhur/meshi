// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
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
	// PermissionHostsInstall installs an operating system on a server,
	// decides what happens to its disks, and releases held hosts.
	PermissionHostsInstall = "hosts.install"
)

// The provider capabilities that actions need, as ump names them.
const (
	CapabilityDescribe   = "describe"
	CapabilityPower      = "power"
	CapabilityRescue     = "rescue"
	CapabilityReverseDNS = "rdns"
)

// The steps of acquire-rescue, in order; StepLeaveRescue and
// StepBootBack are its cleanup steps too.
const (
	// StepCheck reads the account's key and the server's power, and
	// refuses what cannot work before anything is armed.
	StepCheck = "check"
	// StepArmRescue arms the provider's rescue system for the server's next
	// start. The server runs on.
	StepArmRescue = "arm-rescue"
	// StepShutDown asks the system that the server runs to shut down, and
	// waits until the provider says that the server is off.
	StepShutDown = "shut-down"
	// StepEnterRescue starts the server into the armed rescue system and
	// waits until that lets meshi in.
	StepEnterRescue = "enter-rescue"
	// StepCollect reads the hardware in the rescue system.
	StepCollect = "collect"
	// StepLeaveRescue disarms the rescue system where it is still armed.
	StepLeaveRescue = "leave-rescue"
	// StepStay leaves the server in the rescue system, where nobody gets in
	// with a password any more.
	StepStay = "stay"
	// StepBootBack starts the server from its disks again, or switches it
	// off again.
	StepBootBack = "boot-back"
)

// The further steps of give-back: check, enter-rescue, collect, leave-rescue and
// stay do there what those of acquire-rescue do. StepSwitchOff is a cleanup step
// too, and so is StepLeaveRescue.
const (
	// StepCompare looks whether the disks still hold what the cluster left
	// there. Nothing is erased where they do not.
	StepCompare = "compare"
	// StepUnbootable erases the partition tables and the small partitions, so
	// that nothing starts from the disks any more.
	StepUnbootable = "unbootable"
	// StepErase erases the disks as a whole, and reads them back.
	StepErase = "erase"
	// StepSwitchOff ends an erase that runs, or switches the server off.
	StepSwitchOff = "switch-off"
	// StepEnd ends the claim.
	StepEnd = "end"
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

// ParamNote is the parameter of accept (why the host is taken as it is)
// and of hold (why the server is left alone).
const ParamNote = "note"

// ParamFolders is the parameter of inspect that measures the folders on a
// system's root two levels deep as well ("true"). What it finds is shown to
// those with the right to install only.
const ParamFolders = "folders"

// ParamDisks is the parameter of release that says what happens to the
// decision about the disks: ReleaseAsk or ReleaseFree.
const ParamDisks = "disks"

// The values of ParamDisks.
const (
	// ReleaseAsk takes the decision about the disks away: somebody decides
	// again.
	ReleaseAsk = "ask"
	// ReleaseFree decides that everything on the disks may be erased, by
	// others too.
	ReleaseFree = "free"
)

// ParamThen is the parameter of acquire-rescue that says where the server is
// left once its hardware was read: ThenBack or ThenWait. Without it the
// server goes back.
const ParamThen = "then"

// The values of ParamThen.
const (
	// ThenBack starts the server from its disks again, or switches it off
	// again where it was off.
	ThenBack = "back"
	// ThenWait leaves it in the rescue system, ready for an install
	// (status.waiting).
	ThenWait = "wait"
)

// ParamHard is the parameter of acquire-rescue that allows the reset of a
// server whose system does not shut down, or of which the provider does not
// say whether it is on ("true"). What that system has not written yet is
// lost. Without it such a server runs on, and the operation fails, unless
// somebody decided that everything on its disks may be erased.
const ParamHard = "hard"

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

// The limits of an action's steps.
const (
	// DefaultStepLimit is how long a run of a step may take when its
	// Limit is 0.
	DefaultStepLimit = 2 * time.Minute
	// MaxSteps is the most forward steps an action has
	// (status.lastOperation.started keeps as many).
	MaxSteps = 32
	// MaxCleanupSteps is the most cleanup steps an operation runs
	// (status.lastOperation.cleanup.steps keeps as many).
	MaxCleanupSteps = 16
	// MaxStepName is the longest name of a step.
	MaxStepName = 64
)

// stepName is the form of a step's name: a lower-case letter, then
// lower-case letters, digits and hyphens.
var stepName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// ActionStep is one step of an action.
//
// +kubebuilder:object:generate=false
type ActionStep struct {
	// Name names the step in status.lastOperation.step; of the form
	// ^[a-z][a-z0-9-]*$, at most MaxStepName characters.
	Name string
	// Limit is how long one run of the step may take; DefaultStepLimit
	// when 0.
	Limit time.Duration
}

// Timeout is how long one run of the step may take: Limit, or
// DefaultStepLimit when Limit is 0.
func (s ActionStep) Timeout() time.Duration {
	if s.Limit <= 0 {
		return DefaultStepLimit
	}
	return s.Limit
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
	// Capabilities are the provider capabilities the action needs, each
	// of them; none for an action that asks the provider nothing (an
	// inspection logs in over SSH).
	Capabilities []string
	// Confirm says that a request of meshi's API must name the host
	// (confirm, the host's object name): the action interrupts whatever
	// runs on the server. A request written as an annotation skips it, as
	// it skips the API's permissions.
	Confirm bool
	// Unclaimed says that the action never runs on a claimed host,
	// whatever the request's force says, but for an install that the machine
	// which claimed the host asked for (AskedByConsumer). Nor do hold and
	// release, which look for a claim themselves, on the copy that they write to.
	Unclaimed bool
	// SparesHeld says that the action never runs on a server that
	// somebody left alone (LeftAlone), whatever the request's force says.
	SparesHeld bool
	// Params are the parameters it takes; none when empty.
	Params []ActionParam
	// Steps are the action's forward steps, in order; at least one. An
	// action of one step runs it in one go and has no cleanup; an action
	// of several records each step in status.lastOperation and resumes
	// at the recorded step after a restart.
	Steps []ActionStep
	// CleanupSteps are the steps the cleanup of an operation of several
	// steps may run (which of them, in which order, the action's cleanup
	// says from its record); none for an action of one step.
	CleanupSteps []ActionStep
	// Deadline is how long an operation of several steps may take from
	// its startedAt until its forward steps end; 0 for an action of one
	// step, whose step's limit bounds it.
	Deadline time.Duration
	// Queued says that meshi asks for the action by itself for a few
	// hosts of an account at a time, so that the hosts of a large account
	// do not take every worker.
	Queued bool
	// HostOnly says that the action changes only the MeshiHost: it asks
	// nothing of the server, the provider or the account, so it needs no
	// capability, and it runs whatever its account is (paused, deleted)
	// and on a Missing host.
	HostOnly bool
	// Own says that meshi asks for the action by itself, and nobody else does:
	// the API refuses it from everybody, whatever they may do.
	Own bool
}

// actionTable is LookupAction's table, one entry per action of Actions.
// The actions of one step name their step after themselves: refresh, the
// power actions and set-rdns may take 10 minutes (on Hetzner Cloud a
// power call waits for the provider's action to finish), inspect the 60
// seconds of an inspection and the 75 of the look at the disks after it
// (internal/inspect's Timeout), acquire the 3 minutes of an acquisition
// and the same 75 seconds (its AcquireTimeout); accept only writes the
// host's status, hold and release only its spec and status.
// acquire-rescue has several steps: one run of shut-down asks the provider
// or looks at the server once and looks again later, for 15 minutes in all;
// one run of enter-rescue waits for the server for a part of its limit and
// looks again later too; and collect has an acquisition's 3 minutes, the 3
// minutes and 15 seconds of the look in a rescue system (RescueLookTimeout)
// and the time the connection takes. Its last step is stay or boot-back, as
// its parameter then says. Its deadline leaves room for a system that takes
// long to shut down and for a wait or two for the provider's rate limit.
var actionTable = map[string]ActionInfo{
	ActionRefresh: {Permission: PermissionHostsOperate, Capabilities: []string{CapabilityDescribe}, Steps: oneStep(ActionRefresh, 10*time.Minute)},
	ActionInspect: {
		Permission: PermissionHostsOperate,
		Params:     []ActionParam{{Name: ParamFolders, Check: CheckFolders}},
		Steps:      oneStep(ActionInspect, 2*time.Minute+15*time.Second),
	},
	ActionAcquire:      {Permission: PermissionHostsOperate, Steps: oneStep(ActionAcquire, 4*time.Minute+15*time.Second), Queued: true},
	ActionPowerOn:      {Permission: PermissionHostsOperate, Capabilities: []string{CapabilityPower}, Steps: oneStep(ActionPowerOn, 10*time.Minute)},
	ActionPowerOff:     {Permission: PermissionHostsOperate, Capabilities: []string{CapabilityPower}, Steps: oneStep(ActionPowerOff, 10*time.Minute)},
	ActionPowerOffHard: {Permission: PermissionHostsOperate, Capabilities: []string{CapabilityPower}, Steps: oneStep(ActionPowerOffHard, 10*time.Minute)},
	ActionReboot:       {Permission: PermissionHostsOperate, Capabilities: []string{CapabilityPower}, Steps: oneStep(ActionReboot, 10*time.Minute)},
	ActionReset:        {Permission: PermissionHostsOperate, Capabilities: []string{CapabilityPower}, Steps: oneStep(ActionReset, 10*time.Minute)},
	ActionAccept: {
		Permission: PermissionHostsUpdate,
		Params:     []ActionParam{{Name: ParamNote, Required: true, Check: CheckAcquisitionNote}},
		Steps:      oneStep(ActionAccept, time.Minute),
	},
	ActionAcquireRescue: {
		Permission:   PermissionHostsUpdate,
		Capabilities: []string{CapabilityRescue, CapabilityPower},
		Confirm:      true,
		Unclaimed:    true,
		SparesHeld:   true,
		Params:       []ActionParam{{Name: ParamThen, Check: CheckThen}, {Name: ParamHard, Check: CheckHard}},
		Steps: []ActionStep{
			{Name: StepCheck, Limit: time.Minute},
			{Name: StepArmRescue, Limit: 2 * time.Minute},
			{Name: StepShutDown, Limit: 2 * time.Minute},
			{Name: StepEnterRescue, Limit: 4 * time.Minute},
			{Name: StepCollect, Limit: 6*time.Minute + 30*time.Second},
			{Name: StepLeaveRescue, Limit: time.Minute},
			{Name: StepStay, Limit: 30 * time.Second},
			{Name: StepBootBack, Limit: 2 * time.Minute},
		},
		CleanupSteps: []ActionStep{
			{Name: StepLeaveRescue, Limit: time.Minute},
			{Name: StepBootBack, Limit: 2 * time.Minute},
		},
		Deadline: time.Hour,
	},
	ActionSetRDNS: {
		Permission:   PermissionHostsUpdate,
		Capabilities: []string{CapabilityReverseDNS},
		Params: []ActionParam{
			{Name: ParamIP, Required: true, Check: CheckAddress},
			{Name: ParamName, Required: true, Check: CheckPTRName},
		},
		Steps: oneStep(ActionSetRDNS, 10*time.Minute),
	},
	// Leaving a server alone is the careful direction: it needs less than
	// the release, which frees the host for what erases its disks.
	ActionHold: {
		Permission: PermissionHostsUpdate,
		Params:     []ActionParam{{Name: ParamNote, Check: CheckHoldNote}},
		Steps:      oneStep(ActionHold, time.Minute),
		HostOnly:   true,
	},
	ActionRelease: {
		Permission: PermissionHostsInstall,
		Params:     []ActionParam{{Name: ParamDisks, Check: CheckReleaseDisks}},
		Steps:      oneStep(ActionRelease, time.Minute),
		HostOnly:   true,
	},
	// An install waits for the server for a part of a step's limit and
	// looks again later, as acquire-rescue does; run-installer starts the
	// installer and follows it for 45 seconds at a time.
	ActionInstall: {
		Permission:   PermissionHostsInstall,
		Capabilities: []string{CapabilityRescue, CapabilityPower},
		Confirm:      true,
		Unclaimed:    true,
		SparesHeld:   true,
		Params: []ActionParam{
			{Name: ParamProfile, Required: true, Check: CheckProfileName},
			{Name: ParamProfileSource, Check: CheckProfileSource},
			{Name: ParamHostname, Required: true, Check: CheckHostname},
			{Name: ParamDecision, Check: CheckDecisionHash},
			{Name: ParamNetworkFromConfig, Check: CheckNetworkFromConfig},
		},
		Steps: []ActionStep{
			{Name: StepHold, Limit: 30 * time.Second},
			{Name: StepCheck, Limit: time.Minute},
			{Name: StepLook, Limit: 90 * time.Second},
			{Name: StepEnterProviderRescue, Limit: 4 * time.Minute},
			{Name: StepLoadImage, Limit: 10 * time.Minute},
			{Name: StepWaitImage, Limit: 2 * time.Minute},
			{Name: StepCheckDisks, Limit: 4 * time.Minute},
			{Name: StepTakeDecision, Limit: 30 * time.Second},
			{Name: StepRunInstaller, Limit: 2 * time.Minute},
			{Name: StepBootFromDisks, Limit: time.Minute},
			{Name: StepReboot, Limit: 3 * time.Minute},
			{Name: StepVerify, Limit: 2 * time.Minute},
			{Name: StepLookAfter, Limit: 90 * time.Second},
		},
		CleanupSteps: []ActionStep{
			{Name: StepLeaveRescue, Limit: time.Minute},
			{Name: StepBootBack, Limit: 2 * time.Minute},
			{Name: StepRestoreHold, Limit: 30 * time.Second},
		},
		Deadline: 90 * time.Minute,
	},
	// check logs in to the system that runs, and looks at its disks, where that
	// lets meshi in. unbootable and erase ask ump how far the erase is, which
	// takes seconds, or minutes where one of the disks hardly answers: the look at
	// the disks may take 10 minutes then, and the start of the erase 5. The erase
	// itself runs in the rescue system, for hours perhaps, and no worker waits for it.
	ActionGiveBack: {
		Permission:   PermissionHostsInstall,
		Capabilities: []string{CapabilityRescue, CapabilityPower},
		Own:          true,
		Steps: []ActionStep{
			{Name: StepCheck, Limit: 5 * time.Minute},
			{Name: StepEnterRescue, Limit: 4 * time.Minute},
			{Name: StepCompare, Limit: 6*time.Minute + 30*time.Second},
			{Name: StepUnbootable, Limit: 17 * time.Minute},
			{Name: StepErase, Limit: 17 * time.Minute},
			{Name: StepCollect, Limit: 6*time.Minute + 30*time.Second},
			{Name: StepLeaveRescue, Limit: time.Minute},
			{Name: StepStay, Limit: 30 * time.Second},
			{Name: StepSwitchOff, Limit: 4 * time.Minute},
			{Name: StepEnd, Limit: time.Minute},
		},
		CleanupSteps: []ActionStep{
			{Name: StepSwitchOff, Limit: 4 * time.Minute},
			{Name: StepLeaveRescue, Limit: time.Minute},
		},
		Deadline: 72 * time.Hour,
	},
}

// oneStep is the step of an action of one step: named after the action.
func oneStep(action string, limit time.Duration) []ActionStep {
	return []ActionStep{{Name: action, Limit: limit}}
}

// LookupAction says what an action needs and takes; false for an action
// that is not one of Actions.
func LookupAction(action string) (ActionInfo, bool) {
	info, ok := actionTable[action]
	if !ok {
		return ActionInfo{}, false
	}
	info.Capabilities = slices.Clone(info.Capabilities)
	info.Params = slices.Clone(info.Params)
	info.Steps = slices.Clone(info.Steps)
	info.CleanupSteps = slices.Clone(info.CleanupSteps)
	return info, true
}

// MultiStep says whether the action has several steps: its operations
// record each step, resume after a restart at the recorded step and
// clean up when they end without success.
func (a ActionInfo) MultiStep() bool { return len(a.Steps) > 1 }

// StepNames are the names of the action's forward steps, in order.
func (a ActionInfo) StepNames() []string { return stepNames(a.Steps) }

// Step is the forward step of that name; false for none.
func (a ActionInfo) Step(name string) (ActionStep, bool) { return findStep(a.Steps, name) }

// CleanupStep is the cleanup step of that name; false for none.
func (a ActionInfo) CleanupStep(name string) (ActionStep, bool) {
	return findStep(a.CleanupSteps, name)
}

func stepNames(steps []ActionStep) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.Name)
	}
	return out
}

func findStep(steps []ActionStep, name string) (ActionStep, bool) {
	for _, s := range steps {
		if s.Name == name {
			return s, true
		}
	}
	return ActionStep{}, false
}

// Check says what is wrong with an action's steps: at least one forward
// step and at most MaxSteps, at most MaxCleanupSteps cleanup steps,
// names of the form ^[a-z][a-z0-9-]*$ of at most MaxStepName characters
// and each once, no negative limit; an action of several steps has a
// deadline, one of one step neither a deadline nor cleanup steps; one that
// changes only the host needs no capability and has one step.
func (a ActionInfo) Check() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch n := len(a.Steps); {
	case n == 0:
		add("no steps")
	case n > MaxSteps:
		add("%d steps, at most %d", n, MaxSteps)
	}
	if n := len(a.CleanupSteps); n > MaxCleanupSteps {
		add("%d cleanup steps, at most %d", n, MaxCleanupSteps)
	}
	for _, list := range [][]ActionStep{a.Steps, a.CleanupSteps} {
		seen := map[string]bool{}
		for _, s := range list {
			switch {
			case len(s.Name) > MaxStepName || !stepName.MatchString(s.Name):
				add("%q is no step name: a lower-case letter, then lower-case letters, digits and hyphens, at most %d characters", truncateText(s.Name, 64), MaxStepName)
			case seen[s.Name]:
				add("step %s is there twice", s.Name)
			}
			seen[s.Name] = true
			if s.Limit < 0 {
				add("step %s has a negative limit", s.Name)
			}
		}
	}
	switch {
	case a.MultiStep() && a.Deadline <= 0:
		add("an action of several steps needs a deadline")
	case !a.MultiStep() && a.Deadline != 0:
		add("an action of one step has no deadline (its step's limit bounds it)")
	case !a.MultiStep() && len(a.CleanupSteps) > 0:
		add("an action of one step has no cleanup steps")
	}
	if a.HostOnly && len(a.Capabilities) > 0 {
		add("an action that changes only the host needs no capability (%s)", strings.Join(a.Capabilities, ", "))
	}
	if a.HostOnly && len(a.Steps) > 1 {
		add("an action that changes only the host has one step: the steps of several run with the account")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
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
	if len(out) == 0 {
		// an action whose parameters may all be left out
		return nil, nil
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

// CheckFolders checks inspect's folders: true, or nothing.
func CheckFolders(v string) (string, error) {
	if v != "true" {
		return "", fmt.Errorf("%q is not true: leave it out not to measure the folders", truncateText(v, 64))
	}
	return v, nil
}

// CheckReleaseDisks checks release's disks: ask or free.
func CheckReleaseDisks(v string) (string, error) {
	if v != ReleaseAsk && v != ReleaseFree {
		return "", fmt.Errorf("%q is neither %s nor %s", truncateText(v, 64), ReleaseAsk, ReleaseFree)
	}
	return v, nil
}

// CheckThen checks acquire-rescue's then: wait or back.
func CheckThen(v string) (string, error) {
	if v != ThenWait && v != ThenBack {
		return "", fmt.Errorf("%q is neither %s nor %s", truncateText(v, 64), ThenWait, ThenBack)
	}
	return v, nil
}

// CheckHard checks acquire-rescue's hard: true, or nothing.
func CheckHard(v string) (string, error) {
	if v != "true" {
		return "", fmt.Errorf("%q is not true: leave it out not to allow the reset", truncateText(v, 64))
	}
	return v, nil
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
