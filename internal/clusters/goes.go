// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// This file holds how a machine goes (docs/design.md, "When a machine goes"). The host
// controller stops the server and erases its disks; here is who may order that.
//
// An object that has disappeared is never a permission to erase. The one thing that is: its
// Machine, found by its UID, is being deleted, and Cluster API has come so far that it waits
// for nothing but the infrastructure. Cluster API keeps a Machine until its infrastructure
// is gone. So where the Machine is not there any more, somebody tore it away, or the
// management cluster was restored: the server may run a cluster that lives, and a person
// decides.
//
// A Machine may also be deleted without anybody wanting that: Kubernetes deletes an object
// once nothing that its ownerReferences name is there, by its UID. After a restore everything
// has another UID. What owns a Machine, a MachineSet, a control plane or the Cluster, stays
// until its Machines are gone. So where none of it is there, nobody wanted this either.
//
// Kubernetes deletes the owners in the same way, and each of them deletes what it owns before
// it goes. So an owner that is being deleted itself says nothing yet: what owns it does.
//
// And with a namespace Kubernetes deletes everything in it, the Cluster too. Nobody said of
// the servers that they may go, so what was deleted with its namespace was not ordered. What
// was deleted before it was. That holds for the namespace that is there, and for an earlier one
// of its name that somebody forced away with its objects still in it.
//
// With a CRD Kubernetes deletes every object of its kind, in every namespace. So nothing is
// ordered while one goes that the machine hangs on. Since when it goes meshi cannot tell, and
// so it does not count either what somebody deleted before. A machine that waits for that
// waits for a person from then on. For where somebody forces a CRD away that hangs, and makes
// it again, everything of its kind is there again, still being deleted, and nothing tells why.

