// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// machineReconciler takes a MeshiMachine through its life: it waits for what Cluster API
// has to do, claims a host (claim.go), has it installed (install.go), tells Cluster API
// (report.go), and gives the host back when the machine goes (goes.go). On a host it writes
// the claim, the request for an install and the order to give it back, and nothing else: all
// work on a server is the host controller's.
type machineReconciler struct {
	// objects reads the listed namespace from its cache; live reads it past the cache, and
	// writes. Its writes are strict: a CRD that is older than meshi would drop a new field
	// without a word.
	objects client.Reader
	live    client.Client
	// group asks the API server which versions of a group it has, and serves which kinds of a
	// group and version, and what can be done with each.
	group   func(ctx context.Context, group string) (*metav1.APIGroup, error)
	serves  func(ctx context.Context, groupVersion string) (*metav1.APIResourceList, error)
	checker checker
	claims  claims
	// every is how often a machine is looked at that waits for something no watch tells
	// of: a Secret, which meshi never watches, a profile in ump's storage, and time,
	// which ends decisions about disks.
	every time.Duration
}

// annotationBlockMove keeps `clusterctl move` from taking a machine to another management
// cluster: the host, its account and their Secrets would stay behind.
const annotationBlockMove = "clusterctl.cluster.x-k8s.io/block-move"

// annotationDeleteForMove is on an object that clusterctl deletes after it has made it in
// another management cluster.
const annotationDeleteForMove = "clusterctl.cluster.x-k8s.io/delete-for-move"

func (r *machineReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	var mm v1alpha1.MeshiMachine
	if err := r.objects.Get(ctx, req.NamespacedName, &mm); err != nil {
		return reconcile.Result{}, client.IgnoreNotFound(err)
	}
	again, err := r.look(ctx, &mm)
	if errors.Is(err, errTwice) {
		// The other process took its claim back at the same time, and both learn of that
		// at the same time too. So they do not go on at the same time.
		select {
		case <-ctx.Done():
		case <-time.After(settle + rand.N(2*settle)):
		}
	}
	if errors.Is(err, errFaster) {
		return reconcile.Result{RequeueAfter: min(settle, r.every)}, nil
	}
	return reconcile.Result{RequeueAfter: again}, err
}

// look does what is to be done for a machine now. It returns when to look again; 0 where a
// watch tells.
func (r *machineReconciler) look(ctx context.Context, mm *v1alpha1.MeshiMachine) (time.Duration, error) {
	going := mm.DeletionTimestamp != nil
	if _, moved := mm.Annotations[annotationDeleteForMove]; going && moved {
		return 0, nil
	}
	m, err := ownerMachine(ctx, r.objects, mm)
	if err != nil {
		return 0, err
	}
	cluster, err := labelledCluster(ctx, r.objects, mm)
	if err != nil {
		return 0, err
	}
	paused, err := pausedFor(ctx, r.objects, cluster, mm)
	if err != nil {
		return 0, err
	}
	p := &pass{r: r, mm: mm, before: mm.DeepCopy()}
	if p.says(paused); paused.Status == metav1.ConditionTrue {
		return 0, p.write(ctx)
	}
	if going {
		return p.goes(ctx)
	}
	// before anything else: nothing may be taken for an object that could vanish
	if err := p.keep(ctx); err != nil {
		return 0, err
	}
	return p.live(ctx, m, cluster)
}

// pass is one look at a machine. What it has to say is in mm, and write writes it.
type pass struct {
	r *machineReconciler
	// before is mm as it is in the store.
	mm, before *v1alpha1.MeshiMachine
	// turned are the conditions that have another status or reason than before.
	turned []metav1.Condition
}

// says sets conditions.
func (p *pass) says(conditions ...metav1.Condition) {
	for _, c := range conditions {
		if setConditions(&p.mm.Status.Conditions, c) {
			p.turned = append(p.turned, c)
		}
	}
}

// is says a condition of the machine. Ready goes on saying that a CRD took the machine along,
// whatever else there is to say, until its server is given back: nothing else tells of that
// later (goes).
func (p *pass) is(kind string, status metav1.ConditionStatus, reason, message string) {
	if c := meta.FindStatusCondition(p.mm.Status.Conditions, kind); kind == v1alpha1.ConditionReady && c != nil && c.Reason == v1alpha1.ReasonCRDDeleted &&
		reason != v1alpha1.ReasonCRDDeleted && reason != v1alpha1.ReasonGivingBack {
		status, reason, message = c.Status, c.Reason, c.Message
	}
	p.says(condition(p.mm, kind, status, reason, message))
}

