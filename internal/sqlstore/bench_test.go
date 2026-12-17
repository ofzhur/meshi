// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"fmt"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// fleetSize is the number of hosts the benchmarks have in the database.
const fleetSize = 1000

// openFleet is a client of a database with fleetSize hosts of the size
// that a controller makes them.
func openFleet(b *testing.B) client.Client {
	b.Helper()
	c := newClient(b, openTest(b, testOptions(b)))
	for i := range fleetSize {
		o := newHost(fmt.Sprintf("robot-main-%d", i))
		o.Labels = map[string]string{"meshi.zhurko.de/account": "robot-main"}
		must(b, c.Create(b.Context(), o))
		o.Status.Phase = v1alpha1.HostAvailable
		for s := range 4 {
			section := v1alpha1.DetailSection{Name: fmt.Sprintf("section-%d", s)}
			for f := range 8 {
				section.Fields = append(section.Fields, v1alpha1.DetailField{Key: fmt.Sprintf("field-%d", f), Label: "A label", Value: "A value of some length"})
			}
			o.Status.Details = append(o.Status.Details, section)
		}
		must(b, c.Status().Update(b.Context(), o))
	}
	return c
}

// BenchmarkStatusPatch is the most frequent write of the controllers. It
// takes 6 to 9 ms on an Apple M2, nearly all of it the wait until the drive
// has written the data. Without fullfsync, which only macOS has (connect),
// it takes about 1 ms there.
func BenchmarkStatusPatch(b *testing.B) {
	c := openFleet(b)
	o := newHost("robot-main-500")
	must(b, c.Get(b.Context(), client.ObjectKeyFromObject(o), o))
	n := 0
	for b.Loop() {
		n++
		before := o.DeepCopy()
		o.Status.Details[0].Fields[0].Value = fmt.Sprint(n)
		must(b, c.Status().Patch(b.Context(), o, client.MergeFrom(before)))
	}
}

// BenchmarkList reads all the hosts, as a cache does when it starts. It
// takes about 125 ms on an Apple M2; a quarter of that is bringing every
// object into the form of today's CRDs (rules.upgrade).
func BenchmarkList(b *testing.B) {
	c := openFleet(b)
	for b.Loop() {
		var list v1alpha1.MeshiHostList
		must(b, c.List(b.Context(), &list))
		if len(list.Items) != fleetSize {
			b.Fatalf("%d hosts", len(list.Items))
		}
	}
}
