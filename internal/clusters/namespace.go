// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	toolscache "k8s.io/client-go/tools/cache"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// namespace runs the controllers of one listed namespace, on a cache of its own. The rights
// of meshi may be a Role in each namespace, which goes with it. A cache of several is there
// only once it could read all of them, and so one that somebody deleted would keep meshi
// from the clusters of the others.
type namespace struct {
	*controllers
	name   string
	mapper meta.RESTMapper
	live   client.Client
	// lost takes a word that a kind may be gone.
	lost chan<- struct{}
}

// keep runs the controllers until ctx ends. While meshi may not read the namespace, or where
// they fail, it says so once and tries again.
func (n *namespace) keep(ctx context.Context) {
	log := n.Log.WithValues("namespace", n.name)
	said, asked := false, false
	for {
		err := n.readable(ctx)
		if err == nil {
			if said {
				log.Info("meshi looks after the clusters of a listed namespace again")
			}
			said, asked = false, false
			err = n.run(ctx)
		}
		switch {
		case ctx.Err() != nil:
			return
		case kindGone(err) && !asked: // (then this ends at once)
			asked = true
			n.tellLost()
		case !said:
			said = true
			log.Error(err, "meshi does not look after the clusters of a listed namespace: it tries again, and the others go on", "every", n.Interval.String())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(n.Interval):
		}
	}
}

// readable asks past the cache whether meshi may read what the controllers watch.
func (n *namespace) readable(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	for _, list := range []client.ObjectList{&clusterv1.ClusterList{}, &clusterv1.MachineList{}, &v1alpha1.MeshiClusterList{}, &v1alpha1.MeshiMachineList{}} {
		if err := n.live.List(ctx, list, client.InNamespace(n.name), client.Limit(1)); err != nil {
			return fmt.Errorf("reading the namespace %s: %w", n.name, err)
		}
	}
	return nil
}

// kindGone says whether an error is that of a kind which the API server does not have.
func kindGone(err error) bool { return apierrors.IsNotFound(err) || meta.IsNoMatchError(err) }

func (n *namespace) tellLost() {
	select {
	case n.lost <- struct{}{}:
	default:
	}
}

// run runs the controllers until ctx ends, one of them fails, or meshi may not read the
// namespace any more.
func (n *namespace) run(ctx context.Context) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	objects, err := cache.New(n.cfg, cache.Options{
		HTTPClient: n.http, Scheme: n.scheme, Mapper: n.mapper,
		DefaultNamespaces: map[string]cache.Config{n.name: {}}, DefaultTransform: cache.TransformStripManagedFields(),
		DefaultWatchErrorHandler: func(ctx context.Context, r *toolscache.Reflector, err error) {
			if kindGone(err) {
				n.tellLost()
				return
			}
			toolscache.DefaultWatchErrorHandler(ctx, r, err)
		},
	})
	if err != nil {
		return fmt.Errorf("making the cache: %w", err)
	}
	built, err := n.build(objects)
	if err != nil {
		return err
	}

	var all sync.WaitGroup
	defer all.Wait()
	defer stop(nil)
	all.Go(func() {
		if err := objects.Start(ctx); err != nil {
			stop(fmt.Errorf("the cache: %w", err))
		}
	})
	for _, b := range built {
		all.Go(func() {
			if err := b.Start(ctx); err != nil {
				stop(err)
			}
		})
	}
	lost := &consumers{
		hosts: n.strictly(), claims: n.claiming(), objects: objects, live: n.live, namespace: n.name, every: n.Interval,
		log: n.Log.WithValues("clusterNamespace", n.name),
	}
	all.Go(func() { lost.keep(ctx, objects.WaitForCacheSync) })
	look := time.NewTicker(n.Interval)
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
				return err
			}
			return nil
		case <-look.C:
		}
		// (without this the watches would ask again and again, and fill the log; an API
		// server that does not answer is no reason to stop)
		if err := n.readable(ctx); apierrors.IsForbidden(err) {
			return err
		}
	}
}

// strictly is the manager's client whose writes the API server refuses where its CRD does
// not know a field.
func (c *controllers) strictly() client.Client {
	return client.WithFieldValidation(c.inventory, client.FieldValidation(metav1.FieldValidationStrict))
}

// claiming is what claims hosts for the machines of the namespace.
func (n *namespace) claiming() claims {
	return claims{
		inventory: inventory{cache: n.inventory, live: n.inventoryLive, namespace: n.Inventory, watched: n.Watched, judged: n.judged, now: n.Now},
		hosts:     n.strictly(), objects: n.live, one: n.controllers.claims, audit: n.Audit,
	}
}

// build makes the controllers on the cache of the namespace.
func (n *namespace) build(objects cache.Cache) ([]controller.Controller, error) {
	unchecked := true // each name is there once for a namespace, and again when they start again
	log := n.Log.WithValues("clusterNamespace", n.name)
	mc, err := controller.NewUnmanaged("meshicluster", controller.Options{
		SkipNameValidation: &unchecked, Logger: log,
		Reconciler: &clusterReconciler{objects: objects, writer: n.live},
	})
	if err != nil {
		return nil, fmt.Errorf("making the controller of MeshiClusters: %w", err)
	}
	mm, err := controller.NewUnmanaged("meshimachine", controller.Options{
		SkipNameValidation: &unchecked, Logger: log, MaxConcurrentReconciles: machineWorkers,
		Reconciler: &machineReconciler{
			objects: objects, live: n.live, group: groupAsker(n.ask), serves: n.ask.ServerResourcesForGroupVersionWithContext, every: n.Interval, claims: n.claiming(),
			checker: checker{inventory: n.inventory, live: n.live, namespace: n.Inventory, profiles: n.Profiles},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("making the controller of MeshiMachines: %w", err)
	}
	for _, src := range clusterSources(objects) {
		if err := mc.Watch(src); err != nil {
			return nil, fmt.Errorf("watching for MeshiClusters: %w", err)
		}
	}
	for _, src := range machineSources(n.name, objects, n.hosts) {
		if err := mm.Watch(src); err != nil {
			return nil, fmt.Errorf("watching for MeshiMachines: %w", err)
		}
	}
	return []controller.Controller{mc, mm}, nil
}
