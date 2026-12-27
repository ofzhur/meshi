// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package controller holds meshi's reconcilers: the sync worker
// (AccountReconciler), which lists each MeshiAccount's servers through ump
// and keeps a MeshiHost per server, and the host controller
// (HostReconciler), which runs the operations asked of hosts (refresh,
// inspect, acquire, acquire-rescue, accept, power, reverse DNS, install)
// and records their outcome. Both run in the leader only, and so does the
// loop that looks at the servers which wait in the rescue system
// (waitingLoop).
//
// The two write different fields of a host's status, each with a merge
// patch of only what it changed, locked to the resourceVersion it read
// and retried on a conflict, so neither undoes the other's writes.
package controller

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// The RBAC the controllers need (config/rbac, via make generate).
//
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts/finalizers,verbs=update
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihosts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihosts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihosts/finalizers,verbs=update
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihostdisks,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihostdisks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiosprofiles,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiosprofiles/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Defaults of Options.
const (
	DefaultSyncInterval            = 15 * time.Minute
	DefaultMaxConcurrentOperations = 4
	DefaultMaxConcurrentSyncs      = 2

	DefaultMaxAutomaticOperationsPerAccount = 2

	// DefaultRescueVersion is the version of ump's rescue image an install
	// loads when Options.RescueVersion names none: the first published one
	// whose installer runs detached (its manifest lists install-run).
	DefaultRescueVersion = "2026.12.16"
)

const (
	// MinSyncInterval is the shortest sync interval the sync worker
	// keeps, whatever an account says (the API takes no less either).
	MinSyncInterval = time.Minute
	// RateLimitDelay is how long the sync worker waits after a provider
	// refused a listing for its rate limit, and a refresh waits likewise.
	RateLimitDelay = 5 * time.Minute
	// OperationTimeout is how long a power operation may run (the limit
	// of its one step in the action table): a power operation recorded
	// as Running for longer is a record a meshi that stopped left.
	OperationTimeout = 10 * time.Minute
	// CleanupTimeout is how long the cleanup of an operation of several
	// steps may take, from its start: a cleanup step that fails runs
	// again after CleanupRetry until then. StartTimeout is longer.
	CleanupTimeout = 30 * time.Minute
	// StartTimeout is how long it may take where the operation switched the
	// server off and has not started it again: the provider may refuse requests
	// for its rate limit for hours, and nobody else knows that the server is to
	// run. Such a cleanup has CleanupTimeout at least from when meshi goes on
	// with it after it was stopped.
	StartTimeout = 6 * time.Hour
	// CleanupRetry is how long after a cleanup step failed it runs again; after
	// CleanupTimeout, RateLimitDelay is.
	CleanupRetry = time.Minute
	// MaxHardware is the most, in bytes of JSON, of what a login says of a
	// server's hardware that a host keeps: the server writes it, and one
	// whose answer does not fit in a Kubernetes object would never have
	// its operation recorded as ended.
	MaxHardware = 256 << 10
	// MaxCheckpoint is the largest checkpoint, in bytes, an operation of
	// several steps keeps (status.lastOperation.checkpoint).
	MaxCheckpoint = 64 << 10
	// stepRequeue is how soon a reconcile comes back to an operation of
	// several steps after a step ended: status writes start none.
	stepRequeue = time.Second
	// maxProgress is the longest progress line, in bytes.
	maxProgress = 1024
	// inspectSecretsAllowance is how much longer than its step's limit the
	// context of an inspection or an acquisition lasts, for reading the
	// account's Secrets before it and writing what its look at the disks
	// found after it: its own limit (inspect.Timeout, AcquireTimeout) ends
	// it first, with its own message.
	inspectSecretsAllowance = 15 * time.Second
	// storeAllowance is how much of a step's time is left for writing what
	// its look at the disks found.
	storeAllowance = 5 * time.Second
	// PausedRequeue is how often an operation of a paused account's host
	// checks whether the account was resumed.
	PausedRequeue = time.Minute
	// InspectionRetry is how long after a failed inspection the sync
	// worker asks for no automatic one.
	InspectionRetry = time.Hour
	// AcquisitionRetry is how long after a failed acquisition meshi asks
	// for another by itself (from status.acquisition.failedAt).
	AcquisitionRetry = time.Hour
	// failureBackoffBase is the first wait after a failed sync; it
	// doubles with every further failure, up to the sync interval.
	failureBackoffBase = 10 * time.Second
)