// goes goes on with a machine that is being deleted.
func (p *pass) goes(ctx context.Context) (time.Duration, error) {
	r, mm := p.r, p.mm
	if !controllerutil.ContainsFinalizer(mm, v1alpha1.FinalizerMachine) {
		return 0, nil // it goes without meshi, or waits for somebody else
	}
	h, err := p.host(ctx)
	if err != nil {
		return 0, err
	}
	why := ""
	if h == nil {
		if h, why, err = p.mayGo(ctx); err != nil {
			return 0, err
		}
	} else if stoppedFor(h, mm) {
		why = wasStopped
	}
	if why != "" {
		return 0, p.lets(ctx, why)
	}
	if h == nil && !hadHost(mm) {
		p.not(v1alpha1.ConditionHostClaimed, v1alpha1.ReasonForeignProviderID, "no host is claimed for it, and nothing is stopped or erased. Once you are sure that the server of its spec.providerID is not this machine's, or does not run any more, remove the finalizer "+
			v1alpha1.FinalizerMachine+" from this MeshiMachine")
		return r.every, p.write(ctx)
	}
	if h == nil {
		var why *missing
		if h, why, err = r.claims.again(ctx, mm); err != nil {
			return 0, err
		} else if h == nil {
			message := why.message
			switch {
			case why.passes:
			case p.givenBack(why):
				message += ". If the cluster's system does not run there any more, remove the finalizer " + v1alpha1.FinalizerMachine + " from this MeshiMachine"
			default:
				message += " and may still run: nothing is stopped or erased. If that is right, remove the finalizer " + v1alpha1.FinalizerMachine + " from this MeshiMachine"
			}
			p.without(why, message)
			return r.every, p.write(ctx)
		}
	}
	if why := earlier(h, mm); why != nil {
		if v1alpha1.GivingBack(h) {
			why = &waits{v1alpha1.ReasonGivingBack, givingBackText(h)}
		} else {
			why.message += ". If this object never had that server, or the server is to run on, remove the finalizer " + v1alpha1.FinalizerMachine + " from it"
		}
		p.not(v1alpha1.ConditionHostClaimed, why.reason, why.message)
		return r.every, p.write(ctx)
	}
	mm.Status.HostRef = &v1alpha1.MachineHostRef{Namespace: h.Namespace, Name: h.Name}
	p.is(v1alpha1.ConditionHostClaimed, metav1.ConditionTrue, v1alpha1.ReasonClaimed, "the host "+h.Name)
	notReady := func(reason, message string) (time.Duration, error) {
		p.is(v1alpha1.ConditionReady, metav1.ConditionFalse, reason, message)
		return r.every, p.write(ctx)
	}
	if v1alpha1.GivingBack(h) {
		return notReady(v1alpha1.ReasonGivingBack, givingBackText(h))
	}
	if saysNot(mm, v1alpha1.ConditionReady, v1alpha1.ReasonCRDDeleted) {
		return r.every, p.write(ctx) // for good
	}

	// Past the cache: what it does not have is not proved to be gone, and what is ordered
	// now is not taken back.
	m, err := ownerMachine(ctx, r.live, mm)
	if err != nil {
		return 0, err
	}
	var cluster *clusterv1.Cluster
	if m != nil {
		if cluster, err = clusterNamed(ctx, r.live, mm.Namespace, m.Spec.ClusterName); err != nil {
			return 0, err
		}
	}
	byPerson := waitsForPerson(h)
	if m == nil || cluster == nil {
		what := "its Machine is"
		if m != nil {
			what = "its Cluster is"
		}
		return notReady(v1alpha1.ReasonMachineGone, what+" gone, or another one has its name by now"+byPerson)
	}
	// (Read after the Machine and the Cluster: what was being deleted then was so before a
	// namespace that is not. And said before how far Cluster API is, as no give-back follows
	// after that, and as meshi's right to write here may be a Role that goes any moment.)
	var ns corev1.Namespace
	err = r.live.Get(ctx, client.ObjectKey{Name: mm.Namespace}, &ns)
	hidden := apierrors.IsForbidden(err)
	if err != nil && !hidden {
		return 0, fmt.Errorf("reading the namespace %s: %w", mm.Namespace, err)
	}
	if !hidden {
		if why, err := withNamespace(ctx, r.live, cluster, m, &ns); err != nil {
			return 0, err
		} else if why != "" {
			return notReady(v1alpha1.ReasonNamespaceDeleted, why+byPerson)
		}
	}
	// (Asked after the Machine and the Cluster were read: what was being deleted then, and its
	// CRD is not now, was not deleted with that. And said before how far Cluster API is, as it
	// is the only record, and as Cluster API may have gone with its CRDs and come no further.)
	if why, err := r.withCRD(ctx, cluster, m); err != nil {
		return 0, err
	} else if why != "" {
		return notReady(v1alpha1.ReasonCRDDeleted, why+byPerson)
	}
	switch {
	case m.DeletionTimestamp == nil:
		return notReady(v1alpha1.ReasonMachineNotDeleted, "delete the Machine instead. Its node will not be drained any more: drain it by hand first")
	case !waitsForInfrastructure(m):
		return notReady(v1alpha1.ReasonMachineNotDeleted, "its Machine is being deleted, and Cluster API does not wait for the infrastructure yet: the host "+h.Name+" is given back after that")
	case hidden:
		return notReady(v1alpha1.ReasonMachineGone, "its Machine is being deleted, and meshi may not read the namespace "+mm.Namespace+" (the right get on namespaces), so it cannot tell whether somebody wanted that or the whole namespace is being deleted"+byPerson)
	}
	if orphan, err := r.orphaned(ctx, m, cluster, ns.DeletionTimestamp); err != nil {
		return 0, err
	} else if orphan != "" {
		return notReady(v1alpha1.ReasonMachineGone, orphan+byPerson)
	}
	// A pause may be seconds old, and whoever brings a management cluster back begins with one.
	now, err := r.claims.live(ctx, mm)
	if err != nil {
		return 0, err
	}
	if _, moved := now.Annotations[annotationDeleteForMove]; moved || pausedCondition(cluster, now).Status == metav1.ConditionTrue {
		return r.every, nil // (the cache is behind, and the next look says so)
	}
	if err := p.orders(ctx, h, now.Spec.DisksOnReturn); err != nil {
		return 0, err
	}
	return notReady(v1alpha1.ReasonGivingBack, givingBackText(h))
}

