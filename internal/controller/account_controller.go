// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// AccountReconciler is the sync worker: it lists each MeshiAccount's
// servers through ump, every syncInterval and whenever the account's spec
// or its sync-requested annotation changes, and keeps a MeshiHost per
// server (docs/design.md, "Sync worker"). It also keeps status.ssh, the
// public half of the account's SSH key, at every reconcile, and in each
// sync the key itself at the ISP, for an account that says so (syncKey).
type AccountReconciler struct {
	client.Client
	// APIReader reads from the API server, past the cache.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Recorder  events.EventRecorder
	Options   Options

	mu       sync.Mutex
	failures map[types.NamespacedName]int
}

// SetupWithManager registers the reconciler with the manager. It does
// not own the hosts: their status changes must not start syncs.
func (r *AccountReconciler) SetupWithManager(mgr ctrl.Manager, opts Options) error {
	r.Options = opts.withDefaults(mgr)
	if r.Client == nil {
		r.Client = mgr.GetClient()
	}
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Scheme == nil {
		r.Scheme = mgr.GetScheme()
	}
	if r.Recorder == nil {
		r.Recorder = mgr.GetEventRecorder(v1alpha1.Domain + "/sync-worker")
	}
	if err := indexHosts(context.Background(), mgr.GetFieldIndexer()); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		Named("meshiaccount").
		For(&v1alpha1.MeshiAccount{}, builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		WithOptions(controller.Options{MaxConcurrentReconciles: r.Options.MaxConcurrentSyncs}).
		Complete(r)
}

func (r *AccountReconciler) patcher() patcher {
	return patcher{c: r.Client, reader: r.APIReader}
}

func (r *AccountReconciler) now() time.Time { return r.Options.Clock.Now() }

// Reconcile syncs an account when a sync is due and says when the next
// one is.
func (r *AccountReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var acct v1alpha1.MeshiAccount
	if err := r.Get(ctx, req.NamespacedName, &acct); err != nil {
		if apierrors.IsNotFound(err) {
			r.Options.Cache.Forget(req.NamespacedName)
			r.Options.newcomers.forget(req.NamespacedName)
			r.setFailures(req.NamespacedName, 0)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading meshiaccount %s: %w", req.NamespacedName, err)
	}
	if !acct.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	now := r.now()
	if why := accountForbids(&acct); why != "" {
		r.Options.returns.forgetAll(req.NamespacedName, why, now)
	}
	if !takesNew(&acct) {
		r.Options.newcomers.forget(req.NamespacedName)
	}
	// The key's public half, read at every reconcile: a key changed with
	// kubectl shows at the next one.
	setSSH := r.sshStatus(ctx, &acct)
	if acct.Spec.Paused {
		observed := acct.Generation
		return ctrl.Result{}, r.recordStatus(ctx, &acct, func(a *v1alpha1.MeshiAccount) {
			a.Status.ObservedGeneration = observed
			setCondition(&a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonPaused,
				"the account is paused: no syncs, and its hosts' operations wait", observed, now)
			setSSH(a)
		})
	}
	// Only status.ssh: no observed generation and no sync field, so this
	// patch starts no sync (and sends nothing when the key is as it was).
	if err := r.patchAccount(ctx, &acct, setSSH); err != nil {
		if errors.Is(err, errAccountGone) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	interval := r.Options.syncInterval(&acct)
	if next := r.nextSync(&acct, interval); now.Before(next) {
		return ctrl.Result{RequeueAfter: next.Sub(now)}, nil
	}
	return r.sync(ctx, &acct, interval)
}

// sshStatus reads the key the account names (sshkey.Load) and returns
// what sets its status.ssh: the key's public half and fingerprints, or
// what is wrong with its Secret; nil without a key Secret. When the API
// server could not be read, status.ssh stays as it is. What a sync found
// out about the key at the ISP stays with the same key, while the account
// has its syncs keep it there.
func (r *AccountReconciler) sshStatus(ctx context.Context, acct *v1alpha1.MeshiAccount) func(*v1alpha1.MeshiAccount) {
	in := acct.Spec.Inspection
	if in == nil || in.SSHKeyRef == nil {
		return func(a *v1alpha1.MeshiAccount) { a.Status.SSH = nil }
	}
	_, info, err := sshkey.Load(ctx, r.APIReader, acct)
	var st *v1alpha1.AccountSSH
	switch {
	case err == nil:
		st = &v1alpha1.AccountSSH{
			PublicKey: info.Public.Line, FingerprintSHA256: info.Public.SHA256, FingerprintMD5: info.Public.MD5, Generated: info.Generated,
		}
	case sshkey.Problem(err, in.SSHKeyRef.Name) != "":
		st = &v1alpha1.AccountSSH{Message: sshkey.Problem(err, in.SSHKeyRef.Name)}
	default:
		logf.FromContext(ctx).Error(err, "reading the account's SSH key; its status.ssh stays as it is")
		return func(*v1alpha1.MeshiAccount) {}
	}
	return func(a *v1alpha1.MeshiAccount) {
		was := a.Status.SSH
		a.Status.SSH = st.DeepCopy()
		if was != nil && st.PublicKey != "" && was.FingerprintSHA256 == st.FingerprintSHA256 && registersKey(a) {
			a.Status.SSH.AtISP = was.AtISP
		}
	}
}

// nextSync is when an account's next sync is due: at once when its spec
// changed or a new sync was requested, and after a successful one when the
// account got another key since that its syncs keep at the ISP ("New key…"
// changes the Secret and an annotation, not the generation); else an
// interval after the last successful one, RateLimitDelay after a rate
// limit, and a doubling backoff after other failures. A sync that could not
// write down what became of the key does not run in a loop: nothing asks for
// a reconcile before the interval is over.
func (r *AccountReconciler) nextSync(acct *v1alpha1.MeshiAccount, interval time.Duration) time.Time {
	request := acct.Annotations[v1alpha1.AnnotationSyncRequested]
	st := acct.Status
	if st.ObservedGeneration != acct.Generation || (request != "" && request != st.LastSyncRequest) || st.LastSyncAttempt == nil {
		return time.Time{}
	}
	last := st.LastSyncAttempt.Time
	synced := meta.FindStatusCondition(st.Conditions, v1alpha1.ConditionSynced)
	switch {
	case synced != nil && synced.Status == metav1.ConditionTrue && keyNotLookedFor(acct):
		return time.Time{}
	case synced != nil && synced.Status == metav1.ConditionTrue:
		return last.Add(interval)
	case synced != nil && synced.Reason == ReasonRateLimited:
		return last.Add(RateLimitDelay)
	}
	return last.Add(r.backoff(client.ObjectKeyFromObject(acct), interval))
}

// backoff is the wait after an account's failed syncs: none before the
// first failure this process saw, then failureBackoffBase doubling up to
// the interval.
func (r *AccountReconciler) backoff(key types.NamespacedName, interval time.Duration) time.Duration {
	r.mu.Lock()
	n := r.failures[key]
	r.mu.Unlock()
	if n == 0 {
		return 0
	}
	d := failureBackoffBase
	for i := 1; i < n && d < interval; i++ {
		d *= 2
	}
	return min(d, interval)
}

// failed counts a failed sync and returns the wait before the next.
func (r *AccountReconciler) failed(key types.NamespacedName, interval time.Duration) time.Duration {
	r.mu.Lock()
	if r.failures == nil {
		r.failures = map[types.NamespacedName]int{}
	}
	r.failures[key]++
	r.mu.Unlock()
	return r.backoff(key, interval)
}

func (r *AccountReconciler) setFailures(key types.NamespacedName, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n == 0 {
		delete(r.failures, key)
		return
	}
	if r.failures == nil {
		r.failures = map[types.NamespacedName]int{}
	}
	r.failures[key] = n
}

// sync lists the account's servers and brings its hosts up to date. The
// status records the generation the sync worked from: when the spec
// changes meanwhile, the status patch is applied again to the new object,
// which must not be recorded as observed (nextSync then syncs again).
func (r *AccountReconciler) sync(ctx context.Context, acct *v1alpha1.MeshiAccount, interval time.Duration) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	key := client.ObjectKeyFromObject(acct)
	request := acct.Annotations[v1alpha1.AnnotationSyncRequested]
	observed := acct.Generation

	a, err := r.Options.Cache.Get(ctx, acct)
	if err != nil {
		if r.gone(ctx, acct) {
			return ctrl.Result{}, nil // its credentials went with it
		}
		reason := ispclient.ReasonBuildFailed
		var e *ispclient.Error
		if errors.As(err, &e) {
			reason = e.Reason
		}
		delay := r.failed(key, interval)
		log.Error(err, "the provider of the account could not be built", "retryIn", delay)
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeWarning, reason, "Sync", "%s", err.Error())
		now := r.now()
		return ctrl.Result{RequeueAfter: delay}, r.recordStatus(ctx, acct, func(a *v1alpha1.MeshiAccount) {
			a.Status.ObservedGeneration = observed
			a.Status.LastSyncAttempt = ptrTime(now)
			a.Status.LastSyncError = truncate(err.Error(), maxSyncError)
			a.Status.LastSyncRequest = request
			setCondition(&a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionFalse, reason, err.Error(), observed, now)
			setCondition(&a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonProviderNotReady,
				"no sync while the provider cannot be built", observed, now)
		})
	}
	caps := a.Capabilities()
	readyMsg := fmt.Sprintf("the %s provider is built from secret %s", acct.Spec.Type, acct.Spec.CredentialsRef.Name)

	inv, ok := a.Provider.(provider.Inventory)
	if !ok {
		now := r.now()
		return ctrl.Result{}, r.recordStatus(ctx, acct, func(a *v1alpha1.MeshiAccount) {
			a.Status.ObservedGeneration = observed
			a.Status.Capabilities = caps
			setCondition(&a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionTrue, ReasonProviderReady, readyMsg, observed, now)
			setCondition(&a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonNoInventory,
				fmt.Sprintf("the %s provider cannot list servers", acct.Spec.Type), observed, now)
		})
	}

	var machines []provider.Machine
	listedAt := r.now()
	listErr := a.Do(ctx, func(ctx context.Context) error {
		var err error
		machines, err = inv.List(ctx)
		return err
	})
	if listErr != nil {
		now := r.now()
		reason, delay := ReasonListFailed, time.Duration(0)
		switch {
		case isRateLimited(listErr):
			reason, delay = ReasonRateLimited, RateLimitDelay
		case isAuthFailure(listErr):
			reason, delay = ReasonAuthenticationFailed, r.failed(key, interval)
		default:
			delay = r.failed(key, interval)
		}
		msg := fmt.Sprintf("listing the servers failed: %v", listErr)
		log.Error(listErr, "listing the account's servers failed", "retryIn", delay)
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeWarning, reason, "Sync", "%s", msg)
		return ctrl.Result{RequeueAfter: delay}, r.recordStatus(ctx, acct, func(a *v1alpha1.MeshiAccount) {
			a.Status.ObservedGeneration = observed
			a.Status.LastSyncAttempt = ptrTime(now)
			a.Status.LastSyncError = truncate(listErr.Error(), maxSyncError)
			a.Status.LastSyncRequest = request
			a.Status.Capabilities = caps
			if reason == ReasonAuthenticationFailed {
				setCondition(&a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionFalse, reason,
					fmt.Sprintf("the provider refused the credentials of secret %s: %v", acct.Spec.CredentialsRef.Name, listErr), observed, now)
			} else {
				setCondition(&a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionTrue, ReasonProviderReady, readyMsg, observed, now)
			}
			setCondition(&a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, reason, msg, observed, now)
		})
	}

	// Before the hosts: one that cannot be updated does not keep the key
	// from the ISP.
	r.syncKey(ctx, acct, a)

	// Acquisition turned off: forget since when it was on before the hosts
	// hear of it. Were it still there when it is turned on again after a
	// sync that stopped halfway, the hosts of that sync would wait for an
	// acquisition instead of staying Available.
	if !v1alpha1.AcquisitionEnabled(acct) && acct.Status.Acquisition != nil {
		if err := r.patchAccount(ctx, acct, func(a *v1alpha1.MeshiAccount) {
			if !v1alpha1.AcquisitionEnabled(a) { // (as it is now)
				a.Status.Acquisition = nil
			}
		}); err != nil {
			if errors.Is(err, errAccountGone) {
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, err
		}
	}

	// a listing that left out kinds of servers is no proof that a host is gone
	complete := true
	if p, ok := a.Provider.(provider.Partial); ok && len(p.Skipped()) > 0 {
		complete = false
	}
	arrived, err := r.syncKnown(ctx, acct, a.Credentials, machines, listedAt, complete)
	switch {
	case errors.Is(err, errAccountGone):
		return ctrl.Result{}, nil
	case errors.Is(err, errListMoved):
		log.Info("this sync ends, and tells nobody of its listing", "why", err.Error(), "looksAgainIn", asideTime)
		return ctrl.Result{RequeueAfter: asideTime}, nil
	case err != nil:
		// no host hears of the listing: one that came would be taken for what it is not
		return r.syncFailed(ctx, acct, interval, observed, request, err)
	}
	hosts, created, missing, errs := r.syncHosts(ctx, acct, machines, listedAt, complete, arrived)
	if errors.Is(errors.Join(errs...), errAccountGone) {
		log.V(1).Info("the account was deleted during its sync")
		return ctrl.Result{}, nil
	}
	// every listed host is in line with the account's acquisition
	acquisitionOn := v1alpha1.AcquisitionEnabled(acct) && len(errs) == 0
	if err := r.Options.queue.admit(ctx, r.patcher(), r.Options, key, hosts, r.now()); err != nil {
		errs = append(errs, err)
	}
	hostsErr := errors.Join(errs...)
	now := r.now()
	if created > 0 {
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeNormal, "HostsDiscovered", "Sync", "found %d new servers", created)
	}
	if missing > 0 {
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeWarning, "HostsMissing", "Sync", "%d servers are no longer listed", missing)
	}
	if n := countLeftToPeople(hosts); acquisitionOn && marksArrival(acct) && n > 0 {
		recordEvent(r.Recorder, acct, nil, corev1.EventTypeNormal, EventHostsLeft, "Sync",
			"%d servers were there before the account's acquisition was turned on: meshi logs in to none of them by itself; look at each (inspect), then take it (acquire) or leave it alone (hold)", n)
	}
	result := ctrl.Result{RequeueAfter: interval}
	syncedStatus, syncedReason := metav1.ConditionTrue, ReasonSynced
	syncedMsg := fmt.Sprintf("listed %d servers", len(machines))
	if hostsErr != nil {
		result.RequeueAfter = r.failed(key, interval)
		syncedStatus, syncedReason, syncedMsg = metav1.ConditionFalse, ReasonHostUpdateFailed, "updating the hosts failed: "+hostsErr.Error()
		log.Error(hostsErr, "updating the account's hosts failed", "retryIn", result.RequeueAfter)
	} else {
		r.setFailures(key, 0)
	}
	return result, r.recordStatus(ctx, acct, func(a *v1alpha1.MeshiAccount) {
		a.Status.ObservedGeneration = observed
		a.Status.LastSyncAttempt = ptrTime(now)
		a.Status.LastSyncRequest = request
		a.Status.Hosts = int32(len(machines))
		a.Status.Capabilities = caps
		if syncedStatus == metav1.ConditionTrue {
			a.Status.LastSyncTime = ptrTime(now)
			a.Status.LastSyncError = ""
		} else {
			a.Status.LastSyncError = truncate(syncedMsg, maxSyncError)
		}
		if acquisitionOn && v1alpha1.AcquisitionEnabled(a) && (a.Status.Acquisition == nil || a.Status.Acquisition.EnabledSince == nil) {
			if a.Status.Acquisition == nil {
				a.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{}
			}
			a.Status.Acquisition.EnabledSince = ptrTime(now)
		}
		setCondition(&a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionTrue, ReasonProviderReady, readyMsg, observed, now)
		setCondition(&a.Status.Conditions, v1alpha1.ConditionSynced, syncedStatus, syncedReason, syncedMsg, observed, now)
	})
}