// RequestedBy is who the operations the controllers ask for are
// requested by.
const RequestedBy = v1alpha1.RequestedByMeshi

// auditActor is the host controller's name in the audit log
// (meshi:host-controller).
const auditActor = "host-controller"

// maxAuditMessage is how many characters of an operation's message its
// audit event keeps.
const maxAuditMessage = 256

// msgWithdrawn is the message of an operation whose request was removed
// before it ran.
const msgWithdrawn = "cancelled: the request was removed before the operation ran"

// IndexHostAccount is the field index of MeshiHosts by their account's
// name (spec.accountRef.name) that the sync worker registers in the
// manager's cache; other readers of the cache may list with it
// (client.MatchingFields{IndexHostAccount: name}).
const IndexHostAccount = "spec.accountRef.name"

// Clock tells the time.
type Clock interface {
	Now() time.Time
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// Options configure the reconcilers.
type Options struct {
	// DefaultSyncInterval is the sync interval of accounts that set none;
	// DefaultSyncInterval when 0.
	DefaultSyncInterval time.Duration
	// MaxConcurrentOperations is how many host operation steps run at
	// once (the host controller's workers): an operation of one step is
	// one step, and any number of operations of several steps may be
	// under way between their steps. DefaultMaxConcurrentOperations when
	// 0.
	MaxConcurrentOperations int
	// MaxConcurrentSyncs is how many accounts sync at once;
	// DefaultMaxConcurrentSyncs when 0.
	MaxConcurrentSyncs int
	// MaxAutomaticOperationsPerAccount is how many hosts of an account may
	// have an operation of meshi's queue (its own acquisitions) requested
	// or under way at once; DefaultMaxAutomaticOperationsPerAccount when
	// 0. All accounts together have one fewer than
	// MaxConcurrentOperations, so that a person's request finds a worker,
	// but at least one.
	MaxAutomaticOperationsPerAccount int
	// Cache builds the accounts' ump providers; nil: one reading Secrets
	// through the manager's API reader. The sync worker and the host
	// controller should share it (Setup does).
	Cache *ispclient.Cache
	// Clock tells the time; nil: the system's.
	Clock Clock
	// Inspect runs an SSH inspection; nil: inspect.Run.
	Inspect func(ctx context.Context, t inspect.Target) (*inspect.Result, error)
	// Dial opens the connections of the host controller to the servers,
	// all of them SSH: inspections, acquisitions, the way into a rescue
	// system and back; nil: a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Audit records the operations that end in the audit log (the
	// events operation.succeeded, operation.failed and
	// operation.cancelled), and the keys that a sync registers at an ISP
	// (account.key.registered); nil records nothing.
	Audit audit.Recorder
	// Profiles reads ump's storage for the checks of the OS profiles and
	// the installs; nil: a cache on ump's own storage.
	Profiles *osprofile.Cache
	// RescueVersion is the version of ump's rescue image an install loads
	// (--ump-rescue-version); DefaultRescueVersion when empty.
	RescueVersion string
	// Lead is what this meshi knows of its lead, where several of them use one
	// database; nil: nobody else could have written what is in the status of
	// the hosts, and nothing of it can be lost.
	Lead Lead

	// loads lets one install at a time load ump's rescue image; nil: a new
	// one.
	loads *loadSlot
	// cleanups says since when this meshi runs a host's cleanup; nil: a new
	// one.
	cleanups *cleanupRuns
	// asides are the operations this meshi leaves to another one; nil: a new
	// one.
	asides *asides
	// queue admits the acquisitions meshi asks for by itself; nil: a new
	// one. The account's and the host's reconciler must share it (Setup
	// has them do so).
	queue *acquisitionQueue
	// moves has the acquire-rescues of an account start one after the other;
	// nil: a new one.
	moves *moveQueue
	// returns is what this meshi has seen of the servers that it may move back
	// by itself; nil: a new one. The account's and the host's reconciler must
	// share it.
	returns *returnNotes
	// newcomers is what this meshi has seen of the servers that came to its accounts;
	// nil: a new one. The account's and the host's reconciler must share it.
	newcomers *newcomers
}

// withDefaults fills in what is unset; the Cache from mgr when nil.
func (o Options) withDefaults(mgr ctrl.Manager) Options {
	if o.DefaultSyncInterval <= 0 {
		o.DefaultSyncInterval = DefaultSyncInterval
	}
	if o.MaxConcurrentOperations <= 0 {
		o.MaxConcurrentOperations = DefaultMaxConcurrentOperations
	}
	if o.MaxConcurrentSyncs <= 0 {
		o.MaxConcurrentSyncs = DefaultMaxConcurrentSyncs
	}
	if o.MaxAutomaticOperationsPerAccount <= 0 {
		o.MaxAutomaticOperationsPerAccount = DefaultMaxAutomaticOperationsPerAccount
	}
	if o.Clock == nil {
		o.Clock = systemClock{}
	}
	if o.Inspect == nil {
		o.Inspect = inspect.Run
	}
	if o.Audit == nil {
		o.Audit = audit.NopRecorder{}
	}
	if o.queue == nil {
		o.queue = &acquisitionQueue{}
	}
	if o.moves == nil {
		o.moves = &moveQueue{}
	}
	if o.returns == nil {
		o.returns = &returnNotes{}
	}
	if o.newcomers == nil {
		o.newcomers = &newcomers{}
	}
	if o.RescueVersion == "" {
		o.RescueVersion = DefaultRescueVersion
	}
	if o.loads == nil {
		o.loads = &loadSlot{}
	}
	if o.cleanups == nil {
		o.cleanups = &cleanupRuns{of: map[types.NamespacedName]cleanupRun{}}
	}
	if o.asides == nil {
		o.asides = &asides{of: map[types.NamespacedName]aside{}}
	}
	if o.Profiles == nil {
		o.Profiles = osprofile.New(osprofile.Options{})
	}
	if o.Cache == nil && mgr != nil {
		o.Cache = ispclient.New(mgr.GetAPIReader(), ispclient.Options{Logger: mgr.GetLogger().WithName("ispclient")})
	}
	return o
}

// Setup registers the reconcilers with the manager, and the loop that looks at
// the servers which wait in the rescue system (waitingLoop), sharing one
// ispclient.Cache (opts.Cache, or a new one) and one queue of
// acquisitions.
func Setup(mgr ctrl.Manager, opts Options) error {
	opts = opts.withDefaults(mgr)
	if err := (&AccountReconciler{}).SetupWithManager(mgr, opts); err != nil {
		return err
	}
	hosts := &HostReconciler{}
	if err := hosts.SetupWithManager(mgr, opts); err != nil {
		return err
	}
	if err := mgr.Add(&waitingLoop{r: hosts}); err != nil {
		return err
	}
	return (&OSProfileReconciler{}).SetupWithManager(mgr, opts)
}

// indexHosts registers IndexHostAccount; a registration that is already
// there (another component's) is fine.
func indexHosts(ctx context.Context, indexer client.FieldIndexer) error {
	err := indexer.IndexField(ctx, &v1alpha1.MeshiHost{}, IndexHostAccount, func(o client.Object) []string {
		return []string{o.(*v1alpha1.MeshiHost).Spec.AccountRef.Name}
	})
	if err != nil && !strings.Contains(err.Error(), "conflict") {
		return fmt.Errorf("indexing meshihosts by %s: %w", IndexHostAccount, err)
	}
	return nil
}

// syncInterval is an account's effective sync interval.
func (o Options) syncInterval(acct *v1alpha1.MeshiAccount) time.Duration {
	d := o.DefaultSyncInterval
	if acct.Spec.SyncInterval != nil && acct.Spec.SyncInterval.Duration > 0 {
		d = acct.Spec.SyncInterval.Duration
	}
	return max(d, MinSyncInterval)
}

// validLabel says whether a label key and value are valid.
func validLabel(k, v string) bool {
	return len(validation.IsQualifiedName(k)) == 0 && len(validation.IsValidLabelValue(v)) == 0
}
