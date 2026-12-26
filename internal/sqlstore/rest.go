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
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// maxRequestSize is the most the body of a request may have, as for an API
// server.
const maxRequestSize = 3 << 20

// endpoint answers the requests of one client configuration, in the REST
// protocol of the Kubernetes API.
type endpoint struct {
	store *Store
	// fieldManager is the writer's name when the request has none.
	fieldManager string
}

// request is one request for objects.
type request struct {
	*http.Request
	query url.Values
	kind  *kind
	// namespace is empty for all namespaces, name for all names.
	namespace, name string
	sub             string
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a := accessWrite
	if r.Method == http.MethodGet {
		a = accessRead
	}
	if !isWatch(r) { // which lasts as long as its client likes
		defer e.store.metrics.observe(a, time.Now())
		ctx, cancel := e.store.limited(r.Context(), a)
		defer cancel()
		r = r.WithContext(ctx)
	}
	if err := e.serve(w, r); err != nil {
		st := e.store.status(a, err)
		writeJSON(w, int(st.Code), &st)
	}
}

// isWatch says whether r asks for a watch.
func isWatch(r *http.Request) bool {
	return r.Method == http.MethodGet && isTrue(r.URL.Query().Get("watch"))
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", runtime.ContentTypeJSON)
	w.WriteHeader(code)
	// The client is in this process: what fails here is its going away.
	_ = json.NewEncoder(w).Encode(v)
}

// serve answers r, or returns an error before it has written anything.
func (e *endpoint) serve(w http.ResponseWriter, r *http.Request) error {
	// Not every request would find out by itself that the database is another
	// meshi's now: a GET of an object that is there reads nothing else.
	if e.store.over.Err() != nil {
		return context.Cause(e.store.over)
	}
	gv, rest, ok := splitPath(r.URL.Path)
	if !ok {
		return apierrors.NewNotFound(schema.GroupResource{}, r.URL.Path)
	}
	if len(rest) == 0 {
		return e.serveDiscovery(w, r, gv)
	}
	req, err := e.parse(r, gv, rest)
	if err != nil {
		return err
	}
	switch {
	case r.Method == http.MethodGet && req.name != "":
		return e.get(w, req)
	case isWatch(r):
		return e.watch(w, req)
	case r.Method == http.MethodGet:
		return e.list(w, req)
	case r.Method == http.MethodPost && req.name == "":
		return e.create(w, req)
	case r.Method == http.MethodPut && req.name != "":
		return e.update(w, req)
	case r.Method == http.MethodPatch && req.name != "":
		return e.patch(w, req)
	case r.Method == http.MethodDelete && req.sub == "":
		return e.delete(w, req)
	}
	return apierrors.NewMethodNotSupported(req.kind.groupResource(), strings.ToLower(r.Method))
}

// splitPath splits the path of a request, /api/<version>/... or
// /apis/<group>/<version>/..., into the group version and what follows.
// The paths of the discovery have less: they leave the version, or the
// group too, empty.
func splitPath(path string) (gv schema.GroupVersion, rest []string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	prefix, parts := parts[0], parts[1:]
	switch {
	case prefix == "apis" && len(parts) > 0:
		gv.Group, parts = parts[0], parts[1:]
	case prefix != "api" && prefix != "apis":
		return gv, nil, false
	}
	if len(parts) > 0 {
		gv.Version, parts = parts[0], parts[1:]
	}
	return gv, parts, true
}

// parse finds what the rest of a path names:
// [namespaces/<namespace>/]<resource>[/<name>[/<subresource>]].
func (e *endpoint) parse(r *http.Request, gv schema.GroupVersion, rest []string) (*request, error) {
	req := &request{Request: r, query: r.URL.Query()}
	if rest[0] == "namespaces" && len(rest) > 2 {
		req.namespace, rest = rest[1], rest[2:]
	}
	gr := schema.GroupResource{Group: gv.Group, Resource: rest[0]}
	if req.kind = e.store.kinds.find(gv, rest[0]); req.kind == nil || len(rest) > 3 {
		return nil, apierrors.NewNotFound(gr, strings.Join(rest[1:], "/"))
	}
	if len(rest) > 1 {
		req.name = rest[1]
	}
	if len(rest) > 2 {
		req.sub = rest[2]
	}
	if !req.kind.hasSubresource(req.sub) {
		return nil, apierrors.NewNotFound(gr, req.name+"/"+req.sub)
	}
	if req.kind.namespaced && req.namespace == "" && (req.name != "" || r.Method == http.MethodPost) {
		return nil, apierrors.NewBadRequest("an empty namespace may not be set when a resource name is provided, or during creation")
	}
	return req, nil
}

// isTrue reads a query parameter as the API server does: present and not
// false.
func isTrue(v string) bool { return v != "" && v != "false" && v != "0" }

