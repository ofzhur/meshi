// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
)

// This file holds the claim: how a host becomes a machine's (docs/design.md, "How a
// machine takes a host"). spec.consumerRef is the claim, and all of meshi that spares a
// claimed host goes by it. Here is the only place where the machines' side writes it; the
// host's side takes it away at the end of a give-back.
//
// A machine has at most one host in its life. So whoever claims looks first, past the
// cache, whether a host names the machine already, and once more when its claim is
// written: two processes that both take themselves for the leader see each other then.

// auditActor is who the audit log says claimed a host.
const auditActor = "cluster-machines"

// errFaster is the answer of a write that somebody else was faster than, or of an object
// that changed since it was read: look again in a moment.
var errFaster = errors.New("somebody else was faster: meshi looks again")

// errTwice is the errFaster of a claim that was taken back, as another process claimed
// another host for the same machine.
var errTwice = fmt.Errorf("two processes claimed a host for one machine: %w", errFaster)

// claims writes the claims of all listed namespaces.
type claims struct {
	inventory
	// hosts writes MeshiHosts; objects reads the MeshiMachines of a listed namespace past
	// the cache.
	hosts   client.Client
	objects client.Reader
	// one is the same for all listed namespaces: machines of one meshi do not race each
	// other for a host.
	one   *sync.Mutex
	audit audit.Recorder
}

// requester is the name under which a machine asks for operations.
func requester(mm *v1alpha1.MeshiMachine) string {
	return v1alpha1.ConsumerRequester(&v1alpha1.MeshiHost{Spec: v1alpha1.MeshiHostSpec{ConsumerRef: refOf(mm)}})
}

// refOf is the claim of a machine. It is no owner reference: garbage collection must never
// delete a host.
func refOf(mm *v1alpha1.MeshiMachine) *corev1.ObjectReference {
	return &corev1.ObjectReference{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiMachine", Namespace: mm.Namespace, Name: mm.Name, UID: mm.UID}
}

// names says whether the claim on a host is a machine's: by its namespace and name, as a
// restore gives the object another UID, or by its UID.
func names(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) bool {
	c := h.Spec.ConsumerRef
	return c != nil && (v1alpha1.AskedByConsumer(h, requester(mm)) || c.UID != "" && c.UID == mm.UID)
}

// naming are the hosts of all that name a machine, by their names.
func naming(all []v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) []*v1alpha1.MeshiHost {
	var out []*v1alpha1.MeshiHost
	for i := range all {
		if names(&all[i], mm) {
			out = append(out, all[i].DeepCopy())
		}
	}
	slices.SortFunc(out, func(a, b *v1alpha1.MeshiHost) int {
		return strings.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name)
	})
	return out
}

// itsHost is which of the hosts that name a machine is its own: the one of its status, else
// the one that was claimed for this very object, else that of its provider ID, else the
// first. nil where none is.
func itsHost(hosts []*v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) *v1alpha1.MeshiHost {
	var first *v1alpha1.MeshiHost
	rank := 0
	for _, h := range hosts {
		r := 1
		switch {
		case !own(h, mm):
			continue
		case isRef(mm, h):
			r = 4
		case h.Spec.ConsumerRef.UID == mm.UID:
			r = 3
		case isServer(mm, h):
			r = 2
		}
		if r > rank {
			first, rank = h, r
		}
	}
	return first
}

// own says whether a host that names a machine is the machine's. One that says which host
// it has has no other, but where the object of its server was made anew under another name:
// a second host that names it is not its own, whoever wrote that, and may have any server
// behind it. One that says nothing yet may have any that names it, but not the server of
// another provider ID than its own.
func own(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) bool {
	switch {
	case !names(h, mm):
		return false
	case mm.Status.HostRef != nil:
		return isRef(mm, h) || v1alpha1.Provisioned(mm) && isServer(mm, h)
	}
	return mm.Spec.ProviderID == "" || isServer(mm, h) || providerID(h) == "" || h.Spec.ConsumerRef.UID == mm.UID
}

