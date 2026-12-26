// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

const (
	// readyAge is how long an answer of the API port counts. Anybody may
	// ask there, as often as they like: however many do, the checks run
	// once in this time at most.
	readyAge = time.Second
	// readyLimit is the longest that somebody waits for the checks. Those
	// that ask something have a limit of their own, but a read that hangs in
	// the operating system, as with a disk that does not answer, keeps to
	// none.
	readyLimit = 3 * time.Second
)

// readiness are the checks of /readyz, the same on both ports. The probe
// port runs them for each request, however long they take, and shows their
// names; it is for whoever runs meshi. The API port says yes or no (answer),
// as anybody may ask there; the log has the cause.
//
// They ask whether this process can serve people. So they pass in every
// replica, also in one that does not lead, and while meshi can read and not
// write: the shared tokens still show everything then, and a sign-in session
// does until it ends for want of an activity that could be stored.
type readiness struct {
	mgr ctrl.Manager
	log logr.Logger
	// ctx ends when meshi does.
	ctx context.Context
	// checks are all there before meshi starts.
	checks []readyCheck
	// age and limit are readyAge and readyLimit, shorter in tests.
	age, limit time.Duration

	mu sync.Mutex
	// last is the last run of the checks, which may still go on.
	last *readyRun
	// failed is the check that the log named last, "" when all passed.
	failed string
}

type readyCheck struct {
	name  string
	check healthz.Checker
}

// readyRun is one run of the checks, for everybody who asks meanwhile and
// for readyAge afterwards.
type readyRun struct {
	started time.Time
	// check is the one that runs.
	check atomic.Pointer[string]
	// done is closed at the end, when the rest is there.
	done  chan struct{}
	ended time.Time
	err   error
}

func newReadiness(ctx context.Context, mgr ctrl.Manager, log logr.Logger) *readiness {
	return &readiness{ctx: ctx, mgr: mgr, log: log, age: readyAge, limit: readyLimit}
}

// add adds a check for both ports.
func (r *readiness) add(name string, check healthz.Checker) error {
	if err := r.mgr.AddReadyzCheck(name, check); err != nil {
		return fmt.Errorf("adding the readiness check %q: %w", name, err)
	}
	r.checks = append(r.checks, readyCheck{name: name, check: check})
	return nil
}

// answer is nil when all checks passed less than readyAge ago. It comes
// within readyLimit, whatever the checks do. The request's context has no say
// in it: nobody can make meshi seem not ready by asking and going away, and
// that context ends also for a client that has only closed its sending side,
// and still waits for the answer.
func (r *readiness) answer() error {
	run := r.run()
	limit := time.NewTimer(time.Until(run.started.Add(r.limit)))
	defer limit.Stop()
	select {
	case <-run.done:
		return run.err
	case <-limit.C:
		return r.late(run)
	}
}

// run is the last run when it still counts or goes on, and else a new one.
// So a check that hangs holds up one run, and not one more each second.
func (r *readiness) run() *readyRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last != nil && (r.last.ended.IsZero() || time.Since(r.last.ended) < r.age) {
		return r.last
	}
	run := &readyRun{started: time.Now(), done: make(chan struct{})}
	r.last = run
	go r.ask(run)
	return run
}

// ask runs the checks until one fails.
func (r *readiness) ask(run *readyRun) {
	ctx, cancel := context.WithTimeout(r.ctx, r.limit)
	defer cancel()
	req := new(http.Request).WithContext(ctx)
	var failed string
	var err error
	for _, c := range r.checks {
		run.check.Store(&c.name)
		if err = c.check(req); err != nil {
			failed = c.name
			break
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.say(failed, err)
	run.err, run.ended = err, time.Now()
	close(run.done)
}

// late is the answer when run has not ended in time.
func (r *readiness) late(run *readyRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !run.ended.IsZero() { // at this moment, or before somebody asked
		return run.err
	}
	var name string
	if check := run.check.Load(); check != nil {
		name = *check
	}
	err := fmt.Errorf("no answer within %s", r.limit)
	r.say(name, err)
	return err
}

// say has the log name the check that fails, once: whoever asks learns
// nothing but that one does, and asks again every few seconds. r.mu is held.
func (r *readiness) say(failed string, err error) {
	if failed == r.failed || r.ctx.Err() != nil { // no change, or the end of meshi
		return
	}
	r.failed = failed
	if err != nil {
		r.log.Info("meshi is not ready, and /readyz says so", "check", failed, "cause", err.Error())
		return
	}
	r.log.Info("meshi is ready now, and /readyz says so")
}
