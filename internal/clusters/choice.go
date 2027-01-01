// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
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
	refusedNotOwn      refusal = "whose decision erases a volume, a USB disk or a read-only disk"
	refusedTwin        refusal = "in the inventory twice"
)

// refusals is the order in which a count names them.
var refusals = []refusal{
	refusedClaimed, refusedPending, refusedHeld, refusedMaintenance, refusedBusy, refusedMissing, refusedArchived, refusedDeleted,
	refusedLocation, refusedPaused, refusedNoAccount, refusedAccount, refusedNoAddress, refusedArch, refusedNetwork, refusedProfile, refusedStorage,
	refusedNotLooked, refusedDisks, refusedElsewhere, refusedLeaves, refusedSystemDisks, refusedNotOwn, refusedTwin,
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
	// namespace is the one whose hosts clusters may take, and watched are all that
	// meshi may read; none for every one.
	namespace string
	watched   []string
	// judged is what the last looks found of the disks of hosts; nil for nothing.
	judged *judged
	now    func() time.Time
}

// judged remembers which hosts no machine takes as of what is on their disks. The cache has
// nothing of a MeshiHostDisks, as meshi never watches them: so without this every machine
// that looks for a host would ask for those of every host that its labels fit, at each of its
// looks. It holds for the host as it was then, and no longer than until the next look, as a
// decision about the disks may change nothing of the host itself.
type judged struct {
	every time.Duration
	mu    sync.Mutex
	hosts map[types.NamespacedName]verdict
}

type verdict struct {
	version string
	at      time.Time
	why     refusal
}

// of is what is remembered of a host; fits where that is nothing.
func (j *judged) of(h *v1alpha1.MeshiHost, now time.Time) refusal {
	if j == nil {
		return fits
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if v := j.hosts[client.ObjectKeyFromObject(h)]; v.version == h.ResourceVersion && now.Sub(v.at) < j.every {
		return v.why
	}
	return fits
}

// keep remembers what a look found of a host, and forgets what is too old.
func (j *judged) keep(h *v1alpha1.MeshiHost, why refusal, now time.Time) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	maps.DeleteFunc(j.hosts, func(_ types.NamespacedName, v verdict) bool { return now.Sub(v.at) >= j.every })
	if j.hosts == nil {
		j.hosts = map[types.NamespacedName]verdict{}
	}
	if why == fits {
		delete(j.hosts, client.ObjectKeyFromObject(h))
		return
	}
	j.hosts[client.ObjectKeyFromObject(h)] = verdict{version: h.ResourceVersion, at: now, why: why}
}

// cached are all hosts that meshi watches, as the cache has them. They are read only.
func (in inventory) cached(ctx context.Context) ([]v1alpha1.MeshiHost, error) {
	var all v1alpha1.MeshiHostList
	if err := in.cache.List(ctx, &all, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("listing the hosts: %w", err)
	}
	return all.Items, nil
}

// everywhere are all hosts that meshi watches, read past the cache.
func (in inventory) everywhere(ctx context.Context) ([]v1alpha1.MeshiHost, error) {
	var out []v1alpha1.MeshiHost
	watched := in.watched
	if len(watched) == 0 {
		watched = []string{metav1.NamespaceAll}
	}
	for _, ns := range watched {
		var some v1alpha1.MeshiHostList
		if err := in.live.List(ctx, &some, client.InNamespace(ns)); err != nil {
			return nil, fmt.Errorf("listing the hosts past the cache: %w", err)
		}
		out = append(out, some.Items...)
	}
	return out, nil
}

// choose finds the host that a machine takes: of the inventory's namespace, free in
// every respect that the machine's install will ask about, the first in the order of
// inOrder. It writes nothing. all are the hosts of every namespace that meshi watches,
// for the twins too. The host that it returns was read past the cache and judged once
// more: whoever claims it writes it with the resourceVersion that it has here.
func (in inventory) choose(ctx context.Context, w want, all []v1alpha1.MeshiHost) (choice, error) {
	out := choice{refused: map[refusal]int{}}
	type candidate struct {
		*v1alpha1.MeshiHost
		acct *v1alpha1.MeshiAccount
	}
	var left []candidate
	for i := range all {
		h := &all[i]
		if h.Namespace != in.namespace || !w.selector.Matches(labels.Set(h.Labels)) {
			continue
		}
		why := taken(h, w)
		var acct *v1alpha1.MeshiAccount
		if why == fits {
			var err error
			if acct, why, err = in.known(ctx, h, all); err != nil {
				return choice{}, err
			}
		}
		if why != fits {
			out.refused[why]++
			continue
		}
		left = append(left, candidate{h, acct})
	}
	slices.SortFunc(left, func(a, b candidate) int { return inOrder(a.MeshiHost, b.MeshiHost) })
	for _, h := range left {
		if why := w.installs(ctx, h.MeshiHost, h.acct); why != fits {
			out.refused[why]++
			continue
		}
		now, why, err := in.judge(ctx, client.ObjectKeyFromObject(h.MeshiHost), w, all)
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

// known says what else keeps a machine from a host, as far as the cache and the last looks
// tell, and returns the host's account where nothing does. Many hosts may have the labels
// and few be free, and each question past the cache is three requests.
func (in inventory) known(ctx context.Context, h *v1alpha1.MeshiHost, others []v1alpha1.MeshiHost) (*v1alpha1.MeshiAccount, refusal, error) {
	acct, why, err := in.account(ctx, in.cache, h, others)
	if err != nil || why != fits {
		return nil, why, err
	}
	// The cache has nothing of the disks but what the host itself says.
	switch c := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionDisksFree); {
	case c == nil, c.Status == metav1.ConditionTrue:
	case c.Reason == v1alpha1.DisksFreeNotLooked:
		return nil, refusedNotLooked, nil
	default:
		return nil, refusedDisks, nil
	}
	return acct, in.judged.of(h, in.now()), nil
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
// watches.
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
	kept, err := in.disks(ctx, key)
	if err != nil {
		return nil, fits, err
	}
	why = refusedNotLooked
	if kept != nil {
		why = ofDisks(&h, kept, in.now())
	}
	if in.judged.keep(&h, why, in.now()); why != fits {
		return &h, why, nil
	}
	return &h, w.installs(ctx, &h, acct), nil
}

// disks are what meshi keeps of a host's disks, read past the cache; nil where that is
// nothing.
func (in inventory) disks(ctx context.Context, key types.NamespacedName) (*v1alpha1.MeshiHostDisks, error) {
	var kept v1alpha1.MeshiHostDisks
	if err := in.live.Get(ctx, key, &kept); apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("reading what is on the disks of the host %s: %w", key, err)
	}
	return &kept, nil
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
		// (empty disks are free beside it, and no install goes on beside a decision that
		// does not count)
		return refusedDisks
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
	if hostdisks.ErasesOthers(survey, dec) {
		return refusedNotOwn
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
