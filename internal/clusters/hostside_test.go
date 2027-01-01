// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/machineconfig"
)

// hostsWords are in every message of the double below: a host's own words are for those
// who may see the inventory, and no machine may say them.
const hostsWords = "the disk SERIAL-nvme0n1 of anna's server"

// hostSide plays the host controller for the machines' controller: it does what the two
// have agreed on (docs/design.md, "Clusters"), and nothing else of an install or a
// give-back. The real one is in the tests of internal/controller.
type hostSide struct {
	admin client.Client
	stock string
	now   func() time.Time

	// mu guards what the test may change while the double runs.
	mu sync.Mutex
	// fails says why the install with an ID fails, "" for one that goes through; nil for
	// none that fails. holds keeps the hosts as they are.
	fails func(id string) string
	holds bool
	// stuck keeps a give-back from getting through.
	stuck bool
	// requests are the installs that were asked for, and orders the give-backs.
	requests []v1alpha1.OperationRequest
	orders   []v1alpha1.HostGiveBack
}

// serve does the next thing with every host.
func (s *hostSide) serve(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holds {
		return nil
	}
	var all v1alpha1.MeshiHostList
	if err := s.admin.List(ctx, &all, client.InNamespace(s.stock)); err != nil {
		return err
	}
	for i := range all.Items {
		h := &all.Items[i]
		if err := s.host(ctx, h); err != nil && !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return fmt.Errorf("the host %s: %w", h.Name, err)
		}
	}
	return nil
}

func (s *hostSide) host(ctx context.Context, h *v1alpha1.MeshiHost) error {
	op := h.Status.LastOperation
	switch {
	case h.Spec.ConsumerRef != nil && !controllerutil.ContainsFinalizer(h, v1alpha1.FinalizerClaimed) && h.DeletionTimestamp == nil:
		controllerutil.AddFinalizer(h, v1alpha1.FinalizerClaimed)
		return s.admin.Update(ctx, h)
	case v1alpha1.GivingBack(h):
		return s.givesBack(ctx, h)
	case h.Annotations[v1alpha1.AnnotationOperation] != "":
		return s.takes(ctx, h)
	case op != nil && !ended(op.State):
		return s.ends(ctx, h)
	case h.Status.Phase != v1alpha1.ComputePhase(h):
		return s.status(ctx, h)
	}
	return nil
}

func (s *hostSide) status(ctx context.Context, h *v1alpha1.MeshiHost) error {
	h.Status.Phase = v1alpha1.ComputePhase(h)
	return s.admin.Status().Update(ctx, h)
}

// takes takes a request out of the annotation, as the host controller does before its
// first step: the operation is in the status first.
func (s *hostSide) takes(ctx context.Context, h *v1alpha1.MeshiHost) error {
	req, err := v1alpha1.ParseOperationRequest(h.Annotations[v1alpha1.AnnotationOperation])
	if err != nil {
		return err
	}
	if op := h.Status.LastOperation; op == nil || op.ID != req.ID {
		at, asked := metav1.NewTime(s.now()), metav1.NewTime(req.RequestedAt)
		s.requests = append(s.requests, *req)
		h.Status.LastOperation = &v1alpha1.OperationStatus{ID: req.ID, Action: req.Action, State: v1alpha1.OperationRunning, Step: "check",
			RequestedBy: req.RequestedBy, RequestedAt: &asked, StartedAt: &at, Params: req.Params}
		return s.status(ctx, h)
	}
	delete(h.Annotations, v1alpha1.AnnotationOperation)
	return s.admin.Update(ctx, h)
}

// ends ends the operation that runs on a host: an install for its machine as fails says,
// one without its machine configuration after a minute, and every other one at once.
func (s *hostSide) ends(ctx context.Context, h *v1alpha1.MeshiHost) error {
	op, now := h.Status.LastOperation, metav1.NewTime(s.now())
	end := func(state v1alpha1.OperationState, message string) error {
		op.State, op.Message, op.FinishedAt = state, message, &now
		if err := s.status(ctx, h); err != nil {
			return err
		}
		return machineconfig.Tidy(ctx, s.admin, s.admin, h)
	}
	if op.Action != v1alpha1.ActionInstall {
		return end(v1alpha1.OperationSucceeded, "")
	}
	file, err := machineconfig.Load(ctx, s.admin, h, op.ID)
	switch {
	case errors.Is(err, machineconfig.ErrGone) && now.Sub(op.StartedAt.Time) <= time.Minute:
		return nil
	case errors.Is(err, machineconfig.ErrGone):
		return end(v1alpha1.OperationFailed, hostsWords+": the machine configuration did not come")
	case err != nil:
		return err
	case !bytes.Contains(file, []byte("machine:")):
		return errors.New("another file came")
	}
	in := v1alpha1.HostInstall{OperationID: op.ID, Profile: op.Params[v1alpha1.ParamProfile], ProfileSource: op.Params[v1alpha1.ParamProfileSource],
		Hostname: op.Params[v1alpha1.ParamHostname], Decision: op.Params[v1alpha1.ParamDecision], By: op.RequestedBy, StartedAt: op.StartedAt, FinishedAt: &now, State: v1alpha1.InstallSucceeded}
	if s.fails != nil {
		if why := s.fails(op.ID); why != "" {
			in.State, in.Message = v1alpha1.InstallFailed, hostsWords+": "+why
			h.Status.Installs = append(h.Status.Installs, in)
			return end(v1alpha1.OperationFailed, in.Message)
		}
	}
	h.Status.Installs = append(h.Status.Installs, in)
	h.Status.Disks = &v1alpha1.HostDisks{Word: v1alpha1.DisksNotLooked, Gate: true}
	h.Status.Waiting = nil
	return end(v1alpha1.OperationSucceeded, "")
}

