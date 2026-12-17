// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kjson "sigs.k8s.io/json"
)

// builtinKinds are the kinds of Kubernetes itself that meshi uses. They
// have no CRD, and the API server's rules for them are not in a library:
// what matters for meshi is written out here.
//
// The API server shows one event under both of its groups. Here the two
// are kinds of their own: the recorder of the controllers writes
// events.k8s.io, the leader election the older core events, and nothing
// reads one through the other.
func builtinKinds() []*kind {
	return []*kind{
		{
			gvk: corev1.SchemeGroupVersion.WithKind("Secret"), resource: "secrets", namespaced: true, sealed: true,
			rules: typedRules[corev1.Secret]{defaults: defaultSecret, create: validateSecret, update: validateSecretUpdate},
		},
		{
			gvk: corev1.SchemeGroupVersion.WithKind("Event"), resource: "events", namespaced: true, expires: true,
			rules: typedRules[corev1.Event]{create: validateCoreEvent},
		},
		{
			gvk: eventsv1.SchemeGroupVersion.WithKind("Event"), resource: "events", namespaced: true, expires: true,
			rules: typedRules[eventsv1.Event]{create: validateEvent, update: validateEventUpdate},
		},
		{
			gvk: coordinationv1.SchemeGroupVersion.WithKind("Lease"), resource: "leases", namespaced: true, updatesNeedVersion: true,
			rules: typedRules[coordinationv1.Lease]{create: validateLease},
		},
	}
}

// typedRules are the rules of a kind that has a Go type and no schema:
// the type says which fields there are.
type typedRules[T any] struct {
	// defaults fills in what a client left out; nil when there is nothing.
	defaults func(o *T)
	// create checks an object by itself, new or changed.
	create func(o *T) field.ErrorList
	// update checks what a change may not do; nil allows every change.
	update func(o, old *T) field.ErrorList
}

func (r typedRules[T]) decode(o *unstructured.Unstructured) ([]string, error) {
	b, err := json.Marshal(o.Object)
	if err != nil {
		return nil, err
	}
	var typed T
	strict, err := kjson.UnmarshalStrict(b, &typed)
	if err != nil {
		return nil, err
	}
	if r.defaults != nil {
		r.defaults(&typed)
	}
	if o.Object, err = runtime.DefaultUnstructuredConverter.ToUnstructured(&typed); err != nil {
		return nil, err
	}
	return fieldPaths(strict), nil
}

// upgrade has nothing to do: these types only gain optional fields.
func (r typedRules[T]) upgrade(*unstructured.Unstructured) {}

func (r typedRules[T]) strategicMerge(doc, patch []byte) ([]byte, error) {
	var typed T
	out, err := strategicpatch.StrategicMergePatch(doc, patch, typed)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	return out, nil
}

func (r typedRules[T]) validateCreate(_ context.Context, o *unstructured.Unstructured) field.ErrorList {
	var typed T
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &typed); err != nil {
		return field.ErrorList{field.InternalError(nil, err)}
	}
	return r.create(&typed)
}

func (r typedRules[T]) validateUpdate(ctx context.Context, o, old *unstructured.Unstructured, _ bool) field.ErrorList {
	errs := r.validateCreate(ctx, o)
	if r.update == nil {
		return errs
	}
	var typed, before T
	if err := errors.Join(
		runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &typed),
		runtime.DefaultUnstructuredConverter.FromUnstructured(old.Object, &before),
	); err != nil {
		return append(errs, field.InternalError(nil, err))
	}
	return append(errs, r.update(&typed, &before)...)
}

// fieldPaths are the paths that the errors of a strict decoding name.
func fieldPaths(errs []error) []string {
	var out []string
	for _, err := range errs {
		var f kjson.FieldError
		if errors.As(err, &f) {
			out = append(out, f.FieldPath())
		}
	}
	return out
}

func defaultSecret(s *corev1.Secret) {
	if len(s.StringData) > 0 && s.Data == nil {
		s.Data = map[string][]byte{}
	}
	for k, v := range s.StringData {
		s.Data[k] = []byte(v)
	}
	s.StringData = nil
	if s.Type == "" {
		s.Type = corev1.SecretTypeOpaque
	}
}

// validateSecret leaves out the rules of the types that meshi does not
// write: service account tokens, the two forms of Docker's configuration,
// and TLS certificates. They are kept like any other type.
func validateSecret(s *corev1.Secret) field.ErrorList {
	var errs field.ErrorList
	data, size := field.NewPath("data"), 0
	for k, v := range s.Data {
		for _, msg := range utilvalidation.IsConfigMapKey(k) {
			errs = append(errs, field.Invalid(data.Key(k), k, msg))
		}
		size += len(v)
	}
	if size > corev1.MaxSecretSize {
		errs = append(errs, field.TooLong(data, "", corev1.MaxSecretSize))
	}
	switch s.Type {
	case corev1.SecretTypeSSHAuth:
		if len(s.Data[corev1.SSHAuthPrivateKey]) == 0 {
			errs = append(errs, field.Required(data.Key(corev1.SSHAuthPrivateKey), ""))
		}
	case corev1.SecretTypeBasicAuth: // one of the two is enough, and may be empty
		_, username := s.Data[corev1.BasicAuthUsernameKey]
		_, password := s.Data[corev1.BasicAuthPasswordKey]
		if !username && !password {
			errs = append(errs, field.Required(data.Key(corev1.BasicAuthUsernameKey), ""), field.Required(data.Key(corev1.BasicAuthPasswordKey), ""))
		}
	}
	return errs
}

