// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"fmt"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Where several processes use one database, some work is for one of them, the
// leader, which holds a Lease. A Lease alone does not keep the others out: a
// process that was frozen, or cut off, goes on after another one has taken the
// lead, and knows nothing of it. So its writes say who it is, and the store
// compares that with the Lease in the transaction of the write, where nothing
// else can change it.
//
// There is one more way to lose the lead. A database that has gone back to an
// older state may lack what the leader has stored, and its Lease with it. What
// the leader knows is not what the database says then, whatever the Lease says.

// Leader is one process that has taken the lead.
type Leader struct {
	// Namespace and Name are those of the Lease.
	Namespace, Name string
	// Holder is what the Lease has as its holder while the process leads. No
	// other process has the same, nor has the same one after it has started
	// again.
	Holder string
	// LostAt is what Store.LostAt was when the process had taken the Lease.
	LostAt time.Time
	// Lost hears of a write that was refused, for the process does not lead
	// any more. It may be called more than once, and at the same time.
	Lost func(cause error)
}

type leaderKey struct{}

// AsLeader is ctx for what only the leader does. A write with it is stored
// only while l still leads.
func AsLeader(ctx context.Context, l *Leader) context.Context {
	return context.WithValue(ctx, leaderKey{}, l)
}

// leadLostError refuses a write of a process that does not lead any more.
type leadLostError struct{ why string }

func (e *leadLostError) Error() string { return "this meshi does not lead any more: " + e.why }

// leases is the id of the kind of the Lease.
var leases = coordinationv1.Resource("leases").String()

// requireLead refuses a write that is made with AsLeader once that one leads no
// more. tx has the lock of the writes, so what it finds is true until the write
// is stored.
func (tx *writeTx) requireLead(ctx context.Context) error {
	l, ok := ctx.Value(leaderKey{}).(*Leader)
	if !ok {
		return nil
	}
	why, err := tx.leads(ctx, l)
	if err != nil || why == "" {
		return err
	}
	lost := &leadLostError{why}
	l.Lost(lost)
	return lost
}

// leads says why l does not lead any more, or "" while it does.
func (tx *writeTx) leads(ctx context.Context, l *Leader) (why string, err error) {
	if lostAt := tx.lostAt(); !lostAt.Equal(l.LostAt) {
		return "the database lost its last changes at " + lostAt.UTC().Format(time.RFC3339), nil
	}
	lease, err := tx.store.get(ctx, tx, tx.store.kinds[leases], l.Namespace, l.Name)
	if apierrors.IsNotFound(err) {
		return fmt.Sprintf("there is no Lease %s/%s in the database any more", l.Namespace, l.Name), nil
	}
	if err != nil {
		return "", err
	}
	switch holder, _, _ := unstructured.NestedString(lease.object.Object, "spec", "holderIdentity"); holder {
	case l.Holder:
		return "", nil
	case "":
		return "it has handed the lead back", nil
	default:
		return holder + " leads", nil
	}
}