// syncFailed records a sync that ended before the account's hosts heard of its
// listing.
func (r *AccountReconciler) syncFailed(ctx context.Context, acct *v1alpha1.MeshiAccount, interval time.Duration, observed int64, request string, why error) (ctrl.Result, error) {
	now, delay := r.now(), r.failed(client.ObjectKeyFromObject(acct), interval)
	msg := "updating the hosts failed: " + why.Error()
	logf.FromContext(ctx).Error(why, "keeping the list of the account's servers failed", "retryIn", delay)
	return ctrl.Result{RequeueAfter: delay}, r.recordStatus(ctx, acct, func(a *v1alpha1.MeshiAccount) {
		a.Status.ObservedGeneration = observed
		a.Status.LastSyncAttempt = ptrTime(now)
		a.Status.LastSyncRequest = request
		a.Status.LastSyncError = truncate(msg, maxSyncError)
		setCondition(&a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonHostUpdateFailed, msg, observed, now)
	})
}

// recordStatus patches the account's status. An account that was deleted
// meanwhile has none to record: that is no error.
func (r *AccountReconciler) recordStatus(ctx context.Context, acct *v1alpha1.MeshiAccount, mutate func(*v1alpha1.MeshiAccount)) error {
	if err := r.patchAccount(ctx, acct, mutate); !errors.Is(err, errAccountGone) {
		return err
	}
	return nil
}

