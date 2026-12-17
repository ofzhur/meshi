// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/provider"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
)

// The envtest suite proves the framework of operations of several steps
// with an action of its own, test-steps, which exists in the tests only:
// TestMain appends it to v1alpha1.Actions, wraps lookupAction with its
// table entry and adds its code to stepsTable (registerTestSteps). Its
// steps run against a fake machine per host (stepsFake), which counts
// each side effect and checks that the step recorded its start before
// it; arm builds the account's provider first, from its credentials.
//
//	arm   (Check)  one side effect, arm; its check asks the machine
//	wait  (Repeat) looks again until the time its checkpoint names
//	copy  (Own)    two side effects, copy-1 and copy-2, each recorded;
//	               once it started, the cleanup no longer disarms
//	boot  (None)   one side effect, boot; done, the power is on
//	               (it looks again, which it may not, when the machine
//	               says so)
//
// The cleanup: disarm (Repeat) when arm started and copy did not, then
// release (Repeat), which fails while the machine says so.

const actionTestSteps = "test-steps"

// The test machine's cleanup leaves.
const (
	leavesDisarm  = "the test machine may still be armed"
	leavesRelease = "the test machine may still be held"
)

// testStepsInfo is test-steps' table entry: four steps, two cleanup
// steps, a deadline of ten minutes; boot may take two seconds.
func testStepsInfo() v1alpha1.ActionInfo {
	return v1alpha1.ActionInfo{
		Permission: v1alpha1.PermissionHostsOperate,
		Steps: []v1alpha1.ActionStep{
			{Name: "arm"}, {Name: "wait"}, {Name: "copy"}, {Name: "boot", Limit: 2 * time.Second},
		},
		CleanupSteps: []v1alpha1.ActionStep{{Name: "disarm"}, {Name: "release"}},
		Deadline:     10 * time.Minute,
	}
}

// testStepsCode is test-steps' code.
var testStepsCode = actionCode{
	steps: map[string]stepCode{
		"arm":  {resume: resumeCheck, run: runArm, check: checkArm},
		"wait": {resume: resumeRepeat, run: runWait},
		"copy": {resume: resumeOwn, run: runCopy},
		"boot": {resume: resumeNone, run: runBoot},
	},
	cleanupSteps: map[string]stepCode{
		"disarm":  {resume: resumeRepeat, run: runDisarm, leaves: leavesDisarm},
		"release": {resume: resumeRepeat, run: runRelease, leaves: leavesRelease},
	},
	cleanup: func(op *v1alpha1.OperationStatus) []string {
		switch {
		case slices.Contains(op.Started, "copy"):
			return []string{"release"}
		case slices.Contains(op.Started, "arm"):
			return []string{"disarm", "release"}
		}
		return nil
	},
}

var registerOnce sync.Once

// registerTestSteps adds test-steps to the actions, the table and the
// code (TestMain, before any test).
func registerTestSteps() {
	registerOnce.Do(func() {
		v1alpha1.Actions = append(v1alpha1.Actions, actionTestSteps)
		orig := lookupAction
		lookupAction = func(action string) (v1alpha1.ActionInfo, bool) {
			if action == actionTestSteps {
				return testStepsInfo(), true
			}
			return orig(action)
		}
		stepsTable[actionTestSteps] = testStepsCode
	})
}

// stepsFake is the test machines of test-steps, by host.
var stepsFake = &fakeMachines{machines: map[types.NamespacedName]*fakeMachine{}}

type fakeMachines struct {
	mu       sync.Mutex
	machines map[types.NamespacedName]*fakeMachine
}

// fakeMachine is a host's test machine: what happened to it, and how its
// steps go.
type fakeMachine struct {
	mu sync.Mutex
	// effects are the side effects, in order.
	effects []string
	// violations are the side effects whose step had not recorded its
	// start (and checkpoint) before them.
	violations []string
	// progress is the progress line each side effect found recorded.
	progress map[string]string
	armed    bool

	// armCheck, when set, is what arm's check says.
	armCheck *checkVerdict
	// waitFor is how long wait waits; 0: not at all.
	waitFor time.Duration
	// rateLimited are how often a side effect is refused for the
	// provider's rate limit before it goes through.
	rateLimited map[string]int
	// fail are the side effects that fail, with their error.
	fail map[string]error
	// block is a side effect that waits until its step's limit ends it.
	block string
	// stop stops the reconcile ("<effect>:before", "<effect>:after"):
	// cancel is called, as when meshi stops.
	stop   map[string]bool
	cancel context.CancelFunc
	// beforeRecord runs in a step before its record of that side effect.
	beforeRecord map[string]func()
	// hugeCheckpoint has copy record a checkpoint larger than 64 KiB.
	hugeCheckpoint bool
	// releaseRefused has release fail.
	releaseRefused bool
	// bootAgain has boot, a step that cannot be resumed, look again.
	bootAgain bool
	// runs counts the runs of each step.
	runs map[string]int
}