// waitsForPerson is the end of what a machine says whose server only a person gives back.
func waitsForPerson(h *v1alpha1.MeshiHost) string {
	return ": nothing was stopped or erased on the host " + h.Name + ". To give the server back: " + giveBackCommand(h)
}

// wasStopped is why most machines may go.
const wasStopped = "the cluster's system on its server was stopped"

// mayGo says why a machine may go that no host names by the cache; "" where it may not. Or
// it returns the host that names it after all. Nothing is left of a machine that went, so
// this goes by nothing but what is there past the cache. One that waits for a person
// already is looked at there only once the cache has something new.
func (p *pass) mayGo(ctx context.Context) (h *v1alpha1.MeshiHost, why string, err error) {
	c, mm := p.r.claims, p.mm
	had := hadHost(mm) || mm.Spec.ProviderID != ""
	stopped := func(h v1alpha1.MeshiHost) bool { return stoppedFor(&h, mm) }
	all, err := c.cached(ctx)
	if err != nil {
		return nil, "", err
	}
	if had && (saysLost(mm) || saysNot(mm, v1alpha1.ConditionHostClaimed, v1alpha1.ReasonForeignProviderID)) && !slices.ContainsFunc(all, stopped) {
		return nil, "", nil
	}
	if all, err = c.everywhere(ctx); err != nil {
		return nil, "", err
	}
	switch h = itsHost(naming(all, mm), mm); {
	case h != nil && stoppedFor(h, mm), h == nil && slices.ContainsFunc(all, stopped):
		return nil, wasStopped, nil
	case h == nil && !had:
		return nil, "it never had a host", nil
	}
	return h, "", nil
}

// deletedBefore says whether an object is being deleted, and was so before its namespace.
// These times have whole seconds, and the same one proves nothing. Kubernetes begins with
// what is in a namespace 5 seconds after its deletion, so none of that is taken for
// something earlier, also where the clocks of two API servers are a little apart. since is
// nil for a namespace that stays.
func deletedBefore(o metav1.Object, since *metav1.Time) bool {
	at := o.GetDeletionTimestamp()
	return at != nil && (since == nil || at.Before(since))
}

// withNamespace says why the deletion of a Machine is no order, as it came with that of its
// namespace. "" where that stays, and where somebody asked for it before: for that of its
// Cluster, its own, or that of an owner between them. Who deletes a Cluster and then the
// namespace wants all of its machines to go, and most of them are deleted only after the
// namespace. Whether what was deleted first was wanted is another question (orphaned).
//
// Where somebody forced a namespace away that did not end, what has a finalizer stays. A new
// namespace of that name has it all again, and it is still being deleted. So where one of
// them was deleted before the namespace was made, nobody ordered anything, whatever followed.
// (Times have whole seconds. In the same one it counts as before for what is older than the
// namespace, and nothing but what an earlier one left is.)
func withNamespace(ctx context.Context, r client.Reader, cluster *clusterv1.Cluster, m *clusterv1.Machine, ns *corev1.Namespace) (string, error) {
	going, hidden, err := inDeletion(ctx, r, cluster, m)
	if err != nil {
		return "", err
	}
	if cluster.DeletionTimestamp != nil {
		going = append(going, cluster)
	}
	left := func(o metav1.Object) bool {
		made := o.GetCreationTimestamp()
		return made.Before(&ns.CreationTimestamp) && !ns.CreationTimestamp.Before(o.GetDeletionTimestamp())
	}
	before := func(o metav1.Object) bool { return deletedBefore(o, ns.DeletionTimestamp) }
	switch {
	case slices.ContainsFunc(going, left):
		return "the Cluster " + cluster.Name + " or this machine was deleted before the namespace " + ns.Name + " was made, and so perhaps only with an earlier one of that name", nil
	case ns.DeletionTimestamp == nil, slices.ContainsFunc(going, before):
		return "", nil
	}
	why := "the namespace " + ns.Name + " is being deleted, and nobody had deleted the Cluster " + cluster.Name + " or this machine before"
	if len(hidden) > 0 {
		why += ", as far as meshi can tell: it may not read what owns the machine (" + strings.Join(hidden, ", ") + ")"
	}
	return why, nil
}

