// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hostsecret

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/secrets"
)

const (
	hostName = "robot-main-2345678"
	name     = hostName + "-install"
	hostUID  = "uid-of-the-host"
	// planted is a value of a Secret, which no error may hold.
	planted = "Planted-Value-7Qx"
)

func host() *v1alpha1.MeshiHost {
	return &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: hostName, UID: hostUID}}
}

// made is the Secret as meshi makes it for the host, changed.
func made(change ...func(*corev1.Secret)) *corev1.Secret {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: Labels(host()), OwnerReferences: []metav1.OwnerReference{
		{APIVersion: v1alpha1.GroupVersion.String(), Kind: "MeshiHost", Name: hostName, UID: hostUID},
	}}}
	for _, f := range change {
		f(sec)
	}
	return sec
}

// TestWhose: whose a Secret of a fixed name is, and so whether meshi writes
// over it.
func TestWhose(t *testing.T) {
	for _, tt := range []struct {
		name                       string
		sec                        *corev1.Secret
		managed, leftover, refused bool
	}{
		{name: "no Secret"},
		{name: "meshi's", sec: made(), managed: true},
		{name: "an earlier host's", sec: made(func(s *corev1.Secret) { s.OwnerReferences[0].UID = "an-earlier-one" }), leftover: true},
		{name: "an earlier host's and this one's", sec: made(func(s *corev1.Secret) {
			s.OwnerReferences = append([]metav1.OwnerReference{s.OwnerReferences[0]}, s.OwnerReferences...)
			s.OwnerReferences[0].UID = "an-earlier-one"
		}), managed: true},
		{name: "without an owner", sec: made(func(s *corev1.Secret) { s.OwnerReferences = nil }), leftover: true},
		{name: "an account with the UID owns it", sec: made(func(s *corev1.Secret) { s.OwnerReferences[0].Kind = "MeshiAccount" }), leftover: true},
		{name: "made by hand", sec: made(func(s *corev1.Secret) { s.Labels, s.OwnerReferences = nil, nil }), refused: true},
		{name: "the owner alone", sec: made(func(s *corev1.Secret) { s.Labels = nil }), refused: true},
		{name: "without managed-by", sec: made(func(s *corev1.Secret) { delete(s.Labels, v1alpha1.LabelManagedBy) }), refused: true},
		{name: "another host's label", sec: made(func(s *corev1.Secret) { s.Labels[v1alpha1.LabelHost] = "robot-main-1" }), refused: true},
		{name: "one meshi writes for itself", sec: made(func(s *corev1.Secret) { s.Labels[secrets.LabelSystemSecret] = "true" }), refused: true},
		{name: "another name", sec: made(func(s *corev1.Secret) { s.Name = hostName + "-login" }), refused: true},
		{name: "another namespace's", sec: made(func(s *corev1.Secret) { s.Namespace = "team-a" }), refused: true},
	} {
		if got := Managed(tt.sec, host(), name); got != tt.managed {
			t.Errorf("%s: managed %v", tt.name, got)
		}
		if got := Leftover(tt.sec, host(), name); got != tt.leftover {
			t.Errorf("%s: a leftover %v", tt.name, got)
		}
		if err := Check(tt.sec, host(), name); tt.refused != errors.Is(err, ErrNotManaged) || !tt.refused && err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	const why = "the Secret " + name + " was not made by meshi: change it there, or delete it"
	if err := NotManaged(name); err.Error() != why || !errors.Is(err, ErrNotManaged) {
		t.Errorf("made by hand: %v", err)
	}
}

// TestQuiet: an answer that may quote the Secret loses its words, and every
// other one stays, as whoever asks goes by it.
func TestQuiet(t *testing.T) {
	kind, resource := schema.GroupKind{Kind: "Secret"}, schema.GroupResource{Resource: "secrets"}
	answer := func(code int32, reason metav1.StatusReason, message string) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: code, Reason: reason, Message: message}}
	}
	const (
		denied = `admission webhook "secrets.example.com" denied the request: ` + planted
		failed = `failed calling webhook "secrets.example.com": failed to call webhook: an error on the server ("cannot handle ` + planted + `") has prevented the request from succeeding`
	)
	for _, tt := range []struct {
		err  error
		want string
	}{
		{apierrors.NewInvalid(kind, name, field.ErrorList{field.Invalid(field.NewPath("data"), planted, "is too long")}), "the API server refused it (Invalid)"},
		{apierrors.NewBadRequest("cannot decode " + planted), "the API server refused it (BadRequest)"},
		{fmt.Errorf("creating: %w", apierrors.NewBadRequest(planted)), "the API server refused it (BadRequest)"},
		{answer(http.StatusBadRequest, "", "no: "+planted), "the API server refused it (HTTP 400)"},
		{answer(http.StatusUnprocessableEntity, "", "no: "+planted), "the API server refused it (HTTP 422)"},
		{apierrors.NewForbidden(resource, name, errors.New(denied)), "the API server refused it (Forbidden)"},
		{apierrors.NewForbidden(resource, name, errors.New("ValidatingAdmissionPolicy 'secrets' with binding 'all' denied request: "+planted)), "the API server refused it (Forbidden)"},
		// a webhook chooses the status and the reason, and many write their text
		// into the reason
		{answer(http.StatusConflict, metav1.StatusReasonConflict, denied), "the API server refused it (Conflict)"},
		{answer(http.StatusForbidden, planted, denied), "the API server refused it (HTTP 403)"},
		{answer(http.StatusInternalServerError, "", denied), "the API server refused it (HTTP 500)"},
		// one that fails is quoted by the API server, and what one made of the
		// Secret is as well
		{apierrors.NewInternalError(errors.New(failed)), "the API server refused it (InternalError)"},
		{apierrors.NewInternalError(errors.New("cannot apply the patch to " + planted)), "the API server refused it (InternalError)"},
	} {
		if got := Quiet(tt.err); got.Error() != tt.want || strings.Contains(got.Error(), planted) {
			t.Errorf("%v: %v", tt.want, got)
		}
	}
	for _, err := range []error{errors.New("no route to host"), apierrors.NewAlreadyExists(resource, name), apierrors.NewConflict(resource, name, errors.New("changed")), apierrors.NewTimeoutError("slow", 1),
		apierrors.NewForbidden(resource, name, errors.New(`User "meshi" cannot create resource "secrets"`)), apierrors.NewServiceUnavailable("away"),
		apierrors.NewRequestEntityTooLargeError("limit is 3145728"), inprocess.Failure(http.StatusInternalServerError, "the disk is full"), inprocess.Lost()} {
		if got := Quiet(err); got != err { //nolint:errorlint // (the same one)
			t.Errorf("%v became %v", err, got)
		}
	}
}
