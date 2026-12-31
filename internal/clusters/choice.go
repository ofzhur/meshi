// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// want is what a machine asks of a host.
type want struct {
	// selector is the machine's hostSelector.
	selector labels.Selector
	// location is the failure domain that Cluster API chose; "" for any.
	location string
	// installs says why the machine's system does not go on a host of an
	// account; "" where it does.
	installs func(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) refusal
}

// refusal is why a machine does not take a host, in the words of its count: "3
// claimed". People read it who may not see the inventory, so it says nothing of the
// host's own.
type refusal string

const (
	fits refusal = ""

	refusedClaimed     refusal = "claimed"
	refusedArchived    refusal = "archived"
	refusedDeleted     refusal = "being deleted"
	refusedMissing     refusal = "missing at the provider"
	refusedHeld        refusal = "held"
	refusedMaintenance refusal = "in maintenance"
	refusedPending     refusal = "pending"
	refusedBusy        refusal = "busy"
	refusedLocation    refusal = "in another location"
	refusedPaused      refusal = "of a paused account"
	refusedNoAccount   refusal = "of an account that is gone or going"
	refusedAccount     refusal = "of an account that cannot install"
	refusedNoAddress   refusal = "without an IPv4 address"
	refusedArch        refusal = "of another architecture"
	refusedNetwork     refusal = "whose address is not in the network of the machine configuration"
	refusedProfile     refusal = "that the OS profile does not fit"
	refusedStorage     refusal = "that cannot be checked without ump's storage"
	refusedNotLooked   refusal = "whose disks nobody looked at"
	refusedDisks       refusal = "whose disks are not free"
	refusedElsewhere   refusal = "not in the rescue system"
	refusedLeaves      refusal = "with something on a disk that is not erased"
	refusedSystemDisks refusal = "whose decision gives Talos several disks"
	refusedTwin        refusal = "in the inventory twice"
)

// refusals is the order in which a count names them.
var refusals = []refusal{
	refusedClaimed, refusedPending, refusedHeld, refusedMaintenance, refusedBusy, refusedMissing, refusedArchived, refusedDeleted,
	refusedLocation, refusedPaused, refusedNoAccount, refusedAccount, refusedNoAddress, refusedArch, refusedNetwork, refusedProfile, refusedStorage,
	refusedNotLooked, refusedDisks, refusedElsewhere, refusedLeaves, refusedSystemDisks, refusedTwin,
}

// choice is what choose found.
type choice struct {
	// host is the one that the machine would take, as it is past the cache; nil
	// where none fits.
	host *v1alpha1.MeshiHost
	// refused counts why the others that have the labels do not fit. Where there is a
	// host it counts only those that were looked at before it.
	refused map[refusal]int
}

// String is the choice without a host: "5 hosts have these labels: 3 claimed, 2
// pending".
func (c choice) String() string {
	total, parts := 0, []string{}
	for _, why := range refusals {
		if n := c.refused[why]; n > 0 {
			total += n
			parts = append(parts, fmt.Sprintf("%d %s", n, why))
		}
	}
	switch total {
	case 0:
		return "no host has these labels"
	case 1:
		return "1 host has these labels: " + strings.Join(parts, ", ")
	}
	return fmt.Sprintf("%d hosts have these labels: %s", total, strings.Join(parts, ", "))
}

// inventory is where the hosts are.
type inventory struct {
	// cache has the hosts and accounts of every namespace that meshi watches; live
	// reads past it.
	cache, live client.Reader
	// namespace is the one whose hosts clusters may take.
	namespace string
	now       func() time.Time
}