// patchAccount is patchStatus for the account that was read: when it was
// deleted meanwhile, also when another one was made under its name, nothing
// is written and the error is errAccountGone. What a sync found out is not
// about the new account, which has not had a sync yet.
func (r *AccountReconciler) patchAccount(ctx context.Context, acct *v1alpha1.MeshiAccount, mutate func(*v1alpha1.MeshiAccount)) error {
	uid, same := acct.UID, true
	err := patchStatus(ctx, r.patcher(), acct, func(a *v1alpha1.MeshiAccount) {
		if same = a.UID == uid; same {
			mutate(a)
		}
	})
	if apierrors.IsNotFound(err) || err == nil && !same {
		return errAccountGone
	}
	return err
}

// errAccountGone ends a sync whose account was deleted meanwhile.
var errAccountGone = errors.New("the account was deleted during its sync")

// gone says whether the account was deleted, or deleted and made again,
// since it was read.
func (r *AccountReconciler) gone(ctx context.Context, acct *v1alpha1.MeshiAccount) bool {
	var now v1alpha1.MeshiAccount
	err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(acct), &now)
	return apierrors.IsNotFound(err) || (err == nil && now.UID != acct.UID)
}

// maxSyncError is the most of an error an account's status keeps in
// lastSyncError (the Synced condition's message keeps more).
const maxSyncError = 4096