// earlier says why a machine does not go on with a host that names it, as the claim was
// made for another object of its name; nil where it does. That may have been this very
// machine, before a restore, or an earlier one that happened to have its name. Only the
// provider ID tells the two apart, which meshi alone writes and a restore brings back: the
// server of a cluster that lives must not be taken for that of a new machine, and the other
// way round. Nothing is written to the host meanwhile, as the UID of its claim is what says
// that it was another object's.
func earlier(h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) *waits {
	uid, host := h.Spec.ConsumerRef.UID, "the host "+h.Name
	switch {
	case v1alpha1.Provisioned(mm):
		return nil
	case isServer(mm, h) && v1alpha1.GivingBack(h) && uid != mm.UID && mm.Status.HostRef == nil:
		// A backup that is older than the deletion brought this machine back. Cluster API would
		// count on a server that is stopped and erased.
		return &waits{v1alpha1.ReasonGivingBack, host + " is the server of spec.providerID, and is being given back since before this object came, as after a restore. Cluster API is not told of it, and this machine takes no other host: delete its Machine" + notThrough(h)}
	case isServer(mm, h):
		return nil
	case mm.Spec.ProviderID != "" && providerID(h) == "" && (uid != mm.UID || mm.Status.HostRef == nil):
		return &waits{v1alpha1.ReasonEarlierMachine, host + " is claimed for a machine of this name, and its account has not said yet which server it is: meshi goes on once it knows whether that is the one of spec.providerID"}
	case mm.Status.HostRef != nil, uid == mm.UID, uid == "": // (without a UID a person wrote the claim, for this one)
		return nil
	case v1alpha1.GivingBack(h):
		return &waits{v1alpha1.ReasonEarlierMachine, host + " was the one of an earlier machine of this name, and is being given back: this one takes a free host after that" + notThrough(h)}
	case openInstall(h, requester(mm)) != "":
		return &waits{v1alpha1.ReasonEarlierMachine, host + " is claimed for an earlier machine of this name, and its install still runs"}
	case ranHere(h, mm):
		return &waits{v1alpha1.ReasonEarlierMachine, host + " is claimed for an earlier machine of this name, and was installed for it: a cluster may run there. Nothing is done to it. " +
			"Where this object is that machine, and a restore brought it back without its provider ID, write that: " + providerIDCommand(mm, h) + ". Else give the server back, and this machine takes a free host after that: " + giveBackCommand(h)}
	}
	return nil
}

// notThrough is what a person can do about a give-back that waits; "" where it does not.
func notThrough(h *v1alpha1.MeshiHost) string {
	if st := h.Status.GiveBack; st == nil || st.State != v1alpha1.GiveBackWaiting {
		return ""
	}
	return ". It does not get through yet: " + giveUpText(h)
}

// providerIDCommand is how a person says that a machine is the one that ran on a host.
func providerIDCommand(mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) string {
	return fmt.Sprintf(`kubectl -n %s patch meshimachine %s --type merge -p '{"spec":{"providerID":"%s"}}'`, mm.Namespace, mm.Name, providerID(h))
}

// isRef says whether the status of a machine names a host.
func isRef(mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) bool {
	ref := mm.Status.HostRef
	return ref != nil && ref.Namespace == h.Namespace && ref.Name == h.Name
}

// hadHost says whether a machine had a host at some time, as far as it says so itself.
func hadHost(mm *v1alpha1.MeshiMachine) bool {
	return mm.Status.HostRef != nil || mm.Status.Install != nil || v1alpha1.Provisioned(mm)
}

