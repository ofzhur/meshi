// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// This file holds which server of an account may be new (docs/design.md, "New
// servers"): one that an account did not have in any listing since meshi was to
// take its new ones (rescue.newServers). The syncs keep the list of the servers
// that the account ever had (status.acquisition.known), and mark the hosts of the
// others (status.acquisition.arrival). That a server is new it has to prove itself:
// new_servers.go.
//
// A wrong "new" may restart a server that somebody uses, and a wrong "was there
// before" costs a click. So everything here that is not certain says the latter.
//
// Another process may write the list as well, before this one has noticed that it
// leads no more. A sync writes only over the list that it read, and only for an account
// that still has the settings and the credentials it was listed with; else it has no
// say, and writes nothing (errListMoved).

// newcomers is what this meshi has seen itself of the servers that came to its
// accounts, in memory. The list in an account's status says which numbers it knows,
// but not that this still means anything: a database that was put back, or copied,
// and a cluster that was restored know nothing of the servers that came since then,
// and somebody may use those. So a server is new only where this meshi listed its
// account without it and then saw it come, and only for as long as it runs.
type newcomers struct {
	mu       sync.Mutex
	accounts map[types.NamespacedName]*listedAccount
	hosts    map[types.NamespacedName]*newcomer
}

// listedAccount is what it has seen of an account.
type listedAccount struct {
	uid         types.UID
	credentials string
	// listed is when its last complete listing began.
	listed time.Time
}

// newcomer is a server that came.
type newcomer struct {
	account types.NamespacedName
	// uid is that of its host, once it has one.
	uid types.UID
	// without is when the last listing began that did not have the server, and came
	// when that one did that had it first.
	without, came time.Time
	// hostKeys and survey are what proved it: the fingerprints of the host keys of
	// its system, and the hash of what was on its disks. Empty before that.
	hostKeys []string
	survey   string
	// logins stands for the logins that its log has, all of them meshi's own
	// (inspect.Age.Others).
	logins string
	// decided says that this meshi wrote the decision of the account's rule.
	decided bool
	// asked is the ID of the move that this meshi asked for.
	asked string
	// silent is since when it answers nothing to a move that has its turn.
	silent time.Time
}

// newHolds is how long after it came a server may be new. One that nobody could take
// for a day is somebody's by then.
const newHolds = 24 * time.Hour

// account is the note of an account as it is listed with these credentials; one of
// another account of its name, or with other credentials, says nothing.
func (c *newcomers) account(acct *v1alpha1.MeshiAccount, credentials string) *listedAccount {
	key := client.ObjectKeyFromObject(acct)
	n := c.accounts[key]
	if n == nil || n.uid != acct.UID || n.credentials != credentials {
		c.forgetHosts(key)
		n = &listedAccount{uid: acct.UID, credentials: credentials}
		if c.accounts == nil {
			c.accounts = map[types.NamespacedName]*listedAccount{}
		}
		c.accounts[key] = n
	}
	return n
}

// listedBefore is when the last complete listing of an account began that this meshi
// has seen; zero without one.
func (c *newcomers) listedBefore(acct *v1alpha1.MeshiAccount, credentials string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.account(acct, credentials).listed
}

// lists notes a complete listing that began at from.
func (c *newcomers) lists(acct *v1alpha1.MeshiAccount, credentials string, from time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.account(acct, credentials).listed = from
}

// comes notes a server that a listing which began at came had first.
func (c *newcomers) comes(host, account types.NamespacedName, without, came time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hosts == nil {
		c.hosts = map[types.NamespacedName]*newcomer{}
	}
	c.hosts[host] = &newcomer{account: account, without: without, came: came}
}

// of is the note of a host; ok is false where this meshi did not see its server
// come, or that was another host's of its name.
func (c *newcomers) of(h *v1alpha1.MeshiHost) (n newcomer, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch n := c.hosts[client.ObjectKeyFromObject(h)]; {
	case n == nil, h.UID == "", n.uid != "" && n.uid != h.UID:
		return newcomer{}, false
	case n.uid == "":
		n.uid = h.UID
		return *n, true
	default:
		return *n, true
	}
}

