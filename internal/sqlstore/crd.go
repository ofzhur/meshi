// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/objectmeta"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/common"
	"sigs.k8s.io/yaml"
)

// crdFile is one CRD and where it came from.
type crdFile struct {
	path string
	crd  apiextensionsv1.CustomResourceDefinition
}

// readCRDs reads every file of fsys as a CRD, in the order of their
// paths.
func readCRDs(fsys fs.FS) ([]crdFile, error) {
	var out []crdFile
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		f := crdFile{path: path}
		if err := yaml.UnmarshalStrict(b, &f.crd); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, f)
		return nil
	})
	return out, err
}

// newCustomKind makes the kind a CRD defines. The store serves one
// version of it, the one the CRD stores.
func newCustomKind(crd *apiextensionsv1.CustomResourceDefinition) (*kind, error) {
	v, err := storedVersion(crd)
	if err != nil {
		return nil, err
	}
	r, err := newCustomRules(v.Schema.OpenAPIV3Schema)
	if err != nil {
		return nil, fmt.Errorf("the schema of %s: %w", crd.Name, err)
	}
	k := &kind{
		gvk:                schema.GroupVersionKind{Group: crd.Spec.Group, Version: v.Name, Kind: crd.Spec.Names.Kind},
		resource:           crd.Spec.Names.Plural,
		namespaced:         crd.Spec.Scope == apiextensionsv1.NamespaceScoped,
		status:             v.Subresources != nil && v.Subresources.Status != nil,
		generation:         true,
		updatesNeedVersion: true,
		selectable:         map[string][]string{},
		rules:              r,
	}
	for _, f := range v.SelectableFields {
		// A CRD's selectable fields are simple paths (.spec.accountRef.name):
		// the API server refuses a CRD with others.
		name := strings.TrimPrefix(f.JSONPath, ".")
		k.selectable[name] = strings.Split(name, ".")
	}
	return k, nil
}

// storedVersion is the version of the CRD that is stored, with its
// schema.
func storedVersion(crd *apiextensionsv1.CustomResourceDefinition) (*apiextensionsv1.CustomResourceDefinitionVersion, error) {
	for i := range crd.Spec.Versions {
		v := &crd.Spec.Versions[i]
		if v.Storage && v.Schema != nil && v.Schema.OpenAPIV3Schema != nil {
			return v, nil
		}
	}
	return nil, fmt.Errorf("the CRD %q has no stored version with a schema", crd.Name)
}

// customRules are the rules of a custom resource: the schema of its CRD,
// applied with the API server's own library. The methods follow the API
// server's customresource strategies
// (apiextensions-apiserver/pkg/registry/customresource).
type customRules struct {
	structural *structuralschema.Structural
	object     validation.SchemaValidator
	// statusOnly checks the status alone; nil when the schema has none.
	statusOnly validation.SchemaValidator
	// expressions are the schema's x-kubernetes-validations; nil when it
	// has none.
	expressions *cel.Validator
}

var _ rules = (*customRules)(nil)

func newCustomRules(props *apiextensionsv1.JSONSchemaProps) (*customRules, error) {
	var in apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(props, &in, nil); err != nil {
		return nil, err
	}
	r := &customRules{}
	var err error
	if r.object, _, err = validation.NewSchemaValidator(&in); err != nil {
		return nil, err
	}
	if st, ok := in.Properties["status"]; ok {
		if r.statusOnly, _, err = validation.NewSchemaValidator(&st); err != nil {
			return nil, err
		}
	}
	if r.structural, err = structuralschema.NewStructural(&in); err != nil {
		return nil, err
	}
	if err := defaulting.PruneDefaults(r.structural); err != nil {
		return nil, err
	}
	r.expressions = cel.NewValidator(r.structural, true, celconfig.PerCallLimit)
	return r, nil
}