// inDeletion are an object and what owns it, those that are being deleted, and hidden are the
// owners that meshi may not read. It goes upwards as unwanted does, through owners that are
// being deleted, and never past what that one looks at. way has the UIDs of the objects
// below o.
func inDeletion(ctx context.Context, r client.Reader, cluster *clusterv1.Cluster, o metav1.Object, way ...types.UID) (going []metav1.Object, hidden []string, err error) {
	if o.GetDeletionTimestamp() != nil {
		going = append(going, o)
	}
	way = append(way, o.GetUID())
	for _, ref := range o.GetOwnerReferences() {
		owner, err := ownerOf(ctx, r, cluster, schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind), ref.Name, ref.UID)
		switch {
		case apierrors.IsForbidden(err):
			hidden = append(hidden, ref.Kind+" "+ref.Name)
			continue
		case err != nil:
			return nil, nil, err
		case owner == nil, owner.GetUID() != ref.UID, slices.Contains(way, ref.UID), owner.GetDeletionTimestamp() == nil:
			continue
		}
		above, more, err := inDeletion(ctx, r, cluster, owner, way...)
		if err != nil {
			return nil, nil, err
		}
		going, hidden = append(going, above...), append(hidden, more...)
	}
	return going, hidden, nil
}

// withCRD says why the deletion of a Machine or its Cluster is no order, as a CRD goes that
// the Machine hangs on; "" where none does.
func (r *machineReconciler) withCRD(ctx context.Context, cluster *clusterv1.Cluster, m *clusterv1.Machine) (string, error) {
	crds, err := r.crdsGoing(ctx, cluster, m)
	if err != nil || len(crds) == 0 {
		return "", err
	}
	return "CRDs are being deleted, or are gone, and every object of their kinds with them: " + strings.Join(crds, ", ") +
		". meshi cannot tell whether somebody had deleted the Cluster " + cluster.Name + " or this machine before", nil
}

// crdsGoing names the CRDs that are being deleted, or are gone, of the kinds that a Machine
// hangs on: those of Cluster API itself, of its control plane, and of what else owns it.
//
// The API server tells everybody which kinds it has. Of one whose CRD is being deleted nobody
// can make an object, and the verb create is missing: so from before the first object is
// deleted until the last one is gone. Since when that is so it does not tell, and the CRD
// itself takes a right for the whole cluster. It is asked each time: the client keeps what it
// heard once.
func (r *machineReconciler) crdsGoing(ctx context.Context, cluster *clusterv1.Cluster, m *clusterv1.Machine) ([]string, error) {
	var going []string
	goes := func(kind schema.GroupKind) {
		plural, _ := meta.UnsafeGuessKindToResource(kind.WithVersion("")) // (Cluster API asks for such names)
		if name := plural.GroupResource().String(); !slices.Contains(going, name) {
			going = append(going, name)
		}
	}
	core, err := r.kindsOf(ctx, clusterv1.GroupVersion.String())
	if err != nil {
		return nil, err
	}
	for _, kind := range []string{"Cluster", "Machine", "MachineSet", "MachineDeployment"} {
		if _, lives := findKind(core, kind); !lives {
			goes(clusterv1.GroupVersion.WithKind(kind).GroupKind())
		}
	}
	if ref := cluster.Spec.ControlPlaneRef; isControlPlane(m) && ref.IsDefined() {
		if _, lives, err := r.served(ctx, ref.GroupKind()); err != nil {
			return nil, err
		} else if !lives {
			goes(ref.GroupKind())
		}
	}
	for _, ref := range m.OwnerReferences {
		its, err := r.kindsOf(ctx, ref.APIVersion)
		if err != nil {
			return nil, err
		}
		// (of an owner whose kind is not there, orphaned says that it is gone)
		if known, lives := findKind(its, ref.Kind); known && !lives {
			goes(schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).GroupKind())
		}
	}
	return going, nil
}