// change changes the note of a host, where there is one.
func (c *newcomers) change(key types.NamespacedName, change func(*newcomer)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.hosts[key]; n != nil {
		change(n)
	}
}

// otherLogins says whether the log of a new server's system has a login that is none of
// meshi's own, and notes those that are.
func (r *HostReconciler) otherLogins(h *v1alpha1.MeshiHost, a *inspect.Age) (others bool, logins string) {
	key, waits := client.ObjectKeyFromObject(h), h.Status.Waiting != nil
	if waits {
		logins = r.Options.returns.ownLogins(h)
	} else if n, seen := r.Options.newcomers.of(h); seen {
		logins = n.logins
	}
	if others, logins = a.Others(logins); others {
		return true, logins
	}
	if waits {
		r.Options.returns.loggedIn(key, logins)
	} else {
		r.Options.newcomers.change(key, func(n *newcomer) { n.logins = logins })
	}
	return false, logins
}

// drop ends the note of a host.
func (c *newcomers) drop(key types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.hosts, key)
}

// forget ends the notes of an account and of its hosts: meshi has to list it anew
// before a server that comes is new.
func (c *newcomers) forget(account types.NamespacedName) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.accounts, account)
	c.forgetHosts(account)
}

func (c *newcomers) forgetHosts(account types.NamespacedName) {
	maps.DeleteFunc(c.hosts, func(_ types.NamespacedName, n *newcomer) bool { return n.account == account })
}

// takesNew says whether an account has meshi take its new servers now.
func takesNew(acct *v1alpha1.MeshiAccount) bool {
	return accountForbids(acct) == "" && v1alpha1.AsksForNewServers(acct)
}

// Why a server that came is none of the new ones, after "a new server that meshi
// left to a person: ".
const (
	leftOpenList = "it came before meshi had seen the same list of the account's servers for 10 minutes"
	leftPartial  = "the ISP's list of the servers was not complete as it came"
	leftUnlisted = "meshi had not listed the account since it started, or since the account was changed or paused, as it came"
	leftLongAgo  = "meshi had not listed the account for more than 7 days as it came"
	leftClock    = "the clock was set back since meshi listed the account without it"
	leftNumber   = "its number is longer than meshi keeps in the list of the account's servers"
	leftTwin     = "another account of this meshi has the same server"
	leftHost     = "it had a host already as it came"
	leftAnew     = "meshi started anew, or the account was changed, since it came"
)

// What the database may have lost with its last changes, after lostText.
const (
	lostNewMove = ", and with them perhaps that meshi had begun to move this server: look which system it runs"
	lostSetting = ", and with them perhaps that meshi was not to move the account's new servers any more"
	// (after "meshi moves no new server there by itself")
	lostTaking = ", and with them perhaps that it was not to do so any more; it does so again 24 hours after that"
)

// leftAnew says why a new server is left to a person that this meshi did not see come.
// Its host does not say everything where the database has lost its last changes since:
// meshi may have shut the server down, or started it into the rescue system.
func (o Options) leftAnew(h *v1alpha1.MeshiHost, now time.Time) string {
	if first := h.Status.FirstSeen; first != nil {
		if at, lost := o.lostChanges(first.Time); lost {
			return lostText(at, now) + lostNewMove
		}
	}
	return leftAnew
}

// lostTakes says whether an account may have had a person's word against its new servers
// that the database has lost, and when that was: the account was there before, and it is
// less than v1alpha1.ReturnsWithin ago, for as long as nothing is moved back either
// (longAgo). Whoever said so may not have seen yet that it is gone, and what a server
// proves says nothing of it.
func (o Options) lostTakes(acct *v1alpha1.MeshiAccount, now time.Time) (at time.Time, lost bool) {
	if _, lost = o.lostChanges(acct.CreationTimestamp.Time); !lost {
		return time.Time{}, false
	}
	return o.lostChanges(now.Add(-v1alpha1.ReturnsWithin))
}

