// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package clusters is meshi as an infrastructure provider of Cluster API: the
// controllers of the kinds MeshiCluster and MeshiMachine, in the namespaces that
// somebody listed (--cluster-namespaces) and in no other.
//
// A MeshiCluster gets its endpoint and its failure domains reported. A MeshiMachine waits
// for Cluster API, a machine configuration and an OS profile that are right, and a host
// that is free. Then it claims that host, has it installed, and tells Cluster API. When its
// Machine is deleted, it orders the host to be given back. Everything on a server is the
// work of the host controller (internal/controller): what is written to a host here is the
// claim, the request for an install, that order, and the condition ConsumerFound.
//
// The controllers run in the leader, outside of the manager's own: they need the kinds
// of Cluster API, which may come after meshi and go before it. Without them a watch would
// end the manager. So Setup adds one thing to the manager, which looks once a minute
// whether the kinds are there and runs the controllers for as long as they are: in each
// listed namespace by themselves, on a cache that holds that namespace only.
package clusters

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// The rights of the controllers in the listed namespaces. With them meshi neither makes
// nor deletes an object of Cluster API, and reads a Secret only by its name. What owns a
// Machine it reads before it has a server erased (orphaned), and the namespace itself
// (withNamespace): a Role in a namespace reaches that one and no other.
//
// Its own kinds it changes with patch alone, and of a MeshiCluster only the status. The
// MeshiMachineTemplates are Cluster API's to read, with rights of its own. Some API servers
// (OpenShift's) want the right update on the finalizers of an owner from whoever writes an
// ownerReference with blockOwnerDeletion to it: meshi writes none to these kinds. Its own
// finalizer is a part of the object, which patch writes.
//
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=clusters;machines,verbs=get;list;watch,roleName=meshi-clusters
// +kubebuilder:rbac:groups=cluster.x-k8s.io,resources=machinedeployments;machinesets,verbs=get,roleName=meshi-clusters
// +kubebuilder:rbac:groups=controlplane.cluster.x-k8s.io,resources=taloscontrolplanes,verbs=get,roleName=meshi-clusters
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiclusters,verbs=list;watch,roleName=meshi-clusters
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshimachines,verbs=get;list;watch;patch,roleName=meshi-clusters
// +kubebuilder:rbac:groups=infrastructure.cluster.x-k8s.io,resources=meshiclusters/status;meshimachines/status,verbs=patch,roleName=meshi-clusters
// +kubebuilder:rbac:groups="",resources=namespaces;secrets,verbs=get,roleName=meshi-clusters

// DefaultInterval is how often meshi looks for what no watch tells it of: whether Cluster
// API is there, and what a machine waits for.
const DefaultInterval = time.Minute

// askTimeout is how long the API server may take to say which kinds it has.
const askTimeout = 30 * time.Second

// machineWorkers is how many machines of a namespace are looked at side by side: a check
// may wait for ump's storage.
const machineWorkers = 4

// Options are what Setup needs.
type Options struct {
	// Namespaces are those whose clusters may take servers. Without one there are no
	// clusters, and no controller starts.
	Namespaces []string
	// Inventory is the namespace whose hosts they may take, and Watched are all whose
	// hosts meshi may read; none for every namespace.
	Inventory string
	Watched   []string
	// Profiles reads ump's storage.
	Profiles *osprofile.Cache
	// Interval is DefaultInterval where it is 0.
	Interval time.Duration
	// Now is the clock; nil for the real one.
	Now func() time.Time
	// Audit takes the events of the audit log; nil for none.
	Audit audit.Recorder
	Log   logr.Logger
}

// Setup adds the controllers for clusters to a manager, and what says at the start which
// namespaces have servers and are not listed any more.
func Setup(mgr manager.Manager, o Options) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Audit == nil {
		o.Audit = audit.NopRecorder{}
	}
	o.Interval = cmp.Or(o.Interval, DefaultInterval)
	if err := mgr.Add(&unlisted{hosts: mgr.GetClient(), namespaces: o.Namespaces, log: o.Log}); err != nil {
		return fmt.Errorf("adding the look for namespaces that are not listed: %w", err)
	}
	if len(o.Namespaces) == 0 {
		return nil
	}
	scheme, err := newScheme()
	if err != nil {
		return err
	}
	cfg := rest.CopyConfig(mgr.GetConfig())
	ask, err := discovery.NewDiscoveryClientForConfigAndClient(cfg, mgr.GetHTTPClient())
	if err != nil {
		return fmt.Errorf("making the client that looks for Cluster API: %w", err)
	}
	return mgr.Add(&controllers{
		Options: o, cfg: cfg, http: mgr.GetHTTPClient(), scheme: scheme, ask: ask,
		inventory: mgr.GetClient(), inventoryLive: mgr.GetAPIReader(), hosts: mgr.GetCache(), claims: &sync.Mutex{}, judged: &judged{every: o.Interval},
	})
}

