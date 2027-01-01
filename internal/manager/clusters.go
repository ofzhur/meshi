// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"fmt"
	"slices"
	"strings"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/clusters"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// validateClusters checks the list of the namespaces whose clusters may take servers.
func (o Options) validateClusters() []error {
	if len(o.ClusterNamespaces) == 0 {
		return nil
	}
	if o.Database != "" {
		return []error{fmt.Errorf("--cluster-namespaces does not go with %s: clusters need a meshi that runs in Kubernetes. Leave it out", o.databaseName())}
	}
	var errs []error
	for _, ns := range o.ClusterNamespaces {
		if msgs := validation.IsDNS1123Label(ns); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("--cluster-namespaces: %q is not a namespace name: %s", ns, strings.Join(msgs, "; ")))
		} else if ns == o.DefaultNamespace || slices.Contains(o.WatchNamespaces, ns) {
			errs = append(errs, fmt.Errorf("--cluster-namespaces: %s is a namespace of the inventory (--default-namespace, --watch-namespaces), with the credentials of its accounts: "+
				"who works with a cluster may read the Secrets beside it. Give clusters a namespace of their own", ns))
		}
	}
	return errs
}

// addClusters adds the controllers for clusters. A meshi with a database has none, and no
// host there was ever claimed for one.
func addClusters(mgr ctrl.Manager, opts Options, profiles *osprofile.Cache, rec audit.Recorder, log logr.Logger) error {
	if opts.database != nil {
		return nil
	}
	if err := clusters.Setup(mgr, clusters.Options{
		Namespaces: opts.ClusterNamespaces, Inventory: opts.DefaultNamespace, Watched: opts.WatchNamespaces, Profiles: profiles, Interval: opts.clusterInterval,
		Audit: rec, Log: log.WithName("clusters"),
	}); err != nil {
		return fmt.Errorf("setting up the controllers for clusters: %w", err)
	}
	return nil
}
