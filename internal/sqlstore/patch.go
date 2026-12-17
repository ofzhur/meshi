// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"encoding/json"
	"net/http"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// applyPatch is the object o with a patch applied, before the kind's
// rules see it. The libraries are those of the API server.
func applyPatch(k *kind, o *unstructured.Unstructured, typ types.PatchType, patch []byte) (*unstructured.Unstructured, error) {
	doc, err := json.Marshal(o.Object)
	if err != nil {
		return nil, err
	}
	var patched []byte
	switch typ {
	case types.JSONPatchType:
		patched, err = applyJSONPatch(doc, patch)
	case types.MergePatchType:
		if patched, err = jsonpatch.MergePatch(doc, patch); err != nil {
			err = apierrors.NewBadRequest(err.Error())
		}
	case types.StrategicMergePatchType:
		if k.sealed {
			// The library's errors quote the object. No client in meshi
			// sends such a patch of a Secret.
			return nil, newUnsupportedPatch()
		}
		patched, err = k.rules.strategicMerge(doc, patch)
	default: // application/apply-patch+yaml: server-side apply
		err = newUnsupportedPatch()
	}
	if err != nil {
		return nil, err
	}
	out := &unstructured.Unstructured{}
	if err := unmarshalObject(patched, &out.Object); err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	return out, nil
}

// applyJSONPatch applies an RFC 6902 patch. One that cannot be applied to
// this object, for example because a test fails, is a 422.
func applyJSONPatch(doc, patch []byte) ([]byte, error) {
	ops, err := jsonpatch.DecodePatch(patch)
	if err != nil {
		return nil, apierrors.NewBadRequest(err.Error())
	}
	out, err := ops.Apply(doc)
	if err != nil {
		return nil, &apierrors.StatusError{ErrStatus: metav1.Status{
			Status: metav1.StatusFailure, Code: http.StatusUnprocessableEntity, Reason: metav1.StatusReasonInvalid, Message: err.Error(),
		}}
	}
	return out, nil
}