// kindsOf asks the API server which kinds it has in a group and version, and what can be done
// with each; none where it does not have that version.
func (r *machineReconciler) kindsOf(ctx context.Context, version string) ([]metav1.APIResource, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	list, err := r.serves(ctx, version)
	switch {
	case apierrors.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("asking the API server for the kinds of %s: %w", version, err)
	}
	return list.APIResources, nil
}

// findKind says whether a kind is one of some, and whether its CRD is not being deleted.
func findKind(kinds []metav1.APIResource, kind string) (known, lives bool) {
	for _, its := range kinds { // (a subresource has the kind too, and never create)
		if its.Kind == kind {
			known, lives = true, lives || slices.Contains(its.Verbs, "create")
		}
	}
	return known, lives
}

// served is a kind in a version that the API server has now, nil where it has none, and
// whether its CRD is not being deleted. The mapper of the client does not do for that: it
// keeps the version that it heard of first, also once an upgrade of the provider took that
// away.
func (r *machineReconciler) served(ctx context.Context, kind schema.GroupKind) (now *schema.GroupVersionKind, lives bool, err error) {
	asking, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	group, err := r.group(asking, kind.Group)
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("asking the API server for the versions of %s: %w", kind.Group, err)
	}
	for _, version := range group.Versions {
		its, err := r.kindsOf(ctx, version.GroupVersion)
		if err != nil {
			return nil, false, err
		}
		if known, lives := findKind(its, kind.Kind); known {
			in := kind.WithVersion(version.Version)
			return &in, lives, nil
		}
	}
	return nil, false, nil
}

// orphaned says of a Machine that is being deleted why nobody may have wanted that; "" where
// somebody did. since is when its namespace was deleted, nil for one that stays.
func (r *machineReconciler) orphaned(ctx context.Context, m *clusterv1.Machine, cluster *clusterv1.Cluster, since *metav1.Time) (string, error) {
	const text = "its Machine is being deleted"
	if why, err := unwanted(ctx, r.live, cluster, m, text); err != nil || why != "" {
		return why, err
	}
	return r.controlPlaneAlone(ctx, cluster, m, since, text)
}

// unwanted says of an object that is being deleted why nobody may have wanted that: nothing
// that its ownerReferences name is there any more, as for the garbage collection of
// Kubernetes. An owner that is being deleted too is asked the same, and so on upwards: where
// nobody wanted that one to go, it took this one along. "" where an owner is there, or the
// object has none: nothing but a person, or a controller that they gave the order to, deletes
// such a one. text says what is being deleted so far, and way has the UIDs of the objects
// below this one.
func unwanted(ctx context.Context, r client.Reader, cluster *clusterv1.Cluster, o metav1.Object, text string, way ...types.UID) (string, error) {
	var gone, hidden []string
	there := false
	way = append(way, o.GetUID())
	for _, ref := range o.GetOwnerReferences() {
		what := ref.Kind + " " + ref.Name
		owner, err := ownerOf(ctx, r, cluster, schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind), ref.Name, ref.UID)
		switch {
		case apierrors.IsForbidden(err):
			hidden = append(hidden, what)
		case err != nil:
			return "", err
		// (one that is younger than the deletion came too late to want it: somebody wrote its
		// UID into an object that was going already)
		case owner == nil, owner.GetUID() != ref.UID, slices.Contains(way, ref.UID), owner.GetCreationTimestamp().After(o.GetDeletionTimestamp().Time):
			gone = append(gone, what)
		case owner.GetDeletionTimestamp() == nil:
			there = true
		default:
			if why, err := unwanted(ctx, r, cluster, owner, text+", and so is the "+what, way...); err != nil || why != "" {
				return why, err
			}
			there = true
		}
	}
	switch {
	case there:
		return "", nil
	case len(hidden) > 0:
		return text + ", and meshi may not read what owns it (" + strings.Join(hidden, ", ") + "), so it cannot tell whether somebody wanted that or Kubernetes did it after a restore", nil
	case len(gone) > 0:
		return text + ", but what owned it is gone, or another one has its name by now (" + strings.Join(gone, ", ") + "), and then Kubernetes deletes it by itself, as after a restore", nil
	}
	return "", nil
}

