// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// gathered are the values of the store's metrics by name and label; of a
// histogram it is the count.
func gathered(t *testing.T, s *Store) map[string]float64 {
	t.Helper()
	registry := prometheus.NewPedanticRegistry()
	must(t, registry.Register(s.Metrics()))
	families, err := registry.Gather()
	must(t, err)
	out := map[string]float64{}
	for _, f := range families {
		for _, m := range f.Metric {
			name := f.GetName()
			for _, l := range m.Label {
				name += " " + l.GetValue()
			}
			out[name] = m.GetGauge().GetValue() + m.GetCounter().GetValue() + float64(m.GetHistogram().GetSampleCount())
		}
	}
	return out
}

// TestMetrics: reads, writes and what they end in. A refused request is no
// error of the database, and a watch no read that takes hours.
func TestMetrics(t *testing.T) {
	opts := testOptions(t)
	s := openTest(t, opts)
	c := newClient(t, s)
	const (
		read, write       = "meshi_database_request_duration_seconds read", "meshi_database_request_duration_seconds write"
		badRead, badWrite = "meshi_database_errors_total read", "meshi_database_errors_total write"
		last              = "meshi_database_last_write_timestamp_seconds"
	)
	before := gathered(t, s)
	if _, ok := before[last]; ok {
		t.Error("there is a last write before the first one")
	}
	for _, name := range []string{read, write, badRead, badWrite} {
		if v, ok := before[name]; !ok || v != 0 {
			t.Errorf("at the start %s is %v (there: %v)", name, v, ok)
		}
	}
	for _, name := range []string{"meshi_database_lock_wait_seconds", "meshi_database_listening"} {
		if _, ok := before[name]; ok != onPostgres() { // on SQLite there is nobody else to wait for or to hear of
			t.Errorf("at the start %s is there: %v", name, ok)
		}
	}
	if onPostgres() { // an empty database has some megabytes
		if got := before["meshi_database_size_bytes database"]; got < 1<<20 || got > 1<<30 {
			t.Errorf("the size of the database is %v", got)
		}
	} else {
		st, err := os.Stat(opts.File)
		must(t, err)
		if got := before["meshi_database_size_bytes database"]; got != float64(st.Size()) {
			t.Errorf("the size of the database is %v, want %d", got, st.Size())
		}
	}

	w, err := c.Watch(t.Context(), &v1alpha1.MeshiHostList{})
	must(t, err)
	defer w.Stop()
	must(t, c.Create(t.Context(), newHost("robot-main-1")))
	if err := c.Create(t.Context(), newHost("robot-main-1")); !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(newHost("robot-main-2")), newHost("")); !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	after := gathered(t, s)
	if after[write] != 2 || after[badWrite] != 0 || after[badRead] != 0 {
		t.Errorf("after two writes, of which one is refused: %v", after)
	}
	if waits := after["meshi_database_lock_wait_seconds"]; onPostgres() && waits < 2 { // the compaction waits too
		t.Errorf("%v waits for the lock after two writes", waits)
	}
	if now := float64(time.Now().UnixMilli()) / 1000; after[last] > now || after[last] < now-60 {
		t.Errorf("the last write was at %v, and now is %v", after[last], now)
	}

	fillDisk(t, s, true)
	big := newHost("robot-main-3")
	big.Annotations = map[string]string{"note": string(make([]byte, 100<<10))}
	if err := c.Create(t.Context(), big); !apierrors.IsServiceUnavailable(err) {
		t.Fatal(err)
	}
	if full := gathered(t, s); full[badWrite] != 1 || full[write] != 3 || full[last] != after[last] {
		t.Errorf("after a write that found the disk full: %v", full)
	}
}

// TestPing: it fails when the database cannot be read, and not when it
// cannot be written. The log says once why, and once that it is over; the
// metrics count every failure.
func TestPing(t *testing.T) {
	log := &logLines{}
	opts := testOptions(t)
	opts.Log = log.logger()
	s := openTest(t, opts)
	// check compares what the log says of the failures, and their number.
	check := func(when string, causes, over int, failures float64) {
		t.Helper()
		text := log.String()
		if got := strings.Count(text, "the database cannot be read; meshi is not ready"); got != causes {
			t.Errorf("%s, the log has %d causes, want %d: %s", when, got, causes, text)
		}
		if got := strings.Count(text, "the database can be read again"); got != over {
			t.Errorf("%s, the log says %d times that it is over, want %d: %s", when, got, over, text)
		}
		if got := gathered(t, s)["meshi_database_errors_total read"]; got != failures {
			t.Errorf("%s, the metrics count %v failures, want %v", when, got, failures)
		}
	}
	fillDisk(t, s, true)
	must(t, s.Ping(t.Context()))
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Ping(ended); err == nil {
		t.Error("a ping that ended is good")
	}
	check("at first", 0, 0, 0)
	for i, causes := range []int{1, 2} {
		changeDatabase(t, s, `ALTER TABLE meta RENAME TO away`)
		for range 3 {
			if err := s.Ping(t.Context()); err == nil {
				t.Error("a database without its tables is good")
			}
		}
		check("without the table", causes, i, float64(3*causes))
		changeDatabase(t, s, `ALTER TABLE away RENAME TO meta`)
		must(t, s.Ping(t.Context()))
		must(t, s.Ping(t.Context()))
		check("with the table back", causes, causes, float64(3*causes))
	}
	wantText(t, strings.ReplaceAll(log.String(), `\"`, `"`), noTable("meta"))
}
