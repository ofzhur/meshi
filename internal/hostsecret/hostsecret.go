// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package hostsecret is what the Secrets that meshi makes for one host have
// in common, each of them under a fixed name: the one of the host's own login
// (internal/hostlogin) and the one with the machine configuration of its
// install (internal/machineconfig). It says whose a Secret of such a name is,
// so that meshi never writes over or deletes one that somebody made by hand.
//
// They are read by name through the API reader: they are not cached. No error
// holds a value of one.
package hostsecret

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/secrets"
)

// ErrNotManaged: meshi did not make the Secret, and leaves it alone.
var ErrNotManaged = errors.New("the secret was not made by meshi")

// notManaged is ErrNotManaged of the Secret of that name.
type notManaged struct{ name string }

func (e *notManaged) Error() string {
	return fmt.Sprintf("the Secret %s was not made by meshi: change it there, or delete it", e.name)
}

func (e *notManaged) Unwrap() error { return ErrNotManaged }

// NotManaged is why meshi does not write over the Secret of that name
// (ErrNotManaged): somebody made it by hand.
func NotManaged(name string) error { return &notManaged{name} }

// Labels are the labels of a Secret that meshi makes for a host.
func Labels(host *v1alpha1.MeshiHost) map[string]string {
	return map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelHost: v1alpha1.LabelValue(host.Name)}
}

// labeled says whether a Secret is the one of the host with that name and
// carries the labels of those meshi makes for a host, and not the one of those
// it writes for itself.
func labeled(sec *corev1.Secret, host *v1alpha1.MeshiHost, name string) bool {
	if sec == nil || sec.Namespace != host.Namespace || sec.Name != name || OfMeshi(sec) {
		return false
	}
	for k, v := range Labels(host) {
		if sec.Labels[k] != v {
			return false
		}
	}
	return true
}

// OfMeshi says whether a Secret is one that meshi writes for itself.
func OfMeshi(sec *corev1.Secret) bool {
	_, ok := sec.Labels[secrets.LabelSystemSecret]
	return ok
}

// OfHost says whether meshi made a Secret for a host, whatever host that is.
// An account must not use one: its password would go to the servers of the
// account, and not only to the host key that somebody confirmed for the one
// server.
func OfHost(sec *corev1.Secret) bool {
	_, ok := sec.Labels[v1alpha1.LabelHost]
	return ok
}

// Owners are the UIDs of the hosts of the host's name that own a Secret.
func Owners(sec *corev1.Secret, host *v1alpha1.MeshiHost) []types.UID {
	var out []types.UID
	for _, ref := range sec.OwnerReferences {
		gv, err := schema.ParseGroupVersion(ref.APIVersion)
		if err == nil && gv.Group == v1alpha1.GroupVersion.Group && ref.Kind == "MeshiHost" && ref.Name == host.Name {
			out = append(out, ref.UID)
		}
	}
	return out
}

// Managed says whether a Secret is the one of that name that meshi made for
// this host, so that meshi may overwrite and delete it: it has the labels of
// one and is owned by this host, not only by one of its name.
func Managed(sec *corev1.Secret, host *v1alpha1.MeshiHost, name string) bool {
	if !labeled(sec, host, name) {
		return false
	}
	for _, uid := range Owners(sec, host) {
		if uid == host.UID {
			return true
		}
	}
	return false
}

// Leftover says whether a Secret is one that meshi made for an earlier host of
// this name, which is gone: the garbage collector has not come yet, or was
// told to leave what the host owned (kubectl delete --cascade=orphan), which
// takes the owner away.
func Leftover(sec *corev1.Secret, host *v1alpha1.MeshiHost, name string) bool {
	return labeled(sec, host, name) && !Managed(sec, host, name)
}

// Check says why meshi does not write over a Secret (NotManaged): it is one
// that somebody made by hand under this name. nil for no Secret, one that
// meshi manages for the host, and a leftover.
func Check(sec *corev1.Secret, host *v1alpha1.MeshiHost, name string) error {
	if sec == nil || labeled(sec, host, name) {
		return nil
	}
	return NotManaged(sec.Name)
}

// Read reads the Secret of that name in the host's namespace, whoever made it;
// nil when there is none.
func Read(ctx context.Context, reader client.Reader, host *v1alpha1.MeshiHost, name string) (*corev1.Secret, error) {
	var sec corev1.Secret
	if err := reader.Get(ctx, types.NamespacedName{Namespace: host.Namespace, Name: name}, &sec); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading the Secret %s: %w", name, err)
	}
	return &sec, nil
}

// Delete deletes a Secret as it was read, one that is Managed or a Leftover:
// a write in between is a Conflict. One that is gone is no error.
func Delete(ctx context.Context, c client.Writer, sec *corev1.Secret) error {
	err := c.Delete(Unlogged(ctx), sec, client.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting the Secret %s: %w", sec.Name, Quiet(err))
	}
	return nil
}

// Quiet is an error of a write without the words that may quote the Secret:
// those of an API server that refused the Secret itself or failed over it, and
// those of a webhook or a policy that it asks about each object. A webhook writes
// what it likes, also as the reason and with every status. So only what is listed
// here keeps its words, and only a reason of Kubernetes is named. A database that
// failed has no such words (inprocess.Failure).
func Quiet(err error) error {
	var answer apierrors.APIStatus
	if !errors.As(err, &answer) || inprocess.IsFailure(err) {
		return err
	}
	st := answer.Status()
	switch st.Reason {
	case metav1.StatusReasonAlreadyExists, metav1.StatusReasonConflict, metav1.StatusReasonNotFound,
		metav1.StatusReasonForbidden, metav1.StatusReasonUnauthorized, metav1.StatusReasonRequestEntityTooLarge,
		metav1.StatusReasonTimeout, metav1.StatusReasonServerTimeout, metav1.StatusReasonTooManyRequests, metav1.StatusReasonServiceUnavailable:
		if !strings.Contains(st.Message, " denied the request") && !strings.Contains(st.Message, " denied request") {
			return err
		}
	case metav1.StatusReasonInvalid, metav1.StatusReasonBadRequest, metav1.StatusReasonInternalError:
	default:
		return fmt.Errorf("the API server refused it (HTTP %d)", st.Code)
	}
	return fmt.Errorf("the API server refused it (%s)", st.Reason)
}

// Unlogged is ctx for a write of a Secret: the client logs the warnings that
// come with an answer, and a webhook may quote the Secret in them as well.
func Unlogged(ctx context.Context) context.Context {
	return logf.IntoContext(ctx, logr.Discard())
}
