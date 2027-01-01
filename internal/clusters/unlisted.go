// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"maps"
	"slices"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// unlisted says once, when the leader starts, which namespaces have machines on hosts of
// the inventory and are not listed: somebody took them off the list. Nothing happens to
// their servers, and nobody looks after their MeshiMachines, so the log is the only
// place that can say so. It also takes the condition ConsumerFound off hosts that no listed
// namespace has: nobody keeps it up to date there.
type unlisted struct {
	hosts      client.Client
	namespaces []string
	log        logr.Logger
}

// NeedLeaderElection has one replica say it.
func (u *unlisted) NeedLeaderElection() bool { return true }

func (u *unlisted) Start(ctx context.Context) error {
	var all v1alpha1.MeshiHostList
	if err := u.hosts.List(ctx, &all, client.UnsafeDisableDeepCopy); err != nil { // read only
		if ctx.Err() == nil {
			u.log.Error(err, "listing the hosts, to say which namespaces have servers and are not listed for clusters")
		}
		return nil
	}
	count := map[string]int{}
	for i := range all.Items {
		if h := &all.Items[i]; unlistedConsumer(h, u.namespaces) {
			if _, err := consumerFound(ctx, u.hosts, h.DeepCopy(), nil); err != nil {
				u.log.Error(err, "a host may say of its machine what nobody knows any more", "host", h.Namespace+"/"+h.Name)
			}
		}
		c := all.Items[i].Spec.ConsumerRef
		if c == nil || c.Kind != "MeshiMachine" || c.Namespace == "" || slices.Contains(u.namespaces, c.Namespace) {
			continue
		}
		if gv, err := schema.ParseGroupVersion(c.APIVersion); err == nil && gv.Group == v1alpha1.GroupVersion.Group {
			count[c.Namespace]++
		}
	}
	for _, ns := range slices.Sorted(maps.Keys(count)) {
		u.log.Info("a namespace that is not listed for clusters has servers: they stay claimed and run on, and meshi does not look after its machines until it is listed again (--cluster-namespaces)",
			"namespace", ns, "servers", count[ns])
	}
	return nil
}
