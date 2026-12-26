// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/ofzhur/meshi/internal/inprocess"
)

// status is the answer to a request that failed with err; a is what it did.
// Every error passes through here on its way out of the store: those that
// are for the client are a status already, and of the others the client
// learns only what it can do, while the cause goes to the log. A cause may
// name files, statements or rows. Each of these others is an
// inprocess.Failure: the client knows by it that the store failed, and not
// its request.
func (s *Store) status(a access, err error) metav1.Status {
	var known apierrors.APIStatus
	var unknown *unknownEndError
	var damaged *damagedError
	var missing *missingKeyError
	var lead *leadLostError
	var out apierrors.APIStatus
	switch {
	case errors.As(err, &known):
		out = known
	case errors.As(err, &unknown):
		// Before the two below: what is said there of a request that ended is
		// not true for a write that may be stored.
		if !errors.Is(err, context.Canceled) {
			s.metrics.failed(a)
			s.log.Error(err, "the database did not say whether a write was stored")
		}
		out = inprocess.Unknown("the database did not say whether the change was stored: look before you make it again")
	case errors.Is(err, context.Canceled):
		// The client is gone, or the store closes.
		out = inprocess.Failure(http.StatusServiceUnavailable, "the request ended before the database answered")
	case errors.Is(err, context.DeadlineExceeded):
		// The client has waited as long as it can: for the writes before
		// its own, or for the disk.
		s.metrics.failed(a)
		s.log.Error(err, "the database did not answer in time")
		out = inprocess.Failure(http.StatusServiceUnavailable, "the database did not answer in time")
	case errors.As(err, &lead):
		// No failure of the database, and who does not lead ends (Leader.Lost).
		out = inprocess.Failure(http.StatusServiceUnavailable, "another meshi has taken the lead, and this one ends")
	case errors.As(err, &damaged):
		s.metrics.failed(a)
		s.log.Error(damaged.cause, "an object in the database cannot be read", "object", damaged.object)
		out = inprocess.Unreadable(http.StatusInternalServerError, damaged.object+" in the database cannot be read")
	case errors.As(err, &missing):
		// The log has it already, once for all requests (keyring.miss).
		s.metrics.failed(a)
		out = s.db.failure(err)
	default:
		s.metrics.failed(a)
		s.log.Error(err, "the database failed")
		out = s.db.failure(err)
	}
	st := out.Status()
	st.TypeMeta = metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}
	return st
}

// newConflict is the API server's answer to a write that is based on an
// older state of the object.
func newConflict(k *kind, name string) error {
	return apierrors.NewConflict(k.groupResource(), name,
		errors.New("the object has been modified; please apply your changes to the latest version and try again"))
}

// newUnsupportedPatch refuses a patch for its type.
func newUnsupportedPatch() error {
	return newUnsupportedType(string(types.JSONPatchType), string(types.MergePatchType))
}

// newUnsupportedType refuses the body of a request for its media type, and
// names those that work.
func newUnsupportedType(supported ...string) error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		Status: metav1.StatusFailure, Code: http.StatusUnsupportedMediaType, Reason: metav1.StatusReasonUnsupportedMediaType,
		Message: "the body of the request was in an unknown format - accepted media types include: " + strings.Join(supported, ", "),
	}}
}