// lostSync says whether no sync of an account went through since the database lost its
// last changes, and when that was: a server that it does not know may have come before
// that, and meshi moved it.
func (o Options) lostSync(acct *v1alpha1.MeshiAccount) (at time.Time, lost bool) {
	if at, lost = o.lostChanges(acct.CreationTimestamp.Time); lost && acct.Status.LastSyncTime != nil {
		return o.lostChanges(acct.Status.LastSyncTime.Time)
	}
	return at, lost
}

func leftAtOnce(n int) string {
	return fmt.Sprintf("%d servers came at once that meshi did not know, more than %d", n, v1alpha1.MaxNewServers)
}

// fullText is why an account has no new servers any more.
var fullText = fmt.Sprintf("the account had more than %d servers, which is as many as meshi keeps in its list: it cannot tell a new one any more", v1alpha1.MaxKnownServers)

// arrivals says of the servers of a listing which of them are new.
type arrivals struct {
	// notes is nil for an account that does not have meshi take new ones: lost is then
	// why a server is left to a person that no listing had until now.
	notes *newcomers
	lost  string
	// fresh are the numbers of those that may be; left says why another one that
	// came is not.
	fresh map[string]bool
	left  map[string]string
}

// syncKnown brings the list of an account's servers in line with a listing that
// began at listedAt, before any host hears of it: were the numbers written after
// the hosts, a meshi that stops in between would take a server for new again that
// somebody removed since. It returns what the listing makes of its servers. The list of
// an account that does not have meshi take new ones goes, and what it returns for one is
// nil, but for the first sync after the database lost its last changes: the setting may
// have been on in those, or after them.
func (r *AccountReconciler) syncKnown(ctx context.Context, acct *v1alpha1.MeshiAccount, credentials string, machines []provider.Machine, listedAt time.Time, complete bool) (*arrivals, error) {
	key, notes := client.ObjectKeyFromObject(acct), r.Options.newcomers
	if !takesNew(acct) {
		notes.forget(key)
		var left *arrivals
		if at, moved := r.Options.lostSync(acct); moved {
			left = &arrivals{lost: lostText(at, r.now()) + lostNewMove}
		}
		if v1alpha1.KnownOf(acct) == nil {
			return left, nil
		}
		return left, r.patchAccount(ctx, acct, func(a *v1alpha1.MeshiAccount) {
			// (somebody may have turned the setting on since this sync read the account)
			if a.Status.Acquisition != nil && !takesNew(a) {
				a.Status.Acquisition.Known = nil
			}
		})
	}
	// Past the cache: a server that the list had once is never new again.
	var now v1alpha1.MeshiAccount
	switch err := r.APIReader.Get(ctx, key, &now); {
	case apierrors.IsNotFound(err), err == nil && now.UID != acct.UID:
		return nil, errAccountGone
	case err != nil:
		return nil, fmt.Errorf("reading meshiaccount %s: %w", key, err)
	case !takesNew(&now):
		return nil, errListMoved
	}
	was := v1alpha1.KnownOf(&now)
	// all of them: the same account of an ISP can be there twice
	var hosts v1alpha1.MeshiHostList
	if err := r.List(ctx, &hosts, client.UnsafeDisableDeepCopy); err != nil {
		return nil, fmt.Errorf("listing the meshihosts: %w", err)
	}
	next, begins := &v1alpha1.KnownServers{Secret: credentials}, was == nil || was.Secret != credentials
	if was != nil && begins {
		// The list of other credentials goes: these have to be the account's own now,
		// and not what a process listed with that was away.
		if err := r.stillWith(ctx, &now, credentials); err != nil {
			return nil, err
		}
	}
	if begins {
		notes.forget(key)
	} else {
		next = was.DeepCopy()
	}
	before := notes.listedBefore(acct, credentials)

	known, listed := map[string]bool{}, map[string]bool{}
	for _, id := range next.IDs {
		known[id] = true
	}
	own, twins := map[string]bool{}, map[string]bool{}
	for i := range hosts.Items {
		switch h := &hosts.Items[i]; {
		case h.Namespace == acct.Namespace && h.Spec.AccountRef.Name == acct.Name && !ofFormerAccount(h, acct):
			own[h.Spec.ServerID] = true
		case sameISP(h, acct):
			twins[h.Spec.ServerID] = true
		}
	}
	var came []string
	for _, m := range machines {
		if !listed[m.ID] && !known[m.ID] {
			came = append(came, m.ID)
		}
		listed[m.ID] = true
	}

	a := &arrivals{notes: notes, fresh: map[string]bool{}, left: map[string]string{}}
	lostAt, moved := r.Options.lostSync(&now)
	lost := lostText(lostAt, r.now()) + lostNewMove
	if !moved {
		if lostAt, lostNow := r.Options.lostTakes(&now, listedAt); lostNow {
			lost = lostText(lostAt, r.now()) + lostSetting
		} else {
			lost = ""
		}
	}
	all := maps.Clone(known)
	maps.Copy(all, listed)
	maps.Copy(all, own)
	for _, id := range came {
		if why := nonEmpty(lost, notFresh(now.Status.LastSyncTime, next, before, listedAt, complete, len(came), len(all))); why != "" {
			if !begins || moved { // (else it is one of all those that the new list begins with)
				a.left[id] = why
			}
			continue
		}
		switch {
		case len(id) > v1alpha1.MaxKnownID:
			a.left[id] = leftNumber
		case own[id]:
			a.left[id] = leftHost
		case twins[id]:
			a.left[id] = leftTwin
		default:
			a.fresh[id] = true
		}
	}
	for id := range listed {
		// one whose host could not be written by the sync that saw it come, or was lost
		switch key := (types.NamespacedName{Namespace: acct.Namespace, Name: v1alpha1.HostName(acct.Name, id)}); {
		case !known[id]:
		case notes.waits(key):
			a.fresh[id] = true
		case moved:
			a.left[id] = lost
		}
	}

	next.IDs = keptIDs(next.IDs, all)
	next.Message = ""
	if len(all) > v1alpha1.MaxKnownServers {
		next.Message = fullText
	}
	if next.ClosedAt == nil {
		closes(next, listed, listedAt, complete)
	}
	if at, yes := r.Options.lostTakes(&now, listedAt); yes && next.Message == "" && next.ClosedAt != nil {
		next.Message = lostText(at, r.now()) + lostTaking
	}
	if !reflect.DeepEqual(was, next) {
		if acct.ResourceVersion != now.ResourceVersion {
			now.DeepCopyInto(acct)
		}
		if err := r.writeKnown(ctx, acct, was, next); err != nil {
			return nil, err
		}
	}
	for _, id := range came {
		if a.fresh[id] {
			notes.comes(types.NamespacedName{Namespace: acct.Namespace, Name: v1alpha1.HostName(acct.Name, id)}, key, before, listedAt)
		}
	}
	if complete {
		notes.lists(acct, credentials, listedAt)
	}
	return a, nil
}