// newScheme has what the controllers read and write.
func newScheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, v1alpha1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(s); err != nil {
			return nil, fmt.Errorf("adding the types for clusters to a scheme: %w", err)
		}
	}
	return s, nil
}

// kinds are those without which the controllers do not run.
var kinds = []struct {
	version schema.GroupVersion
	names   []string
}{
	{clusterv1.GroupVersion, []string{"Cluster", "Machine"}},
	{v1alpha1.GroupVersion, []string{"MeshiCluster", "MeshiMachine"}},
}

// controllers runs the controllers for clusters while the kinds that they need are there.
type controllers struct {
	Options
	cfg    *rest.Config
	http   *http.Client
	scheme *runtime.Scheme
	ask    *discovery.DiscoveryClient

	// The manager's: inventory reads hosts, accounts and profiles from its cache and
	// writes hosts, inventoryLive reads past it, and hosts tells of changes.
	inventory     client.Client
	inventoryLive client.Reader
	hosts         cache.Informers
	// claims has one machine of all namespaces claim a host at a time, and judged is what
	// any of them found of the disks.
	claims *sync.Mutex
	judged *judged
}

// NeedLeaderElection has them run in the leader only.
func (c *controllers) NeedLeaderElection() bool { return true }

// Start looks for the kinds and runs the controllers, until ctx ends. It returns no error:
// what is wrong with clusters does not end a meshi that has servers to look after.
func (c *controllers) Start(ctx context.Context) error {
	said := ""
	for {
		missing, err := c.missing(ctx)
		switch what := strings.Join(missing, ", "); {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			if said != "unknown" {
				said = "unknown"
				c.Log.Error(err, "the controllers for clusters wait: meshi asks again", "every", c.Interval.String())
			}
		case what != "":
			if said != what {
				said = what
				c.Log.Info("the controllers for clusters wait for kinds that are not there: meshi looks for them", "missing", what, "every", c.Interval.String())
			}
		default:
			said = ""
			c.Log.Info("the controllers for clusters start", "namespaces", c.Namespaces, "inventory", c.Inventory)
			gone, err := c.run(ctx)
			switch {
			case ctx.Err() != nil:
				return nil
			case err != nil:
				c.Log.Error(err, "the controllers for clusters stopped: meshi starts them again", "after", c.Interval.String())
			default:
				said = strings.Join(gone, ", ")
				c.Log.Info("the controllers for clusters stopped, as kinds that they need are gone: meshi looks for them", "missing", said, "every", c.Interval.String())
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(c.Interval):
		}
	}
}

// missing are the kinds that the API server does not have, with their group and version.
func (c *controllers) missing(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	var out []string
	for _, k := range kinds {
		have := map[string]bool{}
		list, err := c.ask.ServerResourcesForGroupVersionWithContext(ctx, k.version.String())
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("asking the API server for the kinds of %s: %w", k.version, err)
		}
		if list != nil {
			for _, r := range list.APIResources {
				have[r.Kind] = true
			}
		}
		for _, name := range k.names {
			if !have[name] {
				out = append(out, name+" ("+k.version.String()+")")
			}
		}
	}
	return out, nil
}

// groupAsker asks the API server which versions of one group it has: the client itself has
// nothing but all groups at once.
func groupAsker(ask *discovery.DiscoveryClient) func(context.Context, string) (*metav1.APIGroup, error) {
	return func(ctx context.Context, group string) (*metav1.APIGroup, error) {
		out := &metav1.APIGroup{}
		return out, ask.RESTClient().Get().AbsPath("/apis", group).Do(ctx).Into(out)
	}
}

// run runs the controllers of every listed namespace until ctx ends or kinds that they need
// are gone, which it returns.
func (c *controllers) run(ctx context.Context) (gone []string, err error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	mapper, err := apiutil.NewDynamicRESTMapper(c.cfg, c.http)
	if err != nil {
		return nil, fmt.Errorf("asking the API server for its kinds: %w", err)
	}
	live, err := client.New(c.cfg, client.Options{HTTPClient: c.http, Scheme: c.scheme, Mapper: mapper})
	if err != nil {
		return nil, fmt.Errorf("making the client for clusters: %w", err)
	}
	// a CRD that is older than meshi would drop a new field without a word
	live = client.WithFieldValidation(live, client.FieldValidation(metav1.FieldValidationStrict))

	lost := make(chan struct{}, 1)
	var all sync.WaitGroup
	defer all.Wait()
	defer stop()
	for _, name := range c.Namespaces {
		n := &namespace{controllers: c, name: name, mapper: mapper, live: live, lost: lost}
		all.Go(func() { n.keep(ctx) })
	}
	look := time.NewTicker(c.Interval)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, nil
		case <-lost: // a kind may be gone: look now, and not once a minute
		case <-look.C:
		}
		// (an API server that does not answer is no reason to stop)
		if gone, err := c.missing(ctx); err == nil && len(gone) > 0 {
			return gone, nil
		}
	}
}
