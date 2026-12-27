// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// access is what a request does to the database, as the metrics name it.
type access string

const (
	accessRead  access = "read"
	accessWrite access = "write"
)

var (
	sizeDesc = prometheus.NewDesc("meshi_database_size_bytes",
		"The size of the database's files: the database itself, and its write-ahead log.", []string{"file"}, nil)
	// serverSizeDesc is sizeDesc for a database on a server.
	serverSizeDesc = prometheus.NewDesc("meshi_database_size_bytes",
		"The size of the database on its server, without the server's write-ahead log.", []string{"file"}, nil)
	lastWriteDesc = prometheus.NewDesc("meshi_database_last_write_timestamp_seconds",
		"When an object was last stored (Unix time); absent until the first time since the start.", nil, nil)
)

// storeMetrics are the metrics of one database. They are no global
// variables, as those of other packages are: a meshi on Kubernetes has
// none of them, and a process may open several databases.
type storeMetrics struct {
	// sizes are those of the database (dialect), nil until it is open, and size
	// describes them.
	sizes func() map[string]int64
	size  *prometheus.Desc
	// own are those that only this kind of database has (dialect).
	own       []prometheus.Collector
	requests  *prometheus.HistogramVec
	errors    *prometheus.CounterVec
	lastWrite atomic.Int64 // Unix milliseconds, 0 for never
}

var _ prometheus.Collector = (*storeMetrics)(nil)

func newStoreMetrics(server bool) *storeMetrics {
	size, causes := sizeDesc, "a full disk, a locked, unreadable or damaged file, or no answer in time"
	if server {
		size, causes = serverSizeDesc, "a server that cannot be reached or does not let meshi in, a full disk there, a damaged table, or no answer in time"
	}
	m := &storeMetrics{
		size: size,
		requests: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "meshi_database_request_duration_seconds",
			Help:    "How long reads and writes of objects took, failed ones too. A write waits for those before it, and for the disk.",
			Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}, []string{"type"}),
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "meshi_database_errors_total",
			Help: "Reads and writes that failed because of the database: " + causes + ". meshi's log has the causes.",
		}, []string{"type"}),
	}
	for _, a := range []access{accessRead, accessWrite} {
		m.requests.WithLabelValues(string(a))
		m.errors.WithLabelValues(string(a))
	}
	return m
}

// Metrics are the metrics of the database, for a registry.
func (s *Store) Metrics() prometheus.Collector { return s.metrics }

func (m *storeMetrics) observe(a access, since time.Time) {
	m.requests.WithLabelValues(string(a)).Observe(time.Since(since).Seconds())
}

// failed counts an error whose cause is the database, not the request.
func (m *storeMetrics) failed(a access) { m.errors.WithLabelValues(string(a)).Inc() }

func (m *storeMetrics) wrote() { m.lastWrite.Store(time.Now().UnixMilli()) }

// Describe implements prometheus.Collector.
func (m *storeMetrics) Describe(ch chan<- *prometheus.Desc) {
	ch <- m.size
	ch <- lastWriteDesc
	m.requests.Describe(ch)
	m.errors.Describe(ch)
	for _, c := range m.own {
		c.Describe(ch)
	}
}

// Collect implements prometheus.Collector.
func (m *storeMetrics) Collect(ch chan<- prometheus.Metric) {
	if m.sizes != nil {
		for label, size := range m.sizes() {
			ch <- prometheus.MustNewConstMetric(m.size, prometheus.GaugeValue, float64(size), label)
		}
	}
	if ms := m.lastWrite.Load(); ms != 0 {
		ch <- prometheus.MustNewConstMetric(lastWriteDesc, prometheus.GaugeValue, float64(ms)/1000)
	}
	m.requests.Collect(ch)
	m.errors.Collect(ch)
	for _, c := range m.own {
		c.Collect(ch)
	}
}