// givesBack takes a give-back one step further: the order is seen, the cluster's system is
// stopped, and the claim ends, with empty disks where they were to be erased.
func (s *hostSide) givesBack(ctx context.Context, h *v1alpha1.MeshiHost) error {
	st, order, now := h.Status.GiveBack, h.Spec.GiveBack, metav1.NewTime(s.now())
	switch {
	case h.Annotations[v1alpha1.AnnotationOperation] != "": // the cluster's install is cancelled
		delete(h.Annotations, v1alpha1.AnnotationOperation)
		return s.admin.Update(ctx, h)
	case h.Status.LastOperation != nil && !ended(h.Status.LastOperation.State):
		h.Status.LastOperation.State, h.Status.LastOperation.Message = v1alpha1.OperationFailed, "cancelled"
		if err := s.status(ctx, h); err != nil {
			return err
		}
		return machineconfig.Tidy(ctx, s.admin, s.admin, h)
	case st == nil || st.State == v1alpha1.GiveBackEnded || !st.Consumer.Same(*v1alpha1.ConsumerOf(h)):
		s.orders = append(s.orders, *order)
		h.Status.GiveBack = v1alpha1.NewGiveBack(*v1alpha1.ConsumerOf(h), "")
		return s.status(ctx, h)
	case st.StoppedAt == nil && s.stuck && !order.GiveUp:
		if st.State == v1alpha1.GiveBackWaiting {
			return nil
		}
		st.State, st.Message = v1alpha1.GiveBackWaiting, hostsWords+": the server does not answer"
		return s.status(ctx, h)
	case st.StoppedAt == nil:
		st.State = v1alpha1.GiveBackErasing
		st.Stopped(s.now())
		return s.status(ctx, h)
	}
	if order.Disks == v1alpha1.GiveBackErase {
		if err := s.empty(ctx, h); err != nil {
			return err
		}
		h.Status.Waiting = &v1alpha1.HostWaiting{State: v1alpha1.WaitingReady, Since: now}
	}
	h.Status.GiveBack.State, h.Status.GiveBack.Message = v1alpha1.GiveBackEnded, hostsWords+" went back"
	if err := s.admin.Status().Update(ctx, h); err != nil {
		return err
	}
	h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil
	controllerutil.RemoveFinalizer(h, v1alpha1.FinalizerClaimed)
	if order.ThenHold != "" || order.Disks == v1alpha1.GiveBackKeep {
		h.Spec.Hold = &v1alpha1.HostHold{Reason: v1alpha1.HoldGivenBack, Note: order.ThenHold}
	}
	if err := s.admin.Update(ctx, h); err != nil {
		return err
	}
	return s.status(ctx, h)
}

// empty has a look at a server find empty disks.
func (s *hostSide) empty(ctx context.Context, h *v1alpha1.MeshiHost) error {
	made := survey(disk("nvme0n1", disks.DiskNVMe, disks.Blank))
	at := s.now().Add(time.Second) // later than the install, also where the clock stands still
	h.Status.Disks = hostdisks.Summary(made, at)
	kept := &v1alpha1.MeshiHostDisks{}
	if err := s.admin.Get(ctx, client.ObjectKeyFromObject(h), kept); err != nil {
		return err
	}
	kept.Spec.Decision = nil
	if err := s.admin.Update(ctx, kept); err != nil {
		return err
	}
	look, err := hostdisks.Encode(made, at, "")
	if err != nil {
		return err
	}
	kept.Status.Survey, kept.Status.Written = look, nil
	return s.admin.Status().Update(ctx, kept)
}

// change changes how the double goes on.
func (s *hostSide) change(f func(*hostSide)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

// asked are the IDs of the installs that were asked for.
func (s *hostSide) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, req := range s.requests {
		out = append(out, req.ID)
	}
	return out
}

// ordered are the give-backs that were ordered.
func (s *hostSide) ordered() []v1alpha1.HostGiveBack {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.orders)
}

// hosts has the double look after the hosts of a running meshi until the test ends.
func (r *running) hosts(t *testing.T) *hostSide {
	t.Helper()
	s := &hostSide{admin: r.admin, stock: r.stock, now: r.clock.Now}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if err := s.serve(ctx); err != nil && ctx.Err() == nil {
				t.Error(err)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() { stop(); <-done })
	return s
}

// quiet fails where one of these objects has something in it that no machine may say: a
// secret of its machine configuration, or the host's own words.
func quiet(t *testing.T, mm *v1alpha1.MeshiMachine, secret string) {
	t.Helper()
	text := fmt.Sprintf("%+v %+v", mm.Status, mm.Annotations)
	if strings.Contains(text, secret) || strings.Contains(text, hostsWords) {
		t.Errorf("the machine says %s", text)
	}
}