// controlPlaneAlone says of a control plane's Machine that is being deleted why nobody may
// have wanted that, where its control plane goes and its Cluster does not. A control plane in
// deletion has every control plane Machine of its cluster deleted, whoever owns that. And its
// own ownerReferences do not tell for long that Kubernetes deleted it: Cluster API writes the
// UID that the Cluster has now into them, also while it is being deleted. Who wants a cluster
// to go deletes its Cluster. What of the two is deleted only with the namespace says nothing.
func (r *machineReconciler) controlPlaneAlone(ctx context.Context, cluster *clusterv1.Cluster, m *clusterv1.Machine, since *metav1.Time, text string) (string, error) {
	ref := cluster.Spec.ControlPlaneRef
	if !isControlPlane(m) || !ref.IsDefined() || deletedBefore(cluster, since) {
		return "", nil
	}
	kind, _, err := r.served(ctx, ref.GroupKind())
	if err != nil {
		return "", err
	} else if kind == nil {
		return "", fmt.Errorf("the API server does not have the kind %s any more", ref.GroupKind()) // (crdsGoing says so the next time)
	}
	what := ref.Kind + " " + ref.Name
	o, err := ownerOf(ctx, r.live, cluster, *kind, ref.Name, "")
	switch {
	case apierrors.IsForbidden(err):
		return text + ", and meshi may not read its control plane (" + what + "), so it cannot tell whether somebody wanted that or Kubernetes did it after a restore", nil
	case err != nil:
		return "", err
	case o == nil, !deletedBefore(o, since):
		return "", nil
	}
	but := ", but not the Cluster " + cluster.Name
	if cluster.DeletionTimestamp != nil {
		but = ", but the Cluster " + cluster.Name + " only since its namespace is"
	}
	return text + ", and so is the " + what + but + ": Kubernetes deletes a control plane alone after a restore", nil
}

// ownerOf reads an object of a cluster that may own others: the Cluster as the caller has it,
// where the UID is its; nil where there is none.
func ownerOf(ctx context.Context, r client.Reader, cluster *clusterv1.Cluster, kind schema.GroupVersionKind, name string, uid types.UID) (metav1.Object, error) {
	if uid == cluster.UID {
		return cluster, nil
	}
	o := &metav1.PartialObjectMetadata{}
	o.SetGroupVersionKind(kind)
	switch err := r.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: name}, o); {
	case apierrors.IsNotFound(err), meta.IsNoMatchError(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading the %s %s, which may own machines: %w", kind.Kind, name, err)
	}
	return o, nil
}

// waitsForInfrastructure says of a Machine that is being deleted whether Cluster API has
// come so far that the server may go: after the drain, the volumes and every hook.
func waitsForInfrastructure(m *clusterv1.Machine) bool {
	c := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineDeletingCondition)
	return c != nil && c.Status == metav1.ConditionTrue && c.Reason == clusterv1.MachineDeletingWaitingForInfrastructureDeletionReason
}

// lets takes the finalizer away: the object goes.
func (p *pass) lets(ctx context.Context, why string) error {
	if err := p.change(ctx, "removing the finalizer of the MeshiMachine", func(mm *v1alpha1.MeshiMachine) {
		controllerutil.RemoveFinalizer(mm, v1alpha1.FinalizerMachine)
	}); err != nil {
		return err
	}
	logf.FromContext(ctx).Info("a machine goes", "why", why)
	return nil
}

// stoppedFor says whether the give-back of a host was for a machine, and came so far that
// the cluster's system does not run any more. status.giveBack stays after its end: so a
// machine learns of it that nobody looked at meanwhile.
func stoppedFor(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) bool {
	st := h.Status.GiveBack
	if st == nil || st.StoppedAt == nil || !st.Consumer.Same(v1alpha1.HostConsumer{Namespace: mm.Namespace, Name: mm.Name}) {
		return false
	}
	if names(h, mm) {
		// the claim stands, and what ended may be the give-back before it
		return own(h, mm) && v1alpha1.GivingBack(h) && st.State != v1alpha1.GiveBackEnded && st.Consumer.UID == h.Spec.ConsumerRef.UID
	}
	its := isRef(mm, h) || isServer(mm, h)
	if mm.Status.HostRef != nil && !its {
		return false // (a second host that named it)
	}
	// A restored object has another UID, and may be younger than the stop. So for the server
	// that is its own it counts what came after: without an install under its name nothing of
	// it runs there.
	return st.Consumer.UID == mm.UID || its && !installedSince(h, requester(mm), st.StoppedAt)
}