func validateSecretUpdate(s, old *corev1.Secret) field.ErrorList {
	errs := apivalidation.ValidateImmutableField(s.Type, old.Type, field.NewPath("type"))
	if old.Immutable == nil || !*old.Immutable {
		return errs
	}
	if s.Immutable == nil || !*s.Immutable {
		errs = append(errs, field.Forbidden(field.NewPath("immutable"), "field is immutable when `immutable` is set"))
	}
	if !equality.Semantic.DeepEqual(s.Data, old.Data) {
		errs = append(errs, field.Forbidden(field.NewPath("data"), "field is immutable when `immutable` is set"))
	}
	return errs
}

// The limits of the API server for events.
const (
	maxEventText = 1024 // note or message
	maxEventWord = 128  // action, reason, reportingInstance
)

// validateCoreEvent checks the one thing the API server asks of an event
// without an eventTime: that it lies next to the object it is about.
func validateCoreEvent(e *corev1.Event) field.ErrorList {
	if e.Namespace == cmp.Or(e.InvolvedObject.Namespace, metav1.NamespaceDefault) {
		return nil
	}
	return field.ErrorList{newEventNamespaceError(e.InvolvedObject.Namespace)}
}

func newEventNamespaceError(object string) *field.Error {
	return field.Invalid(field.NewPath("involvedObject", "namespace"), object, "does not match event.namespace")
}

// validateEvent names the fields as the API server does, which checks
// events of both groups in the core group's form.
func validateEvent(e *eventsv1.Event) field.ErrorList {
	var errs field.ErrorList
	// Only an event about an object without a namespace is bound to one.
	if e.Regarding.Namespace == "" && e.Namespace != metav1.NamespaceDefault && e.Namespace != metav1.NamespaceSystem {
		errs = append(errs, newEventNamespaceError(""))
	}
	if e.EventTime.IsZero() {
		errs = append(errs, field.Required(field.NewPath("eventTime"), ""))
	}
	controller := field.NewPath("reportingController")
	if e.ReportingController == "" {
		errs = append(errs, field.Required(controller, ""))
	}
	for _, msg := range utilvalidation.IsQualifiedName(e.ReportingController) {
		errs = append(errs, field.Invalid(controller, e.ReportingController, msg))
	}
	errs = append(errs, validateEventWord("reportingInstance", e.ReportingInstance)...)
	errs = append(errs, validateEventWord("action", e.Action)...)
	errs = append(errs, validateEventWord("reason", e.Reason)...)
	if len(e.Note) > maxEventText {
		errs = append(errs, field.Invalid(field.NewPath("message"), "", fmt.Sprintf("can have at most %d characters", maxEventText)))
	}
	if !slices.Contains([]string{corev1.EventTypeNormal, corev1.EventTypeWarning}, e.Type) {
		errs = append(errs, field.Invalid(field.NewPath("type"), "", fmt.Sprintf("has invalid value: %v", e.Type)))
	}
	return errs
}

func validateEventWord(name, value string) field.ErrorList {
	switch {
	case value == "":
		return field.ErrorList{field.Required(field.NewPath(name), "")}
	case len(value) > maxEventWord:
		return field.ErrorList{field.Invalid(field.NewPath(name), "", fmt.Sprintf("can have at most %d characters", maxEventWord))}
	}
	return nil
}

// validateEventUpdate allows changes to the series and the metadata only:
// the recorder counts repetitions so.
func validateEventUpdate(e, old *eventsv1.Event) field.ErrorList {
	var errs field.ErrorList
	for _, f := range []struct {
		name     string
		new, old any
	}{
		{"involvedObject", e.Regarding, old.Regarding},
		{"related", e.Related, old.Related},
		{"reason", e.Reason, old.Reason},
		{"message", e.Note, old.Note},
		{"type", e.Type, old.Type},
		{"action", e.Action, old.Action},
		{"reportingController", e.ReportingController, old.ReportingController},
		{"reportingInstance", e.ReportingInstance, old.ReportingInstance},
	} {
		errs = append(errs, apivalidation.ValidateImmutableField(f.new, f.old, field.NewPath(f.name))...)
	}
	return errs
}

func validateLease(l *coordinationv1.Lease) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")
	if d := l.Spec.LeaseDurationSeconds; d != nil && *d <= 0 {
		errs = append(errs, field.Invalid(spec.Child("leaseDurationSeconds"), *d, "must be greater than 0"))
	}
	if n := l.Spec.LeaseTransitions; n != nil && *n < 0 {
		errs = append(errs, field.Invalid(spec.Child("leaseTransitions"), *n, "must be greater than or equal to 0"))
	}
	return errs
}