// not says that something is not so, and that the machine is not ready for that reason.
func (p *pass) not(kind, reason, message string) {
	p.is(kind, metav1.ConditionFalse, reason, message)
	p.is(v1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
}

// write writes the status, where it is another one than before. Where somebody was faster
// it returns errFaster, and nothing may go on from what the status was to say.
func (p *pass) write(ctx context.Context) error {
	if equality.Semantic.DeepEqual(p.before.Status, p.mm.Status) {
		return nil
	}
	if err := p.r.live.Status().Patch(ctx, p.mm, client.MergeFromWithOptions(p.before, client.MergeFromWithOptimisticLock{})); err != nil {
		return wrote(err, "writing the status of the MeshiMachine", "meshimachines")
	}
	log := logf.FromContext(ctx)
	for _, c := range p.turned {
		log.Info("the state of a MeshiMachine changed", "condition", c.Type, "status", c.Status, "reason", c.Reason, "message", c.Message)
	}
	p.before, p.turned = p.mm.DeepCopy(), nil
	return nil
}

// change writes something else than the status, which stays as it is to be written.
func (p *pass) change(ctx context.Context, what string, change func(*v1alpha1.MeshiMachine)) error {
	now := p.before.DeepCopy()
	change(now)
	if err := p.r.live.Patch(ctx, now, client.MergeFromWithOptions(p.before, client.MergeFromWithOptimisticLock{})); err != nil {
		return wrote(err, what, "meshimachines")
	}
	status, was := p.mm.Status, p.before.Generation
	now.DeepCopyInto(p.mm)
	now.DeepCopyInto(p.before)
	p.mm.Status = status
	for i := range p.mm.Status.Conditions {
		// (what this look says knows of its own write)
		if c := &p.mm.Status.Conditions[i]; c.ObservedGeneration == was {
			c.ObservedGeneration = now.Generation
		}
	}
	return nil
}

// wrote is the error of a write that did not go through. resource is what it wrote to.
func wrote(err error, what, resource string) error {
	switch {
	// (nobody was faster where the namespace is gone, as somebody forced it away: nothing in
	// it can be written until it is made again)
	case apierrors.IsConflict(err), apierrors.IsNotFound(err) && !ofNamespace(err):
		return errFaster
	case (apierrors.IsBadRequest(err) || apierrors.IsInvalid(err)) && strings.Contains(err.Error(), "unknown field"):
		return fmt.Errorf("%s: the CRD %s.%s in the cluster is older than meshi: upgrade meshi's CRDs (docs/install.md)", what, resource, v1alpha1.GroupVersion.Group)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// ofNamespace says whether an error of the API server is about a namespace, and not about an
// object in it.
func ofNamespace(err error) bool {
	var s apierrors.APIStatus
	return errors.As(err, &s) && s.Status().Details != nil && s.Status().Details.Kind == "namespaces"
}

// keep puts the finalizer and the annotation block-move on a machine.
func (p *pass) keep(ctx context.Context) error {
	if _, ok := p.mm.Annotations[annotationBlockMove]; ok && controllerutil.ContainsFinalizer(p.mm, v1alpha1.FinalizerMachine) {
		return nil
	}
	return p.change(ctx, "writing the finalizer of the MeshiMachine", func(mm *v1alpha1.MeshiMachine) {
		controllerutil.AddFinalizer(mm, v1alpha1.FinalizerMachine)
		if mm.Annotations == nil {
			mm.Annotations = map[string]string{}
		}
		mm.Annotations[annotationBlockMove] = "true"
	})
}

// live takes a machine that is not being deleted as far as it goes now.
func (p *pass) live(ctx context.Context, m *clusterv1.Machine, cluster *clusterv1.Cluster) (time.Duration, error) {
	r, mm := p.r, p.mm
	h, err := p.host(ctx)
	if err != nil {
		return 0, err
	}
	switch {
	case h != nil:
	case hadHost(mm):
		var why *missing
		if h, why, err = r.claims.again(ctx, mm); err != nil {
			return 0, err
		} else if h == nil {
			return p.lost(ctx, why)
		}
	default:
		why, system, err := r.waits(ctx, mm, m, cluster)
		if err != nil {
			return 0, err
		}
		var found choice
		if why == nil {
			if why, found, err = p.take(ctx, m, system); err != nil {
				return 0, err
			}
		}
		if why != nil {
			p.not(v1alpha1.ConditionHostClaimed, why.reason, why.message)
			return r.after(why), p.write(ctx)
		}
		h = found.host
	}
	if why := earlier(h, mm); why != nil {
		p.not(v1alpha1.ConditionHostClaimed, why.reason, why.message)
		return r.every, p.write(ctx)
	}
	// Whether this object is a restored one, and not the one that the claim was made for:
	// then its provider ID tells that the server runs for it. In one that the claim was made
	// for it tells nothing: somebody else may have written it before meshi could.
	restored := h.Spec.ConsumerRef.UID != mm.UID
	first := mm.Status.HostRef == nil
	mm.Status.HostRef = &v1alpha1.MachineHostRef{Namespace: h.Namespace, Name: h.Name}
	p.is(v1alpha1.ConditionHostClaimed, metav1.ConditionTrue, v1alpha1.ReasonClaimed, "the host "+h.Name)
	switch {
	case v1alpha1.Provisioned(mm):
		if err := r.claims.renew(ctx, mm, h); err != nil {
			return 0, err
		}
		if m != nil && cluster != nil && (m.DeletionTimestamp != nil || cluster.DeletionTimestamp != nil) {
			// (said before Cluster API comes to the machine, as nobody can tell any more once the
			// CRD was forced away and made again)
			if why, err := r.withCRD(ctx, cluster, m); err != nil {
				return 0, err
			} else if why != "" {
				p.is(v1alpha1.ConditionReady, metav1.ConditionFalse, v1alpha1.ReasonCRDDeleted, why+waitsForPerson(h))
			}
		}
		p.watches(h)
		return 0, p.write(ctx)
	// (one whose server is being given back is not reported any more: installs says why)
	case !v1alpha1.GivingBack(h) && (ranHere(h, mm) || restored && isServer(mm, h)):
		if err := p.reports(ctx, h); err != nil {
			return 0, err
		}
		// (only now: a restored object is known by the other UID in the claim, and that
		// would be gone if meshi stopped in between)
		return r.every, r.claims.renew(ctx, mm, h)
	}
	if err := r.claims.renew(ctx, mm, h); err != nil {
		return 0, err
	}
	if first {
		// Nothing is asked of a host before this is written: so an install runs only on the
		// one host that the status names.
		p.not(v1alpha1.ConditionInstalled, v1alpha1.ReasonInstalling, "the install on the host "+h.Name+" begins")
		if err := p.write(ctx); err != nil {
			return 0, err
		}
		logf.FromContext(ctx).Info("a machine has a host", "host", h.Name)
		r.claims.record(ctx, mm, h)
	}
	return p.installs(ctx, h, m, cluster)
}

// host is the host that is the machine's own by the cache; nil where none is, and then
// whoever goes on from that looks past it. The cache does for one that runs; else the host
// is read past it.
func (p *pass) host(ctx context.Context) (*v1alpha1.MeshiHost, error) {
	c, mm := p.r.claims, p.mm
	all, err := c.cached(ctx)
	if err != nil {
		return nil, err
	}
	h := itsHost(naming(all, mm), mm)
	if h == nil || v1alpha1.Provisioned(mm) && isRef(mm, h) && mm.DeletionTimestamp == nil {
		return h, nil
	}
	var now v1alpha1.MeshiHost
	if err := c.inventory.live.Get(ctx, client.ObjectKeyFromObject(h), &now); client.IgnoreNotFound(err) != nil {
		return nil, fmt.Errorf("reading the host %s: %w", h.Name, err)
	} else if err == nil && own(&now, mm) {
		return &now, nil
	}
	if all, err = c.everywhere(ctx); err != nil {
		return nil, err
	}
	return itsHost(naming(all, mm), mm), nil
}

// take claims a host for a machine that waits for nothing else.
func (p *pass) take(ctx context.Context, m *clusterv1.Machine, system *system) (why *waits, found choice, err error) {
	mm := p.mm
	if mm.Spec.ProviderID != "" {
		return foreign, choice{}, nil
	}
	selector, err := hostSelector(&mm.Spec.HostSelector)
	if err != nil {
		return &waits{v1alpha1.ReasonNoHost, fmt.Sprintf("spec.hostSelector is wrong, and cannot be changed: %s", err)}, choice{}, nil
	}
	if selector.Empty() {
		return nil, choice{}, errors.New("spec.hostSelector is empty, which the CRD refuses: meshi's CRDs are not those of this version")
	}
	found, err = p.r.claims.take(ctx, mm, want{selector: selector, location: m.Spec.FailureDomain, installs: system.refuses})
	if err == nil && found.host == nil {
		message := found.String()
		if m.Spec.FailureDomain != "" {
			message += " (the Machine asks for the location " + m.Spec.FailureDomain + ")"
		}
		why = &waits{v1alpha1.ReasonNoHost, message}
	}
	return why, found, err
}

// foreign is what a machine waits for that somebody gave a provider ID. Nothing tells it from
// one that a restore brought back without its status and whose host says nothing any more: so
// its finalizer stays too, and only a person can say that no server of its own runs on.
var foreign = &waits{v1alpha1.ReasonForeignProviderID, "somebody else than meshi wrote spec.providerID, and it cannot be changed: such a machine takes no server. Delete its Machine. " +
	"This object stays then until you remove its finalizer " + v1alpha1.FinalizerMachine + ", once you are sure that the server of that provider ID is not this machine's"}

// after is when to look again at a machine that waits; 0 where a watch tells.
func (r *machineReconciler) after(why *waits) time.Duration {
	switch why.reason {
	case v1alpha1.ReasonWaitingForCluster, v1alpha1.ReasonWaitingForControlPlane, v1alpha1.ReasonForeignProviderID:
		return 0
	}
	return r.every
}

// waits says what a machine waits for before a server can be installed for it, and else
// with what. The order is that of the plan of a machine's life: nothing takes a server
// while something else is missing. m and cluster are nil where Cluster API has not linked
// them yet.
func (r *machineReconciler) waits(ctx context.Context, mm *v1alpha1.MeshiMachine, m *clusterv1.Machine, cluster *clusterv1.Cluster) (*waits, *system, error) {
	switch {
	case m == nil:
		return &waits{v1alpha1.ReasonWaitingForCluster, "no Machine of Cluster API owns it yet"}, nil, nil
	case cluster == nil:
		return &waits{v1alpha1.ReasonWaitingForCluster, "Cluster API has not linked it to its Cluster yet (label " + clusterv1.ClusterNameLabel + ")"}, nil, nil
	case !isTrue(cluster.Status.Initialization.InfrastructureProvisioned):
		return &waits{v1alpha1.ReasonWaitingForCluster, "the Cluster's infrastructure is not provisioned yet: its MeshiCluster says why"}, nil, nil
	case m.Spec.Bootstrap.DataSecretName == nil || *m.Spec.Bootstrap.DataSecretName == "":
		return &waits{v1alpha1.ReasonWaitingForBootstrapData, "the bootstrap provider has not made the machine configuration yet: the Machine names no Secret"}, nil, nil
	case !isControlPlane(m) && !isTrue(cluster.Status.Initialization.ControlPlaneInitialized):
		return &waits{v1alpha1.ReasonWaitingForControlPlane, "a worker takes no server before the cluster's control plane answers"}, nil, nil
	case m.DeletionTimestamp != nil, cluster.DeletionTimestamp != nil:
		return &waits{v1alpha1.ReasonWaitingForCluster, "its Machine or its Cluster is being deleted"}, nil, nil
	}
	system, wrong, err := r.checker.checked(ctx, mm, m)
	return wrong, system, err
}

// hostSelector reads the selector of a machine. With several labels that are none it names
// the first by name, always the same one: a condition that changes each time would be
// written each time.
func hostSelector(s *metav1.LabelSelector) (labels.Selector, error) {
	for _, key := range slices.Sorted(maps.Keys(s.MatchLabels)) {
		if _, err := labels.NewRequirement(key, selection.Equals, []string{s.MatchLabels[key]}); err != nil {
			return nil, err
		}
	}
	return metav1.LabelSelectorAsSelector(s)
}