func ptrTime(t time.Time) *metav1.Time {
	mt := metav1.NewTime(t)
	return &mt
}

// syncHosts creates and updates the hosts of the listed machines (a
// listing that started at listedAt) and, when the listing is complete,
// marks the account's other hosts missing. It returns the account's hosts
// as it left them, how many of them it created and how many became
// missing. The hosts of an account of the same name that was deleted are
// none of them (ofFormerAccount): where one stands in the way of a listed
// server's, that is an error, and the next sync makes the account's own once
// it is gone. It stops at the first host that the store refuses because the
// account is gone (errAccountGone), or because the CRD is older than meshi
// (errArrivalUnknown), which every other host would say again. arrived says which of
// the machines are new servers (syncKnown).
func (r *AccountReconciler) syncHosts(ctx context.Context, acct *v1alpha1.MeshiAccount, machines []provider.Machine, listedAt time.Time, complete bool, arrived *arrivals) (hosts []*v1alpha1.MeshiHost, created, missing int, errs []error) {
	var list v1alpha1.MeshiHostList
	if err := r.List(ctx, &list, client.InNamespace(acct.Namespace), client.MatchingFields{IndexHostAccount: acct.Name}); err != nil {
		return nil, 0, 0, []error{fmt.Errorf("listing the meshihosts of account %s: %w", acct.Name, err)}
	}
	byID := make(map[string]*v1alpha1.MeshiHost, len(list.Items))
	list.Items = slices.DeleteFunc(list.Items, func(h v1alpha1.MeshiHost) bool { return ofFormerAccount(&h, acct) })
	for i := range list.Items {
		byID[list.Items[i].Spec.ServerID] = &list.Items[i]
		hosts = append(hosts, &list.Items[i])
	}
	listed := make(map[string]bool, len(machines))
	for _, m := range machines {
		listed[m.ID] = true
		h := byID[m.ID]
		if h == nil {
			var isNew bool
			var err error
			h, isNew, err = r.createHost(ctx, acct, m)
			if errors.Is(err, errAccountGone) {
				return hosts, created, missing, []error{err}
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
			if isNew {
				created++
			}
			hosts = append(hosts, h)
		}
		// a host deleted meanwhile (an operator may) is created again by
		// the next sync
		err := r.updateHost(ctx, acct, h, m, listedAt, arrived)
		if errors.Is(err, errArrivalUnknown) {
			return hosts, created, missing, []error{err}
		}
		if err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	for i := range list.Items {
		h := &list.Items[i]
		if listed[h.Spec.ServerID] {
			continue
		}
		if !complete {
			if err := r.markUnlisted(ctx, acct, h); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, err)
			}
			continue
		}
		became, err := r.markMissing(ctx, acct, h, arrived)
		switch {
		case apierrors.IsNotFound(err):
			// deleted meanwhile
		case err != nil:
			errs = append(errs, err)
		case became:
			missing++
		}
	}
	return hosts, created, missing, errs
}