// choose finds the host that a machine takes: of the inventory's namespace, free in
// every respect that the machine's install will ask about, the first in the order of
// inOrder. It writes nothing. Whoever claims the host writes it with the
// resourceVersion that it has here: it was read past the cache and judged once more.
func (in inventory) choose(ctx context.Context, w want) (choice, error) {
	var all v1alpha1.MeshiHostList
	// read only: also those of other namespaces, for the twins
	if err := in.cache.List(ctx, &all, client.UnsafeDisableDeepCopy); err != nil {
		return choice{}, fmt.Errorf("listing the hosts: %w", err)
	}
	out := choice{refused: map[refusal]int{}}
	var left []*v1alpha1.MeshiHost
	for i := range all.Items {
		h := &all.Items[i]
		if h.Namespace != in.namespace || !w.selector.Matches(labels.Set(h.Labels)) {
			continue
		}
		why := taken(h, w)
		if why == fits {
			var err error
			if why, err = in.known(ctx, h, all.Items); err != nil {
				return choice{}, err
			}
		}
		if why != fits {
			out.refused[why]++
			continue
		}
		left = append(left, h)
	}
	slices.SortFunc(left, inOrder)
	for _, h := range left {
		now, why, err := in.judge(ctx, client.ObjectKeyFromObject(h), w, all.Items)
		switch {
		case err != nil:
			return choice{}, err
		case now == nil:
			// gone, or relabelled, since the cache saw it
		case why == fits:
			out.host = now
			return out, nil
		default:
			out.refused[why]++
		}
	}
	return out, nil
}

// inOrder is the order in which machines take hosts: those first whose servers wait in
// the rescue system, as they are minutes faster, then by name.
func inOrder(a, b *v1alpha1.MeshiHost) int {
	if wa, wb := v1alpha1.WaitsInRescue(a), v1alpha1.WaitsInRescue(b); wa != wb {
		if wa {
			return -1
		}
		return 1
	}
	return cmp.Compare(a.Name, b.Name)
}

// taken says what of the host alone keeps a machine from it.
func taken(h *v1alpha1.MeshiHost, w want) refusal {
	switch phase := v1alpha1.ComputePhase(h); {
	case h.Spec.ConsumerRef != nil:
		return refusedClaimed
	case h.DeletionTimestamp != nil:
		return refusedDeleted
	case h.Spec.Archive != nil:
		return refusedArchived
	case v1alpha1.IsHeld(h):
		return refusedHeld
	case phase == v1alpha1.HostMissing:
		return refusedMissing
	case phase == v1alpha1.HostMaintenance:
		return refusedMaintenance
	case v1alpha1.OperationActive(h):
		return refusedBusy
	case phase != v1alpha1.HostAvailable, h.Status.Phase != v1alpha1.HostAvailable:
		// (the controller may not have written a phase that the spec has by now, and one
		// that it wrote knows more than the spec)
		return refusedPending
	case w.location != "" && h.Labels[v1alpha1.LabelLocation] != w.location:
		return refusedLocation
	}
	return fits
}

// known says what else keeps a machine from a host, as far as the cache tells. Many hosts
// may have the labels and few be free, and each question past the cache is three requests.
func (in inventory) known(ctx context.Context, h *v1alpha1.MeshiHost, others []v1alpha1.MeshiHost) (refusal, error) {
	_, why, err := in.account(ctx, in.cache, h, others)
	if err != nil || why != fits {
		return why, err
	}
	// The cache has nothing of the disks but what the host itself says.
	switch c := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionDisksFree); {
	case c == nil, c.Status == metav1.ConditionTrue:
		return fits, nil
	case c.Reason == v1alpha1.DisksFreeNotLooked:
		return refusedNotLooked, nil
	}
	return refusedDisks, nil
}

// account reads the account of a host with r, and says what of it keeps a machine from the
// host, or that another host stands for the same server.
func (in inventory) account(ctx context.Context, r client.Reader, h *v1alpha1.MeshiHost, others []v1alpha1.MeshiHost) (*v1alpha1.MeshiAccount, refusal, error) {
	var acct v1alpha1.MeshiAccount
	at := types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}
	if err := r.Get(ctx, at, &acct); err != nil && !apierrors.IsNotFound(err) {
		return nil, fits, fmt.Errorf("reading the account %s: %w", at, err)
	} else if err != nil || acct.DeletionTimestamp != nil {
		return nil, refusedNoAccount, nil
	}
	if why := ofAccount(h, &acct); why != fits {
		return nil, why, nil
	}
	for i := range others {
		// (an archived host is a record: nobody can claim it, or install its server)
		if other := &others[i]; other.Spec.Archive == nil && v1alpha1.SameServer(h, &acct, other) {
			return nil, refusedTwin, nil
		}
	}
	return &acct, fits, nil
}