// machine is the test machine of a host, new on first use.
func (f *fakeMachines) machine(key types.NamespacedName) *fakeMachine {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.machines[key]
	if m == nil {
		m = &fakeMachine{progress: map[string]string{}, rateLimited: map[string]int{}, fail: map[string]error{},
			stop: map[string]bool{}, beforeRecord: map[string]func(){}, runs: map[string]int{}}
		f.machines[key] = m
	}
	return m
}

func machineOf(s *stepRun) *fakeMachine {
	return stepsFake.machine(types.NamespacedName{Namespace: s.host.Namespace, Name: s.host.Name})
}

func (m *fakeMachine) set(fn func(m *fakeMachine)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn(m)
}

// machineState is what happened to a test machine.
type machineState struct {
	effects, violations []string
	progress            map[string]string
	runs                map[string]int
	armed               bool
}

func (m *fakeMachine) get() machineState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return machineState{effects: slices.Clone(m.effects), violations: slices.Clone(m.violations), armed: m.armed, runs: cloneCounts(m.runs), progress: cloneStrings(m.progress)}
}

func cloneCounts(in map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneStrings(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *fakeMachine) ran(step string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs[step]++
}

// record runs the step's beforeRecord hook, then its record.
func (m *fakeMachine) record(ctx context.Context, s *stepRun, effect, checkpoint, progress string) error {
	m.mu.Lock()
	hook := m.beforeRecord[effect]
	delete(m.beforeRecord, effect)
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	return s.record(ctx, checkpoint, progress)
}

// effect is a side effect of a step: it checks that the step recorded
// its start and its checkpoint before it, then does what the machine is
// set to: stop meshi, refuse for the rate limit, fail, block, or go
// through.
func (m *fakeMachine) effect(ctx context.Context, s *stepRun, name string) error {
	h, err := s.r.freshHost(ctx, types.NamespacedName{Namespace: s.host.Namespace, Name: s.host.Name})
	if err != nil {
		return err
	}
	op := h.Status.LastOperation
	recorded := op != nil && op.Step == s.step && op.StepStartedAt != nil && op.Checkpoint == s.checkpoint() &&
		(s.cleaning || slices.Contains(op.Started, s.step))
	m.mu.Lock()
	if !recorded {
		m.violations = append(m.violations, name)
	}
	if op != nil {
		m.progress[name] = op.Progress
	}
	stop := func(when string) bool {
		if m.stop[name+":"+when] && m.cancel != nil {
			delete(m.stop, name+":"+when)
			m.cancel()
			return true
		}
		return false
	}
	if stop("before") {
		m.mu.Unlock()
		return context.Canceled
	}
	if n := m.rateLimited[name]; n > 0 {
		m.rateLimited[name] = n - 1
		m.mu.Unlock()
		return fmt.Errorf("%s: %w", name, &provider.APIError{Provider: "test", Status: http.StatusTooManyRequests, Message: "rate limit exceeded"})
	}
	if err := m.fail[name]; err != nil {
		m.mu.Unlock()
		return err
	}
	if m.block == name {
		m.mu.Unlock()
		<-ctx.Done()
		return ctx.Err()
	}
	m.effects = append(m.effects, name)
	switch name {
	case "arm":
		m.armed = true
	case "disarm":
		m.armed = false
	}
	stopped := stop("after")
	m.mu.Unlock()
	if stopped {
		return context.Canceled
	}
	return nil
}

func runArm(ctx context.Context, s *stepRun) stepOutcome {
	m := machineOf(s)
	m.ran("arm")
	// the account's provider, built from its credentials Secret (the
	// password the tests plant), as a step that calls the ISP builds it
	if _, err := s.provider(ctx); err != nil {
		return stepFailed(err)
	}
	if err := m.record(ctx, s, "arm", `{"arm":"started"}`, "arming"); err != nil {
		return stepFailed(err)
	}
	if err := m.effect(ctx, s, "arm"); err != nil {
		return stepFailed(err)
	}
	return stepNext("wait").with(`{"arm":"done"}`, "armed")
}

func checkArm(_ context.Context, s *stepRun) (stepOutcome, checkVerdict) {
	m := machineOf(s)
	m.ran("arm-check")
	m.mu.Lock()
	verdict := checkNotDone
	if m.armed {
		verdict = checkDone
	}
	if m.armCheck != nil {
		verdict = *m.armCheck
	}
	m.mu.Unlock()
	if verdict == checkDone {
		return stepNext("wait").with(`{"arm":"done"}`, "armed, as the check says"), checkDone
	}
	return stepOutcome{}, verdict
}

// waitCheckpoint is wait's checkpoint: until when it waits.
type waitCheckpoint struct {
	Until time.Time `json:"until"`
}

func runWait(ctx context.Context, s *stepRun) stepOutcome {
	m := machineOf(s)
	m.ran("wait")
	m.mu.Lock()
	waitFor := m.waitFor
	m.mu.Unlock()
	var cp waitCheckpoint
	_ = json.Unmarshal([]byte(s.checkpoint()), &cp)
	now := s.r.now()
	if cp.Until.IsZero() {
		if waitFor <= 0 {
			return stepNext("copy").with("", "no wait")
		}
		cp.Until = now.Add(waitFor).UTC()
		b, _ := json.Marshal(cp)
		if err := s.record(ctx, string(b), "waiting until "+cp.Until.Format(time.RFC3339)); err != nil {
			return stepFailed(err)
		}
		return stepAgain(waitFor)
	}
	if now.Before(cp.Until) {
		return stepAgain(cp.Until.Sub(now))
	}
	return stepNext("copy").with("", "waited")
}

// copyCheckpoint is copy's checkpoint: the side effects whose start it
// recorded.
type copyCheckpoint struct {
	Copy []string `json:"copy"`
	Pad  string   `json:"pad,omitempty"`
}

func runCopy(ctx context.Context, s *stepRun) stepOutcome {
	m := machineOf(s)
	m.ran("copy")
	m.mu.Lock()
	huge := m.hugeCheckpoint
	m.mu.Unlock()
	var cp copyCheckpoint
	_ = json.Unmarshal([]byte(s.checkpoint()), &cp)
	for _, part := range []string{"copy-1", "copy-2"} {
		if slices.Contains(cp.Copy, part) {
			// its start is recorded: it went through before (Own)
			continue
		}
		cp.Copy = append(cp.Copy, part)
		if huge {
			cp.Pad = strings.Repeat("x", MaxCheckpoint)
		}
		b, _ := json.Marshal(cp)
		if err := m.record(ctx, s, part, string(b), "copying "+part); err != nil {
			return stepFailed(err)
		}
		if err := m.effect(ctx, s, part); err != nil {
			return stepFailed(err)
		}
	}
	b, _ := json.Marshal(cp)
	return stepNext("boot").with(string(b), "copied")
}

func runBoot(ctx context.Context, s *stepRun) stepOutcome {
	m := machineOf(s)
	m.ran("boot")
	m.mu.Lock()
	again := m.bootAgain
	m.mu.Unlock()
	if again {
		return stepAgain(time.Minute)
	}
	if err := m.record(ctx, s, "boot", s.checkpoint(), "booting"); err != nil {
		return stepFailed(err)
	}
	if err := m.effect(ctx, s, "boot"); err != nil {
		return stepFailed(err)
	}
	return stepDone(outcome{message: "test-steps done", mutate: func(h *v1alpha1.MeshiHost) { h.Status.Power = v1alpha1.PowerOn }})
}

func runDisarm(ctx context.Context, s *stepRun) stepOutcome {
	m := machineOf(s)
	m.ran("disarm")
	if err := m.record(ctx, s, "disarm", s.checkpoint(), "disarming"); err != nil {
		return stepFailed(err)
	}
	if err := m.effect(ctx, s, "disarm"); err != nil {
		return stepFailed(err)
	}
	return stepDone(outcome{})
}

func runRelease(ctx context.Context, s *stepRun) stepOutcome {
	m := machineOf(s)
	m.ran("release")
	if err := m.record(ctx, s, "release", s.checkpoint(), "releasing"); err != nil {
		return stepFailed(err)
	}
	m.mu.Lock()
	refused := m.releaseRefused
	m.mu.Unlock()
	if refused {
		return stepFailed(errors.New("the test machine refuses the release"))
	}
	if err := m.effect(ctx, s, "release"); err != nil {
		return stepFailed(err)
	}
	return stepDone(outcome{})
}

// TestStepsTable checks the code against the table: every step and
// cleanup step of every action has code, no code lacks a table entry,
// cleanup steps are never None and say what they leave, an action of one
// step runs in one go with the resume rule its repeatability says, an
// action of several steps has run functions, a check where it checks, a
// cleanup where it has cleanup steps, and a deadline.
func TestStepsTable(t *testing.T) {
	for _, action := range v1alpha1.Actions {
		info, ok := lookupAction(action)
		if !ok {
			t.Errorf("%s is not in the table", action)
			continue
		}
		if err := info.Check(); err != nil {
			t.Errorf("%s: %v", action, err)
		}
		code, ok := stepsTable[action]
		if !ok {
			t.Errorf("%s has no code", action)
			continue
		}
		for _, step := range info.Steps {
			sc, ok := code.steps[step.Name]
			switch {
			case !ok:
				t.Errorf("step %s of %s has no code", step.Name, action)
			case info.MultiStep() && (sc.run == nil || sc.once != nil):
				t.Errorf("step %s of %s, an action of several steps, needs a run function and no once", step.Name, action)
			case !info.MultiStep() && (sc.once == nil || sc.run != nil):
				t.Errorf("step %s of %s, an action of one step, needs once and no run function", step.Name, action)
			case sc.resume == resumeCheck && sc.check == nil:
				t.Errorf("step %s of %s checks, without a check", step.Name, action)
			case !info.MultiStep() && (sc.resume == resumeRepeat) != repeatable(action):
				t.Errorf("%s: resume rule %s, but repeatable says %v", action, sc.resume, repeatable(action))
			}
		}
		for _, step := range info.CleanupSteps {
			sc, ok := code.cleanupSteps[step.Name]
			switch {
			case !ok:
				t.Errorf("cleanup step %s of %s has no code", step.Name, action)
			case sc.resume == resumeNone:
				t.Errorf("cleanup step %s of %s cannot be resumed: cleanup steps are never None", step.Name, action)
			case sc.run == nil || sc.leaves == "":
				t.Errorf("cleanup step %s of %s needs a run function and what it leaves", step.Name, action)
			}
		}
		for name := range code.steps {
			if _, ok := info.Step(name); !ok {
				t.Errorf("%s has code for step %s, which its table entry lacks", action, name)
			}
		}
		for name := range code.cleanupSteps {
			if _, ok := info.CleanupStep(name); !ok {
				t.Errorf("%s has code for cleanup step %s, which its table entry lacks", action, name)
			}
		}
		if len(info.CleanupSteps) > 0 && code.cleanup == nil {
			t.Errorf("%s has cleanup steps and no cleanup", action)
		}
	}
	for action := range stepsTable {
		if !slices.Contains(v1alpha1.Actions, action) {
			t.Errorf("%s has code and is no action", action)
		}
	}
	// test-steps is there, the tests' own
	if info, ok := lookupAction(actionTestSteps); !ok || !info.MultiStep() || info.Deadline == 0 {
		t.Errorf("test-steps: %+v", info)
	}
	if info, _ := v1alpha1.LookupAction(actionTestSteps); info.MultiStep() {
		t.Error("test-steps is in the API's table")
	}
}

// TestStepLimits: an action of one step runs within its step's limit,
// an inspection 15 seconds longer than its own limit, so that its own
// timeout message is the one people see.
func TestStepLimits(t *testing.T) {
	for _, tt := range []struct {
		action string
		want   time.Duration
	}{
		{v1alpha1.ActionRefresh, 10 * time.Minute},
		{v1alpha1.ActionReboot, OperationTimeout},
		{v1alpha1.ActionSetRDNS, 10 * time.Minute},
		{v1alpha1.ActionInspect, inspect.Timeout + 15*time.Second},
		{v1alpha1.ActionAcquire, inspect.AcquireTimeout + 15*time.Second},
	} {
		info, _ := lookupAction(tt.action)
		if got := oneStepLimit(info, tt.action); got != tt.want {
			t.Errorf("%s: limit %s, want %s", tt.action, got, tt.want)
		}
	}
	info, _ := lookupAction(v1alpha1.ActionInspect)
	if info.Steps[0].Timeout() != inspect.Timeout {
		t.Errorf("inspect's step limit %s, inspect.Timeout %s", info.Steps[0].Timeout(), inspect.Timeout)
	}
	// in the rescue system the acquisition has the longer look, and the
	// time the connection takes
	info, _ = lookupAction(v1alpha1.ActionAcquireRescue)
	collect, _ := info.Step(v1alpha1.StepCollect)
	if want := inspect.AcquireTimeout - inspect.LookTimeout + inspect.RescueLookTimeout + 15*time.Second; collect.Timeout() != want {
		t.Errorf("collect's limit %s, want %s", collect.Timeout(), want)
	}
}

func TestRequestID(t *testing.T) {
	for value, want := range map[string]string{
		"": "",
		v1alpha1.OperationRequest{ID: "a1", Action: "reboot"}.String(): "a1",
		`{"action":"reboot"}`: "?",
		`not json`:            "?",
	} {
		if got := requestID(value); got != want {
			t.Errorf("requestID(%q) = %q, want %q", value, got, want)
		}
	}
}

func TestCutProgress(t *testing.T) {
	if got := cutProgress("short"); got != "short" {
		t.Errorf("cut %q", got)
	}
	long := strings.Repeat("a", maxProgress-1) + "ü" + "tail"
	got := cutProgress(long)
	if len(got) > maxProgress || got != strings.Repeat("a", maxProgress-1) {
		t.Errorf("cut to %d bytes: ...%q", len(got), got[len(got)-4:])
	}
	if got := cutRunes("äöü", 2); got != "äö" {
		t.Errorf("cutRunes %q", got)
	}
}
