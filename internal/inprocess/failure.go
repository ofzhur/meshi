// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inprocess

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// causeStoreFailed marks the answers of Failure. A Kubernetes client
// turns an answer into an error that keeps the causes of its status, and
// an API server never sends this one.
const causeStoreFailed metav1.CauseType = "StoreFailed"

// causeEndUnknown marks the answers of Unknown, beside causeStoreFailed.
const causeEndUnknown metav1.CauseType = "StoreEndUnknown"

// causeUnreadable marks the answers of Unreadable, beside causeStoreFailed.
const causeUnreadable metav1.CauseType = "StoreObjectUnreadable"

// causeLost marks the answers of Lost.
const causeLost metav1.CauseType = "StoreLostChanges"

type unlessLostKey struct{}

// UnlessLost is ctx for a write that goes by what the store says, and is wrong
// where that is not all: a database may have lost its last changes, when a standby
// took its place, say. wrong gets when that was the last time, by the clock of the
// database, and says whether this write is one. Such a store asks it in the
// transaction of the write, so that no loss comes between, and answers with Lost
// then: nothing is stored. It may ask more than once. One that has never lost
// anything does not ask, nor does an API server.
func UnlessLost(ctx context.Context, wrong func(lostAt time.Time) bool) context.Context {
	return context.WithValue(ctx, unlessLostKey{}, wrong)
}

// WrongSince says of the write with ctx whether it is wrong, as the store lost
// its last changes at lostAt (UnlessLost).
func WrongSince(ctx context.Context, lostAt time.Time) bool {
	wrong, ok := ctx.Value(unlessLostKey{}).(func(time.Time) bool)
	return ok && wrong(lostAt)
}

// Lost is the answer to a write that WrongSince says is wrong. It is no Failure:
// the store has done what it was asked to.
func Lost() *apierrors.StatusError {
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Code: http.StatusServiceUnavailable, Reason: metav1.StatusReasonServiceUnavailable,
		Message: "the database has lost its last changes, and with them perhaps what this change goes by",
		Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: causeLost}}},
	}}
}

// IsLost says whether err, from a client of this package's Config, is Lost.
func IsLost(err error) bool { return apierrors.HasStatusCause(err, causeLost) }

// UnavailableMessage tells people who ask meshi for something that its
// store failed. The reason is for the log: it may name files.
const UnavailableMessage = "meshi's database does not answer, or cannot store anything, at the moment; meshi's log says why. Try again later"

// UnknownMessage is that for a change of which nobody knows whether it was
// stored (Unknown).
const UnknownMessage = "meshi's database did not say whether it stored the change, so it may be there or not; meshi's log says why. Look before you try again"

// Failure is the answer of a store that failed itself: nothing is wrong
// with the request. code is 503 for what may pass, else 500.
func Failure(code int32, message string) *apierrors.StatusError {
	reason := metav1.StatusReasonInternalError
	if code == http.StatusServiceUnavailable {
		reason = metav1.StatusReasonServiceUnavailable
	}
	return &apierrors.StatusError{ErrStatus: metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure, Code: code, Reason: reason, Message: message,
		Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: causeStoreFailed}}},
	}}
}

// Unknown is the Failure of a write that may be stored, or not.
func Unknown(message string) *apierrors.StatusError {
	err := Failure(http.StatusServiceUnavailable, message)
	err.ErrStatus.Details.Causes = append(err.ErrStatus.Details.Causes, metav1.StatusCause{Type: causeEndUnknown})
	return err
}

// Unreadable is the Failure of a store that answers, and has the object, but
// cannot open it: it is damaged, or its key is missing here.
func Unreadable(code int32, message string) *apierrors.StatusError {
	err := Failure(code, message)
	err.ErrStatus.Details.Causes = append(err.ErrStatus.Details.Causes, metav1.StatusCause{Type: causeUnreadable})
	return err
}

// IsUnreadable says whether err, from a client of this package's Config, is an
// Unreadable. Another Failure may be that of a store that is away for a moment.
func IsUnreadable(err error) bool { return apierrors.HasStatusCause(err, causeUnreadable) }

// IsUnknown says whether err, from a client of this package's Config, leaves
// it open whether a change was stored: it is an Unknown, or that of a request
// for a change that ended before the store had an answer, by its time or by
// its caller. Who undoes something after an error must not do it then.
func IsUnknown(err error) bool {
	ended := unanswered(err)
	return apierrors.HasStatusCause(err, causeEndUnknown) || ended != nil && ended.Op != "Get"
}

// MayBeStored says whether the change that ended with err may be stored all
// the same, in a store of this process (IsUnknown) or in a cluster: an API
// server that failed, or whose answer did not come, may have stored it before
// that. It is false for every refusal. It is also true for a change that was
// never sent, so who has to know looks whether it is there.
func MayBeStored(err error) bool {
	var answer apierrors.APIStatus
	switch {
	case err == nil:
		return false
	case IsUnknown(err):
		return true
	case apierrors.HasStatusCause(err, causeStoreFailed), IsLost(err):
		return false
	case errors.As(err, &answer):
		code := answer.Status().Code
		return code < http.StatusBadRequest || code >= http.StatusInternalServerError || code == http.StatusRequestTimeout
	}
	return true
}

// FailureMessage is what people are told about err, for which IsFailure is
// true. Of a request whose time was over it does not say more than that the
// database does not answer. So a store that has more to say answers before
// that (sqlstore's Store.limited).
func FailureMessage(err error) string {
	if apierrors.HasStatusCause(err, causeEndUnknown) {
		return UnknownMessage
	}
	return UnavailableMessage
}

// IsFailure says whether err, from a client of this package's Config, is
// a Failure, or a request whose time was over before the store had an
// answer. One that its caller cancelled is neither. It is false for every
// error of a cluster's API server.
func IsFailure(err error) bool {
	ended := unanswered(err)
	return apierrors.HasStatusCause(err, causeStoreFailed) || ended != nil && ended.Timeout()
}

// unanswered is the part of err that says that a request to a Server ended
// before it had an answer, or nil. net/http makes it of what RoundTrip
// returns.
func unanswered(err error) *url.Error {
	var ended *url.Error
	if errors.As(err, &ended) && strings.HasPrefix(ended.URL, host) {
		return ended
	}
	return nil
}

// answerFailure writes a Failure.
func answerFailure(w http.ResponseWriter, code int32, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(code))
	st := Failure(code, message).Status()
	_ = json.NewEncoder(w).Encode(&st) // into memory: it does not fail
}
