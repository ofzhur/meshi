// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
)

// hostCounts counts the hosts by what is on their disks, by their condition
// DisksFree, by where their servers are, seen from the provider's rescue
// system, and by how far their give-back is, when Prometheus asks, from the cache: the numbers are those of the
// host list, without archived hosts.
type hostCounts struct {
	hosts                       atomic.Pointer[client.Reader]
	words, free, rescue, giving *prometheus.Desc
}

// countTime is how long a count may take.
const countTime = 5 * time.Second

var hostsCounted = &hostCounts{
	words: prometheus.NewDesc("meshi_hosts_disks", "Hosts by the word for what is on their disks (not-looked where nobody looked).", []string{"word"}, nil),
	free:  prometheus.NewDesc("meshi_hosts_disks_free", "Hosts by the reason of their condition DisksFree.", []string{"reason"}, nil),
	// (the hosts that the API's summary counts too: v1alpha1.CountedRescueState)
	rescue: prometheus.NewDesc("meshi_hosts_rescue", "Hosts by whether their servers wait in the provider's rescue system, where their account requires it or somebody moved them, without Missing ones.", []string{"state"}, nil),
	giving: prometheus.NewDesc("meshi_hosts_give_back", "Claimed hosts that are being given back, by how far that is.", []string{"state"}, nil),
}

func init() {
	metrics.Registry.MustRegister(hostsCounted)
}

// countHosts has the metrics count the hosts that reader has.
func countHosts(reader client.Reader) {
	hostsCounted.hosts.Store(&reader)
}

func (c *hostCounts) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.words
	ch <- c.free
	ch <- c.rescue
	ch <- c.giving
}

func (c *hostCounts) Collect(ch chan<- prometheus.Metric) {
	reader := c.hosts.Load()
	if reader == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), countTime)
	defer cancel()
	var list v1alpha1.MeshiHostList
	if err := (*reader).List(ctx, &list); err != nil {
		return
	}
	words := map[string]float64{}
	for _, w := range hostdisks.Words {
		words[w] = 0
	}
	free := map[string]float64{}
	for _, r := range []string{
		v1alpha1.DisksFreeBlank, v1alpha1.DisksFreeFreed, v1alpha1.DisksFreePolicy, v1alpha1.DisksFreeUndecided, v1alpha1.DisksFreeDecided, v1alpha1.DisksFreeKeepsData,
		v1alpha1.DisksFreeChanged, v1alpha1.DisksFreeRunOut, v1alpha1.DisksFreeNotLooked,
	} {
		free[r] = 0
	}
	rescue := map[string]float64{}
	for _, state := range v1alpha1.InRescueStates {
		rescue[state] = 0
	}
	giving := map[string]float64{}
	for _, state := range giveBackStates {
		giving[string(state)] = 0
	}
	for i := range list.Items {
		h := &list.Items[i]
		if h.Spec.Archive != nil {
			continue
		}
		word := v1alpha1.DisksNotLooked
		if h.Status.Disks != nil {
			word = h.Status.Disks.Word
		}
		words[hostdisks.WordOf(word)]++
		if cond := v1alpha1.DisksFreeCondition(h); cond != nil {
			if _, known := free[cond.Reason]; known {
				free[cond.Reason]++
			}
		}
		if state, ok := v1alpha1.CountedRescueState(h); ok {
			rescue[state]++
		}
		if state, ok := giveBackCount(h); ok {
			giving[state]++
		}
	}
	for w, n := range words {
		ch <- prometheus.MustNewConstMetric(c.words, prometheus.GaugeValue, n, w)
	}
	for r, n := range free {
		ch <- prometheus.MustNewConstMetric(c.free, prometheus.GaugeValue, n, r)
	}
	for state, n := range rescue {
		ch <- prometheus.MustNewConstMetric(c.rescue, prometheus.GaugeValue, n, state)
	}
	for state, n := range giving {
		ch <- prometheus.MustNewConstMetric(c.giving, prometheus.GaugeValue, n, state)
	}
}