// waits says whether a server was seen to come whose host does not say so yet.
func (c *newcomers) waits(host types.NamespacedName) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hosts[host] != nil
}

// notFresh says why no server that a listing has and the list lacks is new; ""
// where each of them may be. n is how many there are, and all how many servers the
// account had with them. before is when this meshi's listing before that one began,
// and last when the account's last sync went through.
func notFresh(last *metav1.Time, known *v1alpha1.KnownServers, before, listedAt time.Time, complete bool, n, all int) string {
	switch {
	case known.ClosedAt == nil:
		return leftOpenList
	case all > v1alpha1.MaxKnownServers:
		return fullText
	case !complete:
		return leftPartial
	case n > v1alpha1.MaxNewServers:
		return leftAtOnce(n)
	case before.IsZero():
		return leftUnlisted
	case listedAt.Before(before), listedAt.Before(known.ClosedAt.Time):
		return leftClock
	case listedAt.Sub(before) > v1alpha1.KnownHolds, last == nil, listedAt.Sub(last.Time) > v1alpha1.KnownHolds:
		return leftLongAgo
	}
	return ""
}

// keptIDs are the numbers that the list keeps: those that it had, and of the others
// as many as there is room for. One that has no room leaves the account without new
// servers (MaxKnownServers), so that nothing is lost with it.
func keptIDs(had []string, all map[string]bool) []string {
	out := slices.Clone(had)
	for _, id := range slices.Sorted(maps.Keys(all)) {
		if len(out) < v1alpha1.MaxKnownServers && len(id) <= v1alpha1.MaxKnownID && !slices.Contains(had, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// closes has a listing count for the list that is open: the second one in a row with
// the same servers closes it, where the first began at least
// v1alpha1.KnownClosesAfter before. One that is not complete, or has no server at
// all, begins the row anew: an ISP's API that answers for no account does so twice.
func closes(known *v1alpha1.KnownServers, listed map[string]bool, listedAt time.Time, complete bool) {
	if !complete || len(listed) == 0 {
		known.Listing, known.SeenAt = "", nil
		return
	}
	sum := sha256.Sum256([]byte(strings.Join(slices.Sorted(maps.Keys(listed)), "\n")))
	hash := hex.EncodeToString(sum[:16])
	switch seen := known.SeenAt; {
	case known.Listing != hash || seen == nil || listedAt.Before(seen.Time):
		known.Listing, known.SeenAt = hash, ptrTime(listedAt.Truncate(time.Second))
	case listedAt.Sub(seen.Time) >= v1alpha1.KnownClosesAfter:
		known.Listing, known.SeenAt, known.ClosedAt = "", nil, ptrTime(listedAt.Truncate(time.Second))
	}
}

// errListMoved ends a sync that has no say about an account's servers any more: another
// process wrote their list since, or somebody changed the account. The next one lists
// them anew.
var errListMoved = errors.New("the account, or the list of its servers, was changed during the sync")

// stillWith is errListMoved where an account does not have the credentials any more that
// a sync listed it with.
func (r *AccountReconciler) stillWith(ctx context.Context, acct *v1alpha1.MeshiAccount, credentials string) error {
	var secret corev1.Secret
	key := types.NamespacedName{Namespace: acct.Namespace, Name: acct.Spec.CredentialsRef.Name}
	switch err := r.APIReader.Get(ctx, key, &secret); {
	case apierrors.IsNotFound(err), err == nil && ispclient.CredentialsOf(&secret) != credentials:
		return errListMoved
	case err != nil:
		return fmt.Errorf("reading secret %s: %w", key, err)
	}
	return nil
}

// notFirst says whether another process may have made a host of h's server before this
// one, which somebody has removed since: one has ended a sync of the account since the
// listing began that this sync goes by, also where it failed at some other host; or a
// sync has gone through since this meshi saw the server come, and none of its own does
// before the server has its host.
func (r *AccountReconciler) notFirst(ctx context.Context, acct *v1alpha1.MeshiAccount, h *v1alpha1.MeshiHost, listedAt time.Time) (bool, error) {
	var now v1alpha1.MeshiAccount
	key := client.ObjectKeyFromObject(acct)
	if err := r.APIReader.Get(ctx, key, &now); err != nil {
		return false, fmt.Errorf("reading meshiaccount %s: %w", key, err)
	}
	n, _ := r.Options.newcomers.of(h)
	ended, through := now.Status.LastSyncAttempt, now.Status.LastSyncTime
	return ended != nil && ended.After(listedAt) || through != nil && through.After(n.came), nil
}

// writeKnown writes the list over the one that it was made from. A CRD older than meshi
// would drop it without a word, and every server would be one that the account did not
// have.
func (r *AccountReconciler) writeKnown(ctx context.Context, acct *v1alpha1.MeshiAccount, was, known *v1alpha1.KnownServers) error {
	uid, same, moved := acct.UID, true, false
	err := patchStatus(ctx, strictly(r.patcher()), acct, func(a *v1alpha1.MeshiAccount) {
		if same = a.UID == uid; !same {
			return
		}
		if moved = !apiequality.Semantic.DeepEqual(v1alpha1.KnownOf(a), was); moved {
			return
		}
		if a.Status.Acquisition == nil {
			a.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{}
		}
		a.Status.Acquisition.Known = known.DeepCopy()
	})
	switch {
	case unknownField(err):
		return fmt.Errorf("%w (%w)", errKnownUnknown, err)
	case err != nil && r.gone(ctx, acct), err == nil && !same:
		return errAccountGone
	case err == nil && moved:
		return errListMoved
	}
	return err
}

// errKnownUnknown ends a sync that cannot keep the list of the account's servers.
var errKnownUnknown = errors.New("the MeshiAccount CRD in the cluster (meshiaccounts." + v1alpha1.GroupVersion.Group + ") is older than meshi and does not know status.acquisition.known, " +
	"so meshi could not tell the account's new servers from those that were there before; upgrade meshi's CRDs (docs/install.md), or turn rescue.newServers off, then try again")

// sameISP says whether a host of another account may have a server of acct's ISP: its
// account's type is the same, or nobody knows it.
func sameISP(h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) bool {
	t := h.Status.Provider.Type
	return t == "" || t == acct.Spec.Type
}

// mayBeNew says whether the listing has a host's server as one that may be new.
func (a *arrivals) mayBeNew(h *v1alpha1.MeshiHost) bool { return a != nil && a.fresh[h.Spec.ServerID] }

// tooLate has it be one that this meshi did not see come (notFirst).
func (a *arrivals) tooLate(h *v1alpha1.MeshiHost) {
	delete(a.fresh, h.Spec.ServerID)
	a.left[h.Spec.ServerID] = leftAnew
}

// mark writes on a host what the listing made of its server, where nothing says so
// yet: every host of an account that has meshi take new ones is new, or was there
// before. first says that no listing had the server until now. It comes before
// syncAcquired. For an account that does not have meshi take new ones it marks nothing,
// but for a server that meshi may have begun to move in the changes that the database
// lost: one that was new before (lostNew), and one that no listing had (lostSync).
//
// A new one that another meshi saw come is left to a person, but not while it moves:
// the guard of that move ends it (ownGuard), unless the server was asked to shut down
// already. Then nobody has used it since it proved that it is new, and it is moved to
// where it is ready, and not started again.
func (a *arrivals) mark(h *v1alpha1.MeshiHost, first bool, opts Options, now time.Time) {
	if opts.lostNew(h) {
		leaveNew(h, opts.leftAnew(h, now), now)
	}
	switch {
	case a == nil:
		return
	case a.notes == nil:
		if first {
			leaveTo(h, a.lost, now)
		}
		return
	}
	_, seen := a.notes.of(h)
	switch id := h.Spec.ServerID; {
	case v1alpha1.CameNew(h):
		if !seen && h.Status.Waiting == nil && !(v1alpha1.StepsActive(h) && v1alpha1.TakesNew(h)) {
			leaveNew(h, opts.leftAnew(h, now), now)
		}
	case h.Status.Acquisition != nil && h.Status.Acquisition.Arrival != "":
	case first && seen && a.fresh[id]:
		acquisitionRecord(h).Arrival = v1alpha1.ArrivalNew
		noteNew(h, newCameText, now)
	case first && a.left[id] != "":
		leaveTo(h, a.left[id], now)
	default:
		acquisitionRecord(h).Arrival = v1alpha1.ArrivalBefore
	}
}