// installedSince says whether an install that somebody asked for began on a host since a
// time, or is still to begin.
func installedSince(h *v1alpha1.MeshiHost, by string, at *metav1.Time) bool {
	return openInstall(h, by) != "" || slices.ContainsFunc(h.Status.Installs, func(in v1alpha1.HostInstall) bool {
		return in.By == by && (in.StartedAt == nil || !in.StartedAt.Before(at))
	})
}

// orders orders the host controller to give a machine's host back, and what becomes of its
// disks. Nothing else does, and nobody takes it back.
func (p *pass) orders(ctx context.Context, h *v1alpha1.MeshiHost, disks v1alpha1.DisksOnReturn) error {
	mm, now := p.mm, metav1.NewTime(p.r.claims.now())
	order := &v1alpha1.HostGiveBack{
		Disks: v1alpha1.GiveBackKeep, By: requester(mm), At: &now,
		Provisioned: v1alpha1.Provisioned(mm) || isServer(mm, h) || ranHere(h, mm),
	}
	if disks == v1alpha1.DisksErase || disks == "" {
		order.Disks = v1alpha1.GiveBackErase
	}
	if gaveUp(h, mm) {
		// in the pool the next machine would take the broken server at once
		order.ThenHold = thenHold(h, mm)
	}
	before := h.DeepCopy()
	h.Spec.GiveBack = order
	if err := p.r.claims.hosts.Patch(ctx, h, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
		return wrote(err, "ordering to give the host "+h.Name+" back", "meshihosts")
	}
	logf.FromContext(ctx).Info("ordered to give the host of a machine back", "host", h.Name, "disks", order.Disks, "provisioned", order.Provisioned, "thenHold", order.ThenHold != "")
	return nil
}

// thenHold is the note of a host that could not be installed.
func thenHold(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) string {
	note := fmt.Sprintf("%d installs for the machine %s/%s failed", mm.Status.Install.Attempts, mm.Namespace, mm.Name)
	message := ""
	if in := v1alpha1.InstallOf(h, mm.Status.Install.OperationID); in != nil {
		message = in.Message
	} else if op := h.Status.LastOperation; op != nil && op.ID == mm.Status.Install.OperationID {
		message = op.Message
	}
	if message != "" {
		note += "; the last one: " + message
	}
	note = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, note)
	for len(note) > v1alpha1.MaxHoldNote {
		_, n := utf8.DecodeLastRuneInString(note)
		note = note[:len(note)-n]
	}
	return note
}

// givingBackText says how far the give-back of a machine's host is, without the host's own
// words: who sees the machine may not see the inventory.
func givingBackText(h *v1alpha1.MeshiHost) string {
	text := "the host " + h.Name + " is being given back: this object goes once the cluster's system on it was stopped"
	if st := h.Status.GiveBack; st != nil && st.State == v1alpha1.GiveBackWaiting {
		text += ". That did not get through yet: " + giveUpText(h)
	}
	return text
}

// giveUpText is what a person can do about a give-back that does not get through.
func giveUpText(h *v1alpha1.MeshiHost) string {
	return "the host says why, and meshi tries again. To give up on the server: " + patchCommand(h, `{"spec":{"giveBack":{"giveUp":true}}}`)
}

// giveBackCommand is how a person gives a claimed host back.
func giveBackCommand(h *v1alpha1.MeshiHost) string {
	return patchCommand(h, `{"spec":{"giveBack":{"disks":"Erase","by":"<your name>","provisioned":true}}}`)
}

func patchCommand(h *v1alpha1.MeshiHost, patch string) string {
	return fmt.Sprintf("kubectl -n %s patch meshihost %s --type merge -p '%s'", h.Namespace, h.Name, patch)
}