// createHost creates the host of a machine, with its system labels, the
// account's hostLabels, the account as its controller and a refresh
// request; a host of that name that exists is read instead.
func (r *AccountReconciler) createHost(ctx context.Context, acct *v1alpha1.MeshiAccount, m provider.Machine) (*v1alpha1.MeshiHost, bool, error) {
	labels, applied := hostLabels(nil, acct, m, m.Arch, "")
	annotations := map[string]string{v1alpha1.AnnotationOperation: operationRequest(v1alpha1.ActionRefresh, r.now()).String()}
	if applied != "" {
		annotations[v1alpha1.AnnotationHostLabels] = applied
	}
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: acct.Namespace, Name: v1alpha1.HostName(acct.Name, m.ID),
			Labels: labels, Annotations: annotations,
		},
		Spec: v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: acct.Name}, ServerID: m.ID},
	}
	if err := controllerutil.SetControllerReference(acct, h, r.Scheme); err != nil {
		return nil, false, fmt.Errorf("setting the owner of meshihost %s: %w", h.Name, err)
	}
	err := r.Create(ctx, h)
	if err == nil {
		return h, true, nil
	}
	if apierrors.IsNotFound(err) && r.gone(ctx, acct) {
		return nil, false, errAccountGone
	}
	if !apierrors.IsAlreadyExists(err) {
		return nil, false, fmt.Errorf("creating meshihost %s/%s for server %s: %w", h.Namespace, h.Name, m.ID, err)
	}
	if err := r.APIReader.Get(ctx, client.ObjectKeyFromObject(h), h); err != nil {
		return nil, false, fmt.Errorf("reading meshihost %s/%s: %w", h.Namespace, h.Name, err)
	}
	if h.Spec.AccountRef.Name != acct.Name || h.Spec.ServerID != m.ID {
		return nil, false, fmt.Errorf("meshihost %s/%s exists for server %s of account %s, not for server %s",
			h.Namespace, h.Name, h.Spec.ServerID, h.Spec.AccountRef.Name, m.ID)
	}
	if ofFormerAccount(h, acct) {
		goes := "it goes with that one"
		if h.Spec.ConsumerRef != nil {
			goes = "a cluster has it, and it goes once it was given back"
		}
		return nil, false, fmt.Errorf("meshihost %s/%s still belongs to the account %s that was deleted: %s, and a sync makes it anew", h.Namespace, h.Name, acct.Name, goes)
	}
	return h, false, nil
}