// write is the one function that writes a claim: that of a machine, with the finalizer that
// keeps the host until its server was given back, or no claim where mm is nil. The host is
// as somebody read it past the cache, and nothing is written where it changed since.
func (c claims) write(ctx context.Context, h *v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) error {
	before := h.DeepCopy()
	if mm != nil {
		h.Spec.ConsumerRef = refOf(mm)
		controllerutil.AddFinalizer(h, v1alpha1.FinalizerClaimed)
	} else {
		h.Spec.ConsumerRef = nil
		controllerutil.RemoveFinalizer(h, v1alpha1.FinalizerClaimed)
	}
	err := c.hosts.Patch(ctx, h, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	switch {
	case err == nil:
		return nil
	case apierrors.IsConflict(err), apierrors.IsNotFound(err):
		before.DeepCopyInto(h)
		return errFaster
	}
	before.DeepCopyInto(h)
	return fmt.Errorf("writing the claim on the host %s: %w", h.Name, err)
}

// live is the machine as it is past the cache: errFaster where it is not the one that the
// caller knows any more, as nobody claims a host for such a one.
func (c claims) live(ctx context.Context, mm *v1alpha1.MeshiMachine) (*v1alpha1.MeshiMachine, error) {
	var now v1alpha1.MeshiMachine
	if err := c.objects.Get(ctx, client.ObjectKeyFromObject(mm), &now); apierrors.IsNotFound(err) {
		return nil, errFaster
	} else if err != nil {
		return nil, fmt.Errorf("reading the MeshiMachine %s/%s: %w", mm.Namespace, mm.Name, err)
	}
	if now.UID != mm.UID {
		return nil, errFaster
	}
	return &now, nil
}

// take finds the host that a machine gets and claims it; a choice without a host says why
// there is none. The host may also have named the machine before, where an earlier write
// went through and its answer was lost, or where an earlier machine had its name.
func (c claims) take(ctx context.Context, mm *v1alpha1.MeshiMachine, w want) (choice, error) {
	// Most looks find nothing, and need nobody past the cache.
	cached, err := c.cached(ctx)
	if err != nil {
		return choice{}, err
	}
	found, err := c.choose(ctx, w, cached)
	if err != nil || found.host == nil {
		return found, err
	}

	c.one.Lock()
	defer c.one.Unlock()
	now, err := c.live(ctx, mm)
	if err != nil {
		return choice{}, err
	}
	if now.DeletionTimestamp != nil || hadHost(now) || now.Spec.ProviderID != "" || !controllerutil.ContainsFinalizer(now, v1alpha1.FinalizerMachine) {
		return choice{}, errFaster
	}
	all, err := c.everywhere(ctx)
	if err != nil {
		return choice{}, err
	}
	if h := itsHost(naming(all, mm), mm); h != nil {
		return choice{host: h}, nil
	}
	if found, err = c.choose(ctx, w, all); err != nil || found.host == nil {
		return found, err
	}
	if err := c.write(ctx, found.host, mm); err != nil {
		return choice{}, err
	}
	if err := c.alone(ctx, mm, found.host); err != nil {
		return choice{}, err
	}
	if err := c.stillFree(ctx, mm, found.host); err != nil {
		return choice{}, err
	}
	return found, nil
}

// stillFree makes sure, past the cache, that the disks of a host are free now that it is
// claimed. The decision about them is an object of its own: so a person may have replaced it
// between meshi's look at it and the claim, for an install of their own. While a host is
// claimed nobody else decides. Where the disks are not free the claim is taken back.
func (c claims) stillFree(ctx context.Context, mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) error {
	kept, err := c.disks(ctx, client.ObjectKeyFromObject(h))
	if err != nil {
		return err // (the next look finds the claim, and the install asks again)
	}
	if kept != nil && ofDisks(h, kept, c.now()) == fits {
		return nil
	}
	if err := c.back(ctx, mm, h); err != nil {
		return err
	}
	logf.FromContext(ctx).Info("took the claim on a host back: somebody decided about its disks meanwhile, and not for a cluster", "host", h.Name)
	return errFaster
}

// alone makes sure, past the cache, that the claim just written is the only one of the
// machine, and that the machine is still there. Else it takes that claim back: nobody was
// asked to do anything with the server yet. Of two processes that claim at the same time
// at least one sees the other's claim here.
func (c claims) alone(ctx context.Context, mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) error {
	_, gone := c.live(ctx, mm)
	if gone != nil && !errors.Is(gone, errFaster) {
		return gone // (the next look finds the claim)
	}
	all, err := c.everywhere(ctx)
	if err != nil {
		return err
	}
	two := slices.ContainsFunc(naming(all, mm), func(o *v1alpha1.MeshiHost) bool { return o.UID != h.UID })
	if gone == nil && !two {
		return nil
	}
	if err := c.back(ctx, mm, h); err != nil {
		return err
	}
	if two {
		logf.FromContext(ctx).Info("took the claim on a host back: another host names the same machine, as if two processes looked after it", "host", h.Name)
		return errTwice
	}
	return errFaster
}

// backRounds is how often meshi tries to take a claim back where somebody changed the host
// meanwhile.
const backRounds = 5

// back takes a claim back that this process wrote a moment ago. The host's side sees a claim
// at once, and writes to the host: so this reads the host again where it changed, and goes
// by what is there now. A claim stays that another process goes on with already.
func (c claims) back(ctx context.Context, mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) error {
	for round := 1; ; round++ {
		now, err := c.live(ctx, mm)
		if err == nil && isRef(now, h) {
			return errFaster
		} else if err != nil && !errors.Is(err, errFaster) {
			return err
		}
		if err = c.write(ctx, h, nil); !errors.Is(err, errFaster) {
			return err
		} else if round == backRounds {
			return fmt.Errorf("taking the claim on the host %s back, which the machine is not to have: somebody changes the host all the time", h.Name)
		}
		var found v1alpha1.MeshiHost
		if err := c.inventory.live.Get(ctx, client.ObjectKeyFromObject(h), &found); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !names(&found, mm) {
			return nil
		}
		h = &found
	}
}

// renew gives the claim on a machine's host the UID that the machine has now, and
// completes one that a person wrote with kubectl.
func (c claims) renew(ctx context.Context, mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) error {
	if *h.Spec.ConsumerRef == *refOf(mm) || v1alpha1.GivingBack(h) || h.DeletionTimestamp != nil {
		return nil
	}
	if _, err := c.live(ctx, mm); err != nil {
		return err
	}
	return c.write(ctx, h, mm)
}

// missing is why no host names a machine that had one.
type missing struct {
	waits
	// passes says that meshi claims the host by itself once that is over.
	passes bool
}

// saysLost says whether a machine says already that it has no host any more.
func saysLost(mm *v1alpha1.MeshiMachine) bool {
	return saysNot(mm, v1alpha1.ConditionHostClaimed, v1alpha1.ReasonHostDeleted) || saysNot(mm, v1alpha1.ConditionHostClaimed, v1alpha1.ReasonNotClaimed)
}

// saysNot says whether a condition of a machine is False for a reason.
func saysNot(mm *v1alpha1.MeshiMachine, kind, reason string) bool {
	c := meta.FindStatusCondition(mm.Status.Conditions, kind)
	return c != nil && c.Status == metav1.ConditionFalse && c.Reason == reason
}

// again claims the host of a machine whose server ran the cluster's system, where the host
// object was made anew and lost its claim (docs/design.md, "After a restore"). Where that is
// not so it says why the machine has none. A machine that waits for a person looks again all
// the time: so it asks nobody past the cache while that has nothing new.
func (c claims) again(ctx context.Context, mm *v1alpha1.MeshiMachine) (*v1alpha1.MeshiHost, *missing, error) {
	if saysLost(mm) {
		all, err := c.cached(ctx)
		if err != nil {
			return nil, nil, err
		}
		if itsHost(naming(all, mm), mm) == nil {
			if _, why, err := c.anew(ctx, c.cache, all, mm); err != nil || why != nil {
				return nil, why, err
			}
		}
	}
	c.one.Lock()
	defer c.one.Unlock()
	all, err := c.everywhere(ctx)
	if err != nil {
		return nil, nil, err
	}
	if h := itsHost(naming(all, mm), mm); h != nil {
		return h, nil, nil
	}
	h, why, err := c.anew(ctx, c.inventory.live, all, mm)
	if err != nil || why != nil {
		return nil, why, err
	}
	kept, err := c.disks(ctx, client.ObjectKeyFromObject(h))
	if err != nil {
		return nil, nil, err
	}
	if kept != nil && kept.Spec.Decision != nil {
		return nil, madeAnew(mm, h, "there is a decision about its disks, as if somebody wanted the server for something else: meshi claims it once that is gone"), nil
	}
	if _, err := c.live(ctx, mm); err != nil {
		return nil, nil, err
	}
	if err := c.write(ctx, h, mm); err != nil {
		return nil, nil, err
	}
	if err := c.alone(ctx, mm, h); err != nil {
		return nil, nil, err
	}
	logf.FromContext(ctx).Info("claimed the host of a machine again: its object was made anew", "host", h.Name)
	return h, nil, nil
}

// anew is the host that stands for the server of a machine which none of all names, where
// its object was made anew and nothing was done with it since; else why there is none. r
// reads accounts.
//
// A claim that somebody ended is ended for good: what makes the host object anew later gives
// the machine nothing back, as the object says nothing any more of who has the server. So a
// machine that says NotClaimed stays with that, and one whose host went while it was given
// back does not claim it again. Nothing but the word of the machine itself tells of both.
func (c claims) anew(ctx context.Context, r client.Reader, all []v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine) (*v1alpha1.MeshiHost, *missing, error) {
	if saysNot(mm, v1alpha1.ConditionHostClaimed, v1alpha1.ReasonNotClaimed) {
		return nil, notClaimed(mm), nil
	}
	h := serverOf(all, mm, c.namespace)
	if h != nil && h.DeletionTimestamp != nil {
		h = nil
	}
	givenBack := saysNot(mm, v1alpha1.ConditionReady, v1alpha1.ReasonGivingBack)
	switch {
	case h == nil && givenBack:
		return nil, &missing{waits: waits{v1alpha1.ReasonHostDeleted, serverText(mm) + " was being given back when it went from the inventory, and nobody can see any more whether that ended"}}, nil
	case h == nil:
		return nil, &missing{waits: waits{v1alpha1.ReasonHostDeleted, serverText(mm) + " is not in the inventory any more"}}, nil
	case givenBack, !v1alpha1.Provisioned(mm), mm.Spec.ProviderID == "", !untouched(h):
		// (only meshi writes a status: a provider ID alone proves nothing)
		return nil, notClaimed(mm), nil
	}
	if v1alpha1.IsHeld(h) {
		return nil, madeAnew(mm, h, "it is held: meshi claims it once it is released"), nil
	}
	if v1alpha1.OperationActive(h) {
		return nil, madeAnew(mm, h, "an operation runs on it: meshi claims it after that"), nil
	}
	twin, err := c.twin(ctx, r, h, all)
	if err != nil {
		return nil, nil, err
	}
	if twin {
		return nil, madeAnew(mm, h, "its account is gone, or another host stands for the same server: meshi claims it once that is over"), nil
	}
	return h, nil, nil
}

// madeAnew is the missing of a machine whose host object was made anew, and that claims it
// as soon as something is over.
func madeAnew(mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost, why string) *missing {
	return &missing{waits: waits{v1alpha1.ReasonHostDeleted, "the host object of " + serverText(mm) + " was made anew, as " + h.Name + ", and " + why}, passes: true}
}

// notClaimed is the missing of a machine whose server is there, and somebody else's or
// nobody's by now.
func notClaimed(mm *v1alpha1.MeshiMachine) *missing {
	return &missing{waits: waits{v1alpha1.ReasonNotClaimed, serverText(mm) + " is not claimed for it any more"}}
}

// twin says whether another host stands for the same server as h.
func (c claims) twin(ctx context.Context, r client.Reader, h *v1alpha1.MeshiHost, all []v1alpha1.MeshiHost) (bool, error) {
	var acct v1alpha1.MeshiAccount
	at := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	if err := r.Get(ctx, at, &acct); client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("reading the account %s: %w", at, err)
	} else if err != nil {
		return true, nil // (nobody can tell)
	}
	return slices.ContainsFunc(all, func(o v1alpha1.MeshiHost) bool {
		return o.Spec.Archive == nil && v1alpha1.SameServer(h, &acct, &o)
	}), nil
}