// writeObject answers with an object.
func writeObject(w http.ResponseWriter, code int, r *record) error {
	writeJSON(w, code, r.object.Object)
	return nil
}

func (e *endpoint) get(w http.ResponseWriter, req *request) error {
	r, err := e.store.get(req.Context(), e.store.readers, req.kind, req.namespace, req.name)
	if apierrors.IsNotFound(err) {
		// While a backup is put back into a database on a server, its tables are
		// there before their rows. A transaction asks for that as it begins.
		err = e.store.read(req.Context(), func(tx snapshot) (err error) {
			r, err = e.store.get(req.Context(), tx, req.kind, req.namespace, req.name)
			return err
		})
	}
	if err != nil {
		return err
	}
	return writeObject(w, http.StatusOK, r)
}

// list answers with every selected object. The limit of a request is not
// kept: the API allows a server to return everything at once, without a
// token to continue with.
func (e *endpoint) list(w http.ResponseWriter, req *request) error {
	sel, err := parseSelection(req.kind, req.query.Get("labelSelector"), req.query.Get("fieldSelector"))
	if err != nil {
		return err
	}
	var records []*record
	var rev int64
	if err := e.store.read(req.Context(), func(tx snapshot) error {
		at, err := tx.at(req.Context())
		if err != nil {
			return err
		}
		rev = at.rev
		if err := checkListOptions(req.query, rev); err != nil {
			return err
		}
		records, err = e.store.list(req.Context(), tx, req.kind, req.namespace)
		return err
	}); err != nil {
		return err
	}
	records = sel.selected(records)
	items := make([]map[string]any, len(records))
	for i, r := range records {
		items[i] = r.object.Object
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"kind":       req.kind.gvk.Kind + "List",
		"apiVersion": req.kind.gvk.GroupVersion().String(),
		"metadata":   map[string]any{"resourceVersion": strconv.FormatInt(rev, 10)},
		"items":      items,
	})
	return nil
}

// checkListOptions refuses what a list here cannot do. It always has the
// newest state, rev, which is what a resourceVersion asks for at least.
func checkListOptions(q url.Values, rev int64) error {
	if q.Get("continue") != "" {
		return apierrors.NewBadRequest("the store has no lists in parts: continue is not supported")
	}
	if q.Get("resourceVersionMatch") == string(metav1.ResourceVersionMatchExact) {
		return apierrors.NewBadRequest("the store keeps the newest state only: resourceVersionMatch=Exact is not supported")
	}
	since, err := parseRevision(q.Get("resourceVersion"))
	if err != nil {
		return err
	}
	if since > rev {
		err := apierrors.NewTimeoutError(fmt.Sprintf("Too large resource version: %d, current: %d", since, rev), 1)
		err.ErrStatus.Details.Causes = []metav1.StatusCause{{
			Type: metav1.CauseTypeResourceVersionTooLarge, Message: "Too large resource version",
		}}
		return err
	}
	return nil
}

// parseRevision reads the resourceVersion of a list or a watch; none is 0.
func parseRevision(v string) (int64, error) {
	if v == "" {
		return 0, nil
	}
	rev, err := strconv.ParseInt(v, 10, 64)
	if err != nil || rev < 0 {
		return 0, apierrors.NewBadRequest(fmt.Sprintf("invalid resource version %q", v))
	}
	return rev, nil
}

// writeParams are the query parameters of a write.
type writeParams struct {
	writeOptions
	// fieldValidation says what to do with unknown fields: refuse them
	// (Strict), warn (Warn, and when it is empty), or neither (Ignore).
	// They are never stored.
	fieldValidation string
}

// writeParams reads the parameters of a create, an update or a patch.
func (e *endpoint) writeParams(req *request) (writeParams, error) {
	opts := metav1.UpdateOptions{
		DryRun:          req.query["dryRun"],
		FieldManager:    req.query.Get("fieldManager"),
		FieldValidation: req.query.Get("fieldValidation"),
	}
	if errs := metav1validation.ValidateUpdateOptions(&opts); len(errs) > 0 {
		return writeParams{}, apierrors.NewInvalid(schema.GroupKind{Group: metav1.GroupName, Kind: "UpdateOptions"}, "", errs)
	}
	return writeParams{
		writeOptions:    writeOptions{manager: cmp.Or(opts.FieldManager, e.fieldManager), dryRun: len(opts.DryRun) > 0},
		fieldValidation: opts.FieldValidation,
	}, nil
}

// body reads the body of a request.
func (req *request) body(w http.ResponseWriter) ([]byte, error) {
	if req.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxRequestSize))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, apierrors.NewRequestEntityTooLargeError(fmt.Sprintf("limit is %d", maxRequestSize))
	case err != nil:
		return nil, apierrors.NewBadRequest(fmt.Sprintf("reading the request: %v", err))
	}
	return b, nil
}