// updateHost brings a listed host up to date: its labels and owner, a
// refresh request while its details were never read, its status from the
// listing with its acquisition (syncAcquired), and an inspection request
// when one is due. The power a power operation read while the listing was
// made is newer than the listing's and stays. An archived host only has
// its labels and status recorded: it gets no owner (it outlives its
// account), no refresh and no inspection.
func (r *AccountReconciler) updateHost(ctx context.Context, acct *v1alpha1.MeshiAccount, h *v1alpha1.MeshiHost, m provider.Machine, listedAt time.Time, arrived *arrivals) error {
	now := r.now()
	needsRefresh := false
	// A host that gets its owner back is written locked: archived
	// meanwhile, it must not be owned again.
	lock := metav1.GetControllerOf(h) == nil
	err := patchMeta(ctx, r.patcher(), h, lock, func(h *v1alpha1.MeshiHost) {
		arch := m.Arch
		if arch == "" && h.Status.Hardware != nil {
			arch = h.Status.Hardware.Arch
		}
		labels, applied := hostLabels(h.Labels, acct, m, arch, h.Annotations[v1alpha1.AnnotationHostLabels])
		h.Labels = labels
		if applied != "" || h.Annotations[v1alpha1.AnnotationHostLabels] != "" {
			if h.Annotations == nil {
				h.Annotations = map[string]string{}
			}
			if applied == "" {
				delete(h.Annotations, v1alpha1.AnnotationHostLabels)
			} else {
				h.Annotations[v1alpha1.AnnotationHostLabels] = applied
			}
		}
		if isArchived(h) {
			needsRefresh = false
			return
		}
		if metav1.GetControllerOf(h) == nil {
			_ = controllerutil.SetControllerReference(acct, h, r.Scheme)
		}
		needsRefresh = h.Status.DetailsUpdated == nil && !v1alpha1.OperationActive(h)
	})
	if err != nil {
		return err
	}
	if needsRefresh {
		if _, err := requestOperation(ctx, r.patcher(), h, operationRequest(v1alpha1.ActionRefresh, now)); err != nil {
			return err
		}
	}
	if h.Status.FirstSeen == nil && arrived.mayBeNew(h) {
		switch late, err := r.notFirst(ctx, acct, h, listedAt); {
		case err != nil:
			return err
		case late:
			arrived.tooLate(h)
		}
	}
	var change phaseChange
	phases := phasesOf(r.Client, h)
	err = patchStatus(ctx, phases.with(arrivalPatcher(r.patcher(), acct)), h, func(h *v1alpha1.MeshiHost) {
		st := &h.Status
		first := st.FirstSeen == nil
		if first {
			st.FirstSeen = ptrTime(now)
		}
		seedHistory(h)
		relisted := meta.IsStatusConditionFalse(st.Conditions, v1alpha1.ConditionListed)
		status, power := m.Status, powerFromStatus(m.Status)
		if powerReadSince(h, listedAt) {
			status, power = st.Provider.Status, st.Power
		}
		st.Provider = v1alpha1.ProviderInfo{
			Type: acct.Spec.Type, ServerName: serverName(acct.Spec.Type, m), Kind: string(m.Kind), Product: m.Product,
			Location: m.Location, Status: status, Arch: m.Arch, Labels: copyMap(m.Labels),
		}
		st.Addresses = v1alpha1.HostAddresses{IPv4: m.IPv4, IPv6: m.IPv6}
		st.Power = power
		powerSays(h, power)
		st.Price = priceFrom(m.Price)
		st.LastSeen = ptrTime(now)
		setCondition(&st.Conditions, v1alpha1.ConditionListed, metav1.ConditionTrue, ReasonListed,
			fmt.Sprintf("account %s lists server %s", acct.Name, m.ID), h.Generation, now)
		arrived.mark(h, first, r.Options, now)
		syncAcquired(h, acct, r.Options, now)
		notLookedAt(h, now)
		syncInRescue(h, phases.account, now) // the phase of the entry
		if relisted {
			v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{Time: metav1.NewTime(now), Type: v1alpha1.HistoryListed, Phase: v1alpha1.ComputePhase(h)})
		}
		change = phases.setPhase(h, now)
	})
	if err != nil {
		return arrivalError(err)
	}
	recordPhaseEvent(r.Recorder, h, change)
	if acct.Spec.Inspection != nil && acct.Spec.Inspection.Auto {
		// Due on the copy the request is written to: somebody may have left
		// the server alone since the status above was written.
		due := func(h *v1alpha1.MeshiHost) bool { return inspectionDue(h, now) }
		if _, err := requestWhile(ctx, r.patcher(), h, operationRequest(v1alpha1.ActionInspect, now), due); err != nil {
			return err
		}
	}
	return nil
}