// judge reads a host past the cache and says why a machine does not take it. The host is
// nil where it is gone, or has not the labels any more. others are all hosts that meshi
// knows.
func (in inventory) judge(ctx context.Context, key types.NamespacedName, w want, others []v1alpha1.MeshiHost) (*v1alpha1.MeshiHost, refusal, error) {
	var h v1alpha1.MeshiHost
	if err := in.live.Get(ctx, key, &h); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fits, nil
		}
		return nil, fits, fmt.Errorf("reading the host %s: %w", key, err)
	}
	if !w.selector.Matches(labels.Set(h.Labels)) {
		return nil, fits, nil
	}
	if why := taken(&h, w); why != fits {
		return &h, why, nil
	}

	acct, why, err := in.account(ctx, in.live, &h, others)
	if err != nil {
		return nil, fits, err
	} else if why != fits {
		return &h, why, nil
	}
	var kept v1alpha1.MeshiHostDisks
	if err := in.live.Get(ctx, key, &kept); err != nil && !apierrors.IsNotFound(err) {
		return nil, fits, fmt.Errorf("reading what is on the disks of the host %s: %w", key, err)
	} else if err != nil {
		return &h, refusedNotLooked, nil
	}
	if why := ofDisks(&h, &kept, in.now()); why != fits {
		return &h, why, nil
	}
	return &h, w.installs(ctx, &h, acct), nil
}

// ofAccount says what of its account keeps a machine from a host.
func ofAccount(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) refusal {
	switch {
	case acct.Spec.Paused:
		return refusedPaused
	case !slices.Contains(acct.Status.Capabilities, v1alpha1.CapabilityRescue), !slices.Contains(acct.Status.Capabilities, v1alpha1.CapabilityPower):
		return refusedAccount
	case h.Status.Addresses.IPv4 == "":
		return refusedNoAddress
	case v1alpha1.InstallProblem(h, acct) != "":
		return refusedAccount
	}
	return fits
}

// ofDisks says what on its disks keeps a machine from a host. DisksFree alone does not
// say enough: the disks may be free without anybody having looked at them, by a rule that
// holds in the rescue system only, or with data on a disk that no install erases.
func ofDisks(h *v1alpha1.MeshiHost, kept *v1alpha1.MeshiHostDisks, now time.Time) refusal {
	survey, ok := hostdisks.Decode(kept.Status.Survey)
	if !ok || hostdisks.StaleLook(h, kept) {
		return refusedNotLooked
	}
	if hostdisks.Free(h, kept, now).Status != metav1.ConditionTrue {
		return refusedDisks
	}
	stored := kept.Spec.Decision
	if hostdisks.Void(h, stored) {
		stored = nil
	}
	if hostdisks.Elsewhere(h, stored) {
		return refusedElsewhere
	}
	var dec *disks.Decision // none for disks that look empty
	if stored != nil {
		var err error
		if dec, err = hostdisks.ReadDecision(stored); err != nil {
			return refusedDisks
		}
		if dec.Way == disks.WayDisks && systemDisks(dec) > 1 {
			return refusedSystemDisks
		}
	}
	if hostdisks.LeavesData(survey, dec) {
		return refusedLeaves
	}
	return fits
}

// systemDisks is how many disks a decision gives the new system.
func systemDisks(d *disks.Decision) int {
	n := 0
	for _, w := range d.Write {
		if w.Use == disks.UseSystem {
			n++
		}
	}
	return n
}