// mediaType is the request's Content-Type without its parameters.
func (req *request) mediaType() string {
	t, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if err != nil {
		return ""
	}
	return t
}

// object reads the object in the body of a create or an update.
func (req *request) object(w http.ResponseWriter, p writeParams) (*unstructured.Unstructured, error) {
	if t := req.mediaType(); t != "" && t != runtime.ContentTypeJSON {
		return nil, newUnsupportedType(runtime.ContentTypeJSON)
	}
	b, err := req.body(w)
	if err != nil {
		return nil, err
	}
	o := &unstructured.Unstructured{}
	if err := unmarshalObject(b, &o.Object); err != nil {
		return nil, apierrors.NewBadRequest(fmt.Sprintf("%s in version %q cannot be handled as a %s: %v", req.kind.gvk.Kind, req.kind.gvk.Version, req.kind.gvk.Kind, err))
	}
	if err := decode(w, req.kind, o, p.fieldValidation, func(msg string) error {
		return apierrors.NewBadRequest(fmt.Sprintf("%s in version %q cannot be handled as a %s: %s", req.kind.gvk.Kind, req.kind.gvk.Version, req.kind.gvk.Kind, msg))
	}); err != nil {
		return nil, err
	}
	return o, req.checkNamespace(o)
}

// checkName refuses an object with another name than the request's.
func (req *request) checkName(o *unstructured.Unstructured) error {
	if o.GetName() == req.name {
		return nil
	}
	return apierrors.NewBadRequest(fmt.Sprintf("the name of the object (%s) does not match the name on the URL (%s)", o.GetName(), req.name))
}

// checkNamespace refuses an object of another namespace than the
// request's, and gives it that when it has none.
func (req *request) checkNamespace(o *unstructured.Unstructured) error {
	if !req.kind.namespaced {
		o.SetNamespace("")
		return nil
	}
	if ns := o.GetNamespace(); ns != "" && ns != req.namespace {
		return apierrors.NewBadRequest("the namespace of the provided object does not match the namespace sent on the request")
	}
	o.SetNamespace(req.namespace)
	return nil
}

// decode brings o, as a client sent or patched it, into its stored form.
// invalid makes the error that says why it cannot be; what it gets quotes
// no values, so that no Secret ends in an error.
func decode(w http.ResponseWriter, k *kind, o *unstructured.Unstructured, fieldValidation string, invalid func(msg string) error) error {
	switch gvk := o.GroupVersionKind(); {
	case gvk.Empty():
		o.SetGroupVersionKind(k.gvk)
	case gvk != k.gvk:
		return invalid(fmt.Sprintf("the object is a %s, the request is for a %s", gvk, k.gvk))
	}
	unknown, err := k.rules.decode(o)
	if err != nil {
		if k.sealed {
			return invalid("a field has the wrong type")
		}
		return invalid(err.Error())
	}
	if len(unknown) == 0 || fieldValidation == metav1.FieldValidationIgnore {
		return nil
	}
	var strict []error
	for _, path := range unknown {
		strict = append(strict, fmt.Errorf("unknown field %q", path))
	}
	if fieldValidation == metav1.FieldValidationStrict {
		return invalid(runtime.NewStrictDecodingError(strict).Error())
	}
	for _, err := range strict {
		if h, err := utilnet.NewWarningHeader(299, "-", err.Error()); err == nil {
			w.Header().Add("Warning", h)
		}
	}
	return nil
}

func (e *endpoint) create(w http.ResponseWriter, req *request) error {
	p, err := e.writeParams(req)
	if err != nil {
		return err
	}
	o, err := req.object(w, p)
	if err != nil {
		return err
	}
	r, err := e.store.create(req.Context(), req.kind, o, p.writeOptions)
	if err != nil {
		return err
	}
	return writeObject(w, http.StatusCreated, r)
}

func (e *endpoint) update(w http.ResponseWriter, req *request) error {
	p, err := e.writeParams(req)
	if err != nil {
		return err
	}
	o, err := req.object(w, p)
	if err != nil {
		return err
	}
	if err := req.checkName(o); err != nil {
		return err
	}
	r, err := e.store.update(req.Context(), req.kind, req.namespace, req.name, change{
		writeOptions: p.writeOptions, sub: req.sub, uid: o.GetUID(),
		next: func(*unstructured.Unstructured) (*unstructured.Unstructured, error) { return o.DeepCopy(), nil },
	})
	if err != nil {
		return err
	}
	return writeObject(w, http.StatusOK, r)
}