// untouched says whether nothing was done with a server since a sync made its host object:
// nobody has it, and nothing was installed on it or given back. A hold is no such thing, but
// where it stands for one of the two. Of a decision about its disks it does not know.
func untouched(h *v1alpha1.MeshiHost) bool {
	if hold := h.Spec.Hold; hold != nil && (hold.Reason == v1alpha1.HoldInstall || hold.Reason == v1alpha1.HoldGivenBack) {
		return false
	}
	return h.Spec.ConsumerRef == nil && h.Spec.Archive == nil && len(h.Status.Installs) == 0 && h.Status.GiveBack == nil
}

// serverOf is the host of a namespace that stands for the server of a machine: by its
// provider ID, and where it has none by the name that its status has. nil where there is
// none.
func serverOf(all []v1alpha1.MeshiHost, mm *v1alpha1.MeshiMachine, ns string) *v1alpha1.MeshiHost {
	for i := range all {
		h := &all[i]
		if h.Namespace == ns && h.Spec.Archive == nil && isServer(mm, h) || mm.Spec.ProviderID == "" && isRef(mm, h) {
			return h.DeepCopy()
		}
	}
	return nil
}

// isServer says whether a machine's provider ID is that of a host's server.
func isServer(mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) bool {
	return mm.Spec.ProviderID != "" && mm.Spec.ProviderID == providerID(h)
}

// providerID is the provider ID of a host's server; "" while no sync has said of which
// provider it is.
func providerID(h *v1alpha1.MeshiHost) string {
	if h.Status.Provider.Type == "" {
		return ""
	}
	return v1alpha1.ProviderID(h.Status.Provider.Type, h.Spec.ServerID)
}

// record writes the claim to the audit log.
func (c claims) record(ctx context.Context, mm *v1alpha1.MeshiMachine, h *v1alpha1.MeshiHost) {
	c.audit.Record(ctx, audit.Event{
		Event: audit.HostClaimed, Outcome: audit.Success, Actor: audit.SystemActor(auditActor),
		Target:  &audit.Target{Kind: "MeshiHost", Namespace: h.Namespace, Name: h.Name},
		Details: map[string]string{"consumer": mm.Namespace + "/" + mm.Name},
	})
}
