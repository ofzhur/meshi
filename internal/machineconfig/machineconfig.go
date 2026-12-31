// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package machineconfig keeps the machine configuration of an install of
// Talos for as long as that install waits or runs: in the Secret
// <host>-install, with the ID of the operation that it is for. The API writes
// it, the host controller reads it, and both delete it.
//
// The file holds the secrets of a cluster. The name of the Secret is fixed, so
// that whoever may change a host, but not read Secrets, cannot have meshi send
// another one to a server; and the ID binds the file to one request, so that no
// later install takes it. No error of this package holds a value of the file.
package machineconfig

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostsecret"
	"github.com/ofzhur/meshi/internal/inprocess"
)

var (
	// ErrWithdrawn: the request that the file is for is gone, or its operation
	// has ended.
	ErrWithdrawn = errors.New("the install was cancelled meanwhile")
	// ErrGone: there is no machine configuration for this operation.
	ErrGone = errors.New("the machine configuration of this install is not there")
)

const (
	// rounds is how often Put begins again.
	rounds = 5
	// pause is how long it waits before it does.
	pause = 100 * time.Millisecond
)

// Check says why meshi cannot store a machine configuration for a host
// (hostsecret.ErrNotManaged): somebody made a Secret of that name by hand.
func Check(ctx context.Context, reader client.Reader, host *v1alpha1.MeshiHost) error {
	name := v1alpha1.HostInstallSecretName(host.Name)
	sec, err := hostsecret.Read(ctx, reader, host, name)
	if err != nil {
		return err
	}
	return hostsecret.Check(sec, host, name)
}

// needs says whether an operation of a host waits or runs: it is the one that
// the host's annotation asks for, or its last one and has not ended.
func needs(host *v1alpha1.MeshiHost, id string) bool {
	if id == "" {
		return false
	}
	if v := host.Annotations[v1alpha1.AnnotationOperation]; v != "" {
		if req, err := v1alpha1.ParseOperationRequest(v); err == nil && req.ID == id {
			return true
		}
	}
	last := host.Status.LastOperation
	return last != nil && last.ID == id && last.State != v1alpha1.OperationSucceeded && last.State != v1alpha1.OperationFailed
}

// Put stores the machine configuration for the operation id of a host, whose
// request is in the host's annotation by now, in the place of what is there:
// only a Secret that somebody made by hand stays (hostsecret.ErrNotManaged).
// Where the request is gone, or the host is another one of the name by now, it
// stores nothing (ErrWithdrawn), so one that comes late never touches the file of
// a later install, and no other server gets this one. After a write that another
// one was faster than, or whose answer never came, it looks again at what is
// there.
//
// What it cannot tidy up it logs with the logger of ctx. After an error the
// caller takes the request back, where that is still there, and calls Tidy: the
// file may be stored all the same.
func Put(ctx context.Context, c client.Client, reader client.Reader, host *v1alpha1.MeshiHost, id string, config []byte) error {
	again, err := put(ctx, c, reader, host, id, config)
	for round := 1; again && round < rounds; round++ {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(pause):
		}
		again, err = put(ctx, c, reader, host, id, config)
	}
	if err != nil {
		return err
	}
	// the operation may have ended since the host was read
	if err := Tidy(ctx, reader, c, host); err != nil {
		logf.FromContext(ctx).Error(err, "the machine configuration of an install may be left over",
			"host", host.Namespace+"/"+host.Name, "secret", v1alpha1.HostInstallSecretName(host.Name))
	}
	return nil
}

// put is one round of Put; again says of its error that another one may help.
func put(ctx context.Context, c client.Client, reader client.Reader, host *v1alpha1.MeshiHost, id string, config []byte) (again bool, err error) {
	name := v1alpha1.HostInstallSecretName(host.Name)
	// The Secret first: a later install, whose file this may be, is in the
	// host by the time that is read.
	have, err := hostsecret.Read(ctx, reader, host, name)
	if err != nil {
		return unsettled(err), err
	}
	var now v1alpha1.MeshiHost
	switch err := reader.Get(ctx, client.ObjectKeyFromObject(host), &now); {
	case apierrors.IsNotFound(err):
		return false, ErrWithdrawn
	case err != nil:
		return unsettled(err), fmt.Errorf("reading the MeshiHost %s/%s: %w", host.Namespace, host.Name, err)
	case now.UID != host.UID, !needs(&now, id):
		// (another host of the name may have a copy of the request)
		return false, ErrWithdrawn
	}
	if err := hostsecret.Check(have, &now, name); err != nil {
		return false, err
	}
	if have != nil {
		if hostsecret.Managed(have, &now, name) && string(have.Data[v1alpha1.InstallSecretOperation]) == id && bytes.Equal(have.Data[v1alpha1.InstallSecretConfig], config) {
			return false, nil // (stored by a write whose answer never came)
		}
		if err := hostsecret.Delete(ctx, c, have); err != nil {
			return unsettled(err), err
		}
	}
	immutable := true
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: now.Namespace, Name: name, Labels: hostsecret.Labels(&now)},
		Type:       corev1.SecretTypeOpaque,
		Immutable:  &immutable,
		Data:       map[string][]byte{v1alpha1.InstallSecretConfig: config, v1alpha1.InstallSecretOperation: []byte(id)},
	}
	if err := controllerutil.SetOwnerReference(&now, sec, c.Scheme()); err != nil {
		return false, fmt.Errorf("owning the Secret %s: %w", name, err)
	}
	if err := c.Create(hostsecret.Unlogged(ctx), sec); err != nil {
		return unsettled(err), fmt.Errorf("making the Secret %s: %w", name, hostsecret.Quiet(err))
	}
	return false, nil
}

