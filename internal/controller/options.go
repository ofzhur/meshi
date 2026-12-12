// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package controller holds meshi's reconcilers: the sync worker
// (AccountReconciler), which lists each MeshiAccount's servers through ump
// and keeps a MeshiHost per server, and the host controller
// (HostReconciler), which runs the operations asked of hosts (refresh,
// inspect, power) and records their outcome. Both run in the leader only.
//
// The two write different fields of a host's status, each with a merge
// patch of only what it changed, locked to the resourceVersion it read
// and retried on a conflict, so neither undoes the other's writes.
package controller

import (
	"context"
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// The RBAC the controllers need (config/rbac, via make generate).
//
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts,verbs=get;list;watch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiaccounts/finalizers,verbs=update
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihosts,verbs=get;list;watch;create;update;patch
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshihosts/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Defaults of Options.
const (
	DefaultSyncInterval            = 15 * time.Minute
	DefaultMaxConcurrentOperations = 4
	DefaultMaxConcurrentSyncs      = 2
)

const (
	// MinSyncInterval is the shortest sync interval the sync worker
	// keeps, whatever an account says (the API takes no less either).
	MinSyncInterval = time.Minute
	// RateLimitDelay is how long the sync worker waits after a provider
	// refused a listing for its rate limit, and a refresh waits likewise.
	RateLimitDelay = 5 * time.Minute
	// OperationTimeout is how long an operation may run.
	OperationTimeout = 10 * time.Minute
	// PausedRequeue is how often an operation of a paused account's host
	// checks whether the account was resumed.
	PausedRequeue = time.Minute
	// InspectionRetry is how long after a failed inspection the sync
	// worker asks for no automatic one.
	InspectionRetry = time.Hour
	// failureBackoffBase is the first wait after a failed sync; it
	// doubles with every further failure, up to the sync interval.
	failureBackoffBase = 10 * time.Second
)

// RequestedBy is who the operations the controllers ask for are
// requested by.
const RequestedBy = "meshi"

// IndexHostAccount is the field index of MeshiHosts by their account's
// name (spec.accountRef.name) that the sync worker registers in the
// manager's cache; other readers of the cache may list with it
// (client.MatchingFields{IndexHostAccount: name}).
const IndexHostAccount = "spec.accountRef.name"

// annotationHostLabels on a MeshiHost lists, comma-separated, the label
// keys the sync worker put on it from its account's hostLabels, so that
// it can remove those the account no longer has.
const annotationHostLabels = v1alpha1.Domain + "/host-labels"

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
	// MaxConcurrentOperations is how many hosts run an operation at once;
	// DefaultMaxConcurrentOperations when 0.
	MaxConcurrentOperations int
	// MaxConcurrentSyncs is how many accounts sync at once;
	// DefaultMaxConcurrentSyncs when 0.
	MaxConcurrentSyncs int
	// Cache builds the accounts' ump providers; nil: one reading Secrets
	// through the manager's API reader. Both reconcilers should share it
	// (Setup does).
	Cache *ispclient.Cache
	// Clock tells the time; nil: the system's.
	Clock Clock
	// Inspect runs an SSH inspection; nil: inspect.Run.
	Inspect func(ctx context.Context, t inspect.Target) (*inspect.Result, error)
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
	if o.Clock == nil {
		o.Clock = systemClock{}
	}
	if o.Inspect == nil {
		o.Inspect = inspect.Run
	}
	if o.Cache == nil && mgr != nil {
		o.Cache = ispclient.New(mgr.GetAPIReader(), ispclient.Options{Logger: mgr.GetLogger().WithName("ispclient")})
	}
	return o
}

// Setup registers both reconcilers with the manager, sharing one
// ispclient.Cache (opts.Cache, or a new one).
func Setup(mgr ctrl.Manager, opts Options) error {
	opts = opts.withDefaults(mgr)
	if err := (&AccountReconciler{}).SetupWithManager(mgr, opts); err != nil {
		return err
	}
	return (&HostReconciler{}).SetupWithManager(mgr, opts)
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