// markMissing records that the listing did not have a host's server; it
// says whether a host that is not archived became missing. An archived
// host's server leaving the listing is what was expected: it is
// recorded (Listed False, a Missing history entry) without a warning.
func (r *AccountReconciler) markMissing(ctx context.Context, acct *v1alpha1.MeshiAccount, h *v1alpha1.MeshiHost, arrived *arrivals) (bool, error) {
	now := r.now()
	was := false
	var change phaseChange
	phases := phasesOf(r.Client, h)
	err := patchStatus(ctx, phases.with(arrivalPatcher(r.patcher(), acct)), h, func(h *v1alpha1.MeshiHost) {
		seedHistory(h)
		noteArrival(h, acct, now)
		arrived.mark(h, false, r.Options, now)
		was = !meta.IsStatusConditionFalse(h.Status.Conditions, v1alpha1.ConditionListed)
		// A host stored before meshi kept no name for an unnamed Robot
		// server may still have its number as its name.
		p := &h.Status.Provider
		p.ServerName = serverName(p.Type, provider.Machine{ID: h.Spec.ServerID, Name: p.ServerName})
		setCondition(&h.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionFalse, ReasonNotListed,
			fmt.Sprintf("the last listing of account %s did not have server %s", acct.Name, h.Spec.ServerID), h.Generation, now)
		if acquiredReason(h) == v1alpha1.AcquiredWaiting && v1alpha1.AcquisitionEnabled(acct) {
			setWaiting(h, acct, r.Options, now)
		}
		if was {
			v1alpha1.AppendHistory(h, v1alpha1.HistoryEntry{Time: metav1.NewTime(now), Type: v1alpha1.HistoryMissing})
		}
		change = phases.setPhase(h, now)
	})
	if err != nil {
		return false, arrivalError(err)
	}
	recordPhaseEvent(r.Recorder, h, change)
	if !was || isArchived(h) {
		return false, nil
	}
	recordEvent(r.Recorder, h, acct, corev1.EventTypeWarning, ReasonNotListed, "Sync",
		"account %s no longer lists server %s", acct.Name, h.Spec.ServerID)
	return true, nil
}

// serverName is a server's name at its provider, empty where it has
// none. ump's Robot provider gives a server that has no name in Robot its
// number as its name; meshi keeps no name for it, so the UI titles its
// host by the object's name and kubectl's SERVER column stays empty. A
// Robot server named after its own number is treated the same.
func serverName(typ v1alpha1.ProviderType, m provider.Machine) string {
	if typ == v1alpha1.ProviderHetznerRobot && m.Name == m.ID {
		return ""
	}
	return m.Name
}

func copyMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