func (e *endpoint) patch(w http.ResponseWriter, req *request) error {
	p, err := e.writeParams(req)
	if err != nil {
		return err
	}
	patch, err := req.body(w)
	if err != nil {
		return err
	}
	next := func(stored *unstructured.Unstructured) (*unstructured.Unstructured, error) {
		o, err := applyPatch(req.kind, stored, types.PatchType(req.mediaType()), patch)
		if err != nil {
			return nil, err
		}
		w.Header().Del("Warning") // of an attempt that lost the race
		if err := decode(w, req.kind, o, p.fieldValidation, func(msg string) error {
			return apierrors.NewInvalid(schema.GroupKind{}, "", field.ErrorList{field.Invalid(field.NewPath("patch"), "", msg)})
		}); err != nil {
			return nil, err
		}
		return o, errors.Join(req.checkName(o), req.checkNamespace(o))
	}
	r, err := e.store.update(req.Context(), req.kind, req.namespace, req.name, change{writeOptions: p.writeOptions, sub: req.sub, next: next})
	if err != nil {
		return err
	}
	return writeObject(w, http.StatusOK, r)
}

// delete deletes one object, or all that the selectors match.
func (e *endpoint) delete(w http.ResponseWriter, req *request) error {
	opts, err := req.deleteOptions(w)
	if err != nil {
		return err
	}
	var p metav1.Preconditions
	if opts.Preconditions != nil {
		p = *opts.Preconditions
	}
	dryRun := len(opts.DryRun) > 0
	if req.name == "" {
		err = e.deleteSelected(req, p, dryRun)
	} else {
		_, err = e.store.remove(req.Context(), req.kind, req.namespace, req.name, p, dryRun)
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, &metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess})
	return nil
}

func (e *endpoint) deleteSelected(req *request, p metav1.Preconditions, dryRun bool) error {
	sel, err := parseSelection(req.kind, req.query.Get("labelSelector"), req.query.Get("fieldSelector"))
	if err != nil {
		return err
	}
	records, err := e.store.list(req.Context(), e.store.readers, req.kind, req.namespace)
	if err != nil {
		return err
	}
	for _, r := range sel.selected(records) {
		if _, err := e.store.remove(req.Context(), req.kind, r.namespace, r.name, p, dryRun); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// deleteOptions reads the options of a delete from its body and its query.
func (req *request) deleteOptions(w http.ResponseWriter) (*metav1.DeleteOptions, error) {
	b, err := req.body(w)
	if err != nil {
		return nil, err
	}
	opts := &metav1.DeleteOptions{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, opts); err != nil {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("the options of the delete: %v", err))
		}
	}
	if d := req.query["dryRun"]; len(d) > 0 {
		opts.DryRun = d
	}
	if v := metav1.DeletionPropagation(req.query.Get("propagationPolicy")); v != "" {
		opts.PropagationPolicy = &v
	}
	errs := metav1validation.ValidateDeleteOptions(opts)
	// Dependents go with their owner, at once. Neither the other order
	// (Foreground) nor leaving them (Orphan) is possible.
	if v := opts.PropagationPolicy; len(errs) == 0 && v != nil && *v != metav1.DeletePropagationBackground {
		errs = append(errs, field.NotSupported(field.NewPath("propagationPolicy"), *v, []metav1.DeletionPropagation{metav1.DeletePropagationBackground}))
	}
	if v := opts.OrphanDependents; v != nil && *v {
		errs = append(errs, field.Forbidden(field.NewPath("orphanDependents"), "the store deletes dependents with their owner"))
	}
	if len(errs) > 0 {
		return nil, apierrors.NewInvalid(schema.GroupKind{Group: metav1.GroupName, Kind: "DeleteOptions"}, "", errs)
	}
	return opts, nil
}

// watch streams the changes after the request's resourceVersion until the
// request ends, its timeout passes, or an error, which is the last event.
func (e *endpoint) watch(w http.ResponseWriter, req *request) error {
	q := req.query
	if q.Has("sendInitialEvents") {
		// The answer of an API server without the feature WatchList. The
		// clients list instead.
		return apierrors.NewInvalid(schema.GroupKind{Group: metav1.GroupName, Kind: "ListOptions"}, "", field.ErrorList{
			field.Forbidden(field.NewPath("sendInitialEvents"), "sendInitialEvents is forbidden for watch unless the WatchList feature gate is enabled"),
		})
	}
	sel, err := parseSelection(req.kind, q.Get("labelSelector"), q.Get("fieldSelector"))
	if err != nil {
		return err
	}
	since, err := parseRevision(q.Get("resourceVersion"))
	if err != nil {
		return err
	}
	ctx := req.Context()
	if n, err := strconv.Atoi(q.Get("timeoutSeconds")); err == nil && n > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(n)*time.Second)
		defer cancel()
	}
	w.Header().Set("Content-Type", runtime.ContentTypeJSON)
	stream := &eventStream{w: w, enc: json.NewEncoder(w)}
	stream.flush()
	e.store.follow(ctx, newFeed(e.store, req.kind, req.namespace, sel, since), stream)
	return nil
}