// unsettled says of the error of a call whether another look may help: the
// Secret is another one meanwhile, or nobody knows what became of the call.
func unsettled(err error) bool {
	return apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) || apierrors.IsNotFound(err) || inprocess.MayBeStored(err)
}

// Load is the machine configuration for the operation id of a host, from the
// Secret that meshi made or from one that somebody made by hand; ErrGone where
// there is none for this operation and this host. Another error is the store's.
func Load(ctx context.Context, reader client.Reader, host *v1alpha1.MeshiHost, id string) (install.MachineConfig, error) {
	name := v1alpha1.HostInstallSecretName(host.Name)
	sec, err := hostsecret.Read(ctx, reader, host, name)
	switch {
	case err != nil:
		return nil, err
	case sec == nil, hostsecret.OfMeshi(sec), hostsecret.Leftover(sec, host, name),
		id == "", string(sec.Data[v1alpha1.InstallSecretOperation]) != id, len(sec.Data[v1alpha1.InstallSecretConfig]) == 0:
		return nil, ErrGone
	}
	return sec.Data[v1alpha1.InstallSecretConfig], nil
}

// Tidy deletes the Secret that meshi made for an operation of the host that
// neither waits nor runs any more, and one that it made for an earlier host of
// the name. The host is read again after the Secret, both past the cache: a
// request is written into the host before its file is stored, so one that is
// under way is always seen.
func Tidy(ctx context.Context, reader client.Reader, c client.Writer, host *v1alpha1.MeshiHost) error {
	name := v1alpha1.HostInstallSecretName(host.Name)
	sec, err := hostsecret.Read(ctx, reader, host, name)
	if err != nil || sec == nil || hostsecret.Check(sec, host, name) != nil {
		return err
	}
	var now v1alpha1.MeshiHost
	switch err := reader.Get(ctx, client.ObjectKeyFromObject(host), &now); {
	case apierrors.IsNotFound(err):
		return nil // the Secret goes with it
	case err != nil:
		return fmt.Errorf("reading the MeshiHost %s/%s: %w", host.Namespace, host.Name, err)
	case hostsecret.Managed(sec, &now, name) && needs(&now, string(sec.Data[v1alpha1.InstallSecretOperation])):
		return nil
	}
	return hostsecret.Delete(ctx, c, sec)
}

// Volumes says whether a machine configuration, one that
// install.ReadMachineConfig took, gives Talos volumes that may lie on other
// disks than its own: a document of a kind such as UserVolumeConfig, a
// VolumeConfig that chooses a disk, or machine.disks in the main one.
func Volumes(config []byte) bool {
	dec := yaml.NewDecoder(bytes.NewReader(config))
	for {
		var doc yaml.Node
		if dec.Decode(&doc) != nil {
			return false // the end: the file was read before
		}
		if len(doc.Content) == 0 {
			continue
		}
		root := doc.Content[0]
		switch kind := field(root, "kind"); {
		case kind == nil:
			if holds(field(field(root, "machine"), "disks")) {
				return true
			}
		case kind.Value == "VolumeConfig":
			// one of Talos's own volumes, on its own disk unless it says so
			if holds(field(field(root, "provisioning"), "diskSelector")) {
				return true
			}
		case strings.HasSuffix(kind.Value, "VolumeConfig"):
			return true
		}
	}
}

// field is the value of a key of a mapping; nil without one, and for a key that
// holds nothing.
func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if v := n.Content[i+1]; n.Content[i].Value == key && v.ShortTag() != "!!null" {
			return v
		}
	}
	return nil
}

// holds says whether a list or a mapping is there and has something in it.
func holds(n *yaml.Node) bool { return n != nil && len(n.Content) > 0 }

// Words are an error of ump about a machine configuration, or about the
// installation that it is for, as meshi shows it: without what every one of them
// begins with, and with meshi's name of the parameter. ump's sentences name
// keys, kinds and lines of the file, and no value.
func Words(err error) string {
	text := strings.TrimPrefix(err.Error(), "install: ")
	text = strings.TrimPrefix(text, install.ErrNotCovered.Error()+": ")
	return strings.ReplaceAll(text, "(NetworkFromConfig)", "("+v1alpha1.ParamNetworkFromConfig+")")
}