// decode does what the API server does with the body of a request before
// anything else looks at it.
func (r *customRules) decode(o *unstructured.Unstructured) ([]string, error) {
	meta, found, unknown, err := objectmeta.GetObjectMetaWithOptions(o.Object, objectmeta.ObjectMetaOptions{ReturnUnknownFieldPaths: true})
	if err != nil {
		return nil, err
	}
	gvk := o.GroupVersionKind()
	unknown = append(unknown, pruning.PruneWithOptions(o.Object, r.structural, true,
		structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})...)
	defaulting.PruneNonNullableNullsWithoutDefaults(o.Object, r.structural)
	coerceErr, more := objectmeta.CoerceWithOptions(nil, o.Object, r.structural, false, objectmeta.CoerceOptions{ReturnUnknownFieldPaths: true})
	if coerceErr != nil {
		return nil, coerceErr
	}
	o.SetGroupVersionKind(gvk)
	if found {
		if err := objectmeta.SetObjectMeta(o.Object, meta); err != nil {
			return nil, err
		}
	}
	defaulting.Default(o.Object, r.structural)
	return append(unknown, more...), nil
}

// upgrade drops what today's schema does not know and fills in its
// defaults, as the API server does with what it reads from etcd. So a
// default that a later CRD adds reaches objects from before it.
func (r *customRules) upgrade(o *unstructured.Unstructured) {
	pruning.Prune(o.Object, r.structural, true)
	defaulting.PruneNonNullableNullsWithoutDefaults(o.Object, r.structural)
	defaulting.Default(o.Object, r.structural)
}

// strategicMerge is refused: a CRD does not say how to merge lists.
func (r *customRules) strategicMerge(_, _ []byte) ([]byte, error) {
	return nil, newUnsupportedPatch()
}

func (r *customRules) validateCreate(ctx context.Context, o *unstructured.Unstructured) field.ErrorList {
	errs := validation.ValidateCustomResource(nil, o.Object, r.object)
	errs = append(errs, objectmeta.Validate(ctx, nil, o.Object, r.structural, false)...)
	errs = append(errs, listtype.ValidateListSetsAndMaps(nil, r.structural, o.Object)...)
	return r.validateExpressions(ctx, errs, o, nil)
}

// validateUpdate does not count an error that old already had in a place
// the change leaves alone (the API server calls it ratcheting). So a
// meshi with stricter CRDs can still write objects from before them.
func (r *customRules) validateUpdate(ctx context.Context, o, old *unstructured.Unstructured, statusOnly bool) field.ErrorList {
	changed := common.NewCorrelatedObject(o.Object, old.Object, &model.Structural{Structural: r.structural})
	var errs field.ErrorList
	if statusOnly {
		if st, ok := o.Object["status"]; ok && r.statusOnly != nil {
			errs = validation.ValidateCustomResourceUpdate(field.NewPath("status"), st, old.Object["status"], r.statusOnly,
				validation.WithRatcheting(changed.Key("status")))
		}
	} else {
		errs = validation.ValidateCustomResourceUpdate(nil, o.Object, old.Object, r.object, validation.WithRatcheting(changed))
		errs = append(errs, objectmeta.Validate(ctx, nil, o.Object, r.structural, false)...)
	}
	if more := listtype.ValidateListSetsAndMaps(nil, r.structural, o.Object); len(more) > 0 &&
		len(listtype.ValidateListSetsAndMaps(nil, r.structural, old.Object)) == 0 {
		errs = append(errs, more...)
	}
	return r.validateExpressions(ctx, errs, o, old, cel.WithRatcheting(changed))
}

// validateExpressions adds the errors of the CEL rules to errs. They do
// not run on an object whose shape is already wrong.
func (r *customRules) validateExpressions(ctx context.Context, errs field.ErrorList, o, old *unstructured.Unstructured, opts ...cel.Option) field.ErrorList {
	if r.expressions == nil {
		return errs
	}
	if blocksExpressions(errs) {
		return append(errs, field.Invalid(nil, nil,
			"some validation rules were not checked because the object was invalid; correct the existing errors to complete validation"))
	}
	var before any // nil, and not a nil map, when there is no old object
	if old != nil {
		before = old.Object
	}
	more, _ := r.expressions.Validate(ctx, nil, r.structural, o.Object, before, celconfig.RuntimeCELCostBudget, opts...)
	return append(errs, more...)
}

// blocksExpressions says whether errs has one of the errors after which
// the API server does not run the CEL rules.
func blocksExpressions(errs field.ErrorList) bool {
	for _, e := range errs {
		switch e.Type {
		case field.ErrorTypeNotSupported, field.ErrorTypeRequired, field.ErrorTypeTooLong, field.ErrorTypeTooMany, field.ErrorTypeTypeInvalid:
			return true
		}
	}
	return false
}
