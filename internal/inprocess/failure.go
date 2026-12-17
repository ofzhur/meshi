// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inprocess

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// causeStoreFailed marks the answers of Failure. A Kubernetes client
// turns an answer into an error that keeps the causes of its status, and
// an API server never sends this one.
const causeStoreFailed metav1.CauseType = "StoreFailed"

// UnavailableMessage tells people who ask meshi for something that its
// store failed. The reason is for the log: it may name files.
const UnavailableMessage = "meshi's database does not answer, or cannot store anything, at the moment; meshi's log says why. Try again later"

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

// IsFailure says whether err, from a client of this package's Config, is
// a Failure, or a request whose time was over before the store had an
// answer. One that its caller cancelled is neither. It is false for every
// error of a cluster's API server.
func IsFailure(err error) bool {
	var late *url.Error // which net/http makes of what RoundTrip returns
	return apierrors.HasStatusCause(err, causeStoreFailed) ||
		errors.As(err, &late) && late.Timeout() && strings.HasPrefix(late.URL, host)
}

// answerFailure writes a Failure.
func answerFailure(w http.ResponseWriter, code int32, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(int(code))
	st := Failure(code, message).Status()
	_ = json.NewEncoder(w).Encode(&st) // into memory: it does not fail
}
