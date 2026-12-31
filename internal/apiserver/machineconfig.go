// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/hostdisks"
	"github.com/ofzhur/meshi/internal/hostsecret"
	"github.com/ofzhur/meshi/internal/inprocess"
	"github.com/ofzhur/meshi/internal/machineconfig"
)

// takeBackTimeout is how long the API tries to take an install back whose
// machine configuration it could not store.
const takeBackTimeout = 10 * time.Second

// InstallCheckAnswer is the answer of a check of an install (?dryRun=true)
// that found nothing against it.
type InstallCheckAnswer struct {
	// MachineConfig is what the machine configuration of the request says;
	// nil without one.
	MachineConfig *MachineConfigFacts `json:"machineConfig"`
}

// MachineConfigFacts is what the API says of Talos's machine configuration:
// nothing in it is a secret.
type MachineConfigFacts struct {
	// Type is controlplane or worker.
	Type string `json:"type"`
	// Cluster is the cluster's name, and Endpoint the URL of its Kubernetes
	// API; "" where the file has none.
	Cluster  string `json:"cluster"`
	Endpoint string `json:"endpoint"`
	// Volumes says that the file gives Talos volumes that may lie on other
	// disks than its own.
	Volumes bool `json:"volumes"`
}

// newInstallCheck is the answer to a check with this machine configuration,
// which checkInstall took; "" for none.
func newInstallCheck(config string) InstallCheckAnswer {
	if config == "" {
		return InstallCheckAnswer{}
	}
	facts := &MachineConfigFacts{Volumes: machineconfig.Volumes([]byte(config))}
	if info, err := install.ReadMachineConfig([]byte(config)); err == nil {
		facts.Type, facts.Cluster, facts.Endpoint = info.MachineType, info.Cluster, info.Endpoint
	}
	return InstallCheckAnswer{MachineConfig: facts}
}

// checkMachineConfig refuses the machine configuration of an install: one for
// a system that takes none, none for Talos, one that cannot be read, and one of
// a machine with another name than the request's. system is the OS of the
// install's profile, and ref names that; without a system, as nobody could read
// the profile, only the file itself is looked at.
func checkMachineConfig(in *actionRequest, system, ref string) error {
	talos := profile.Family(system) == "talos"
	switch {
	case system == "" && in.MachineConfig == "":
		return nil
	case system != "" && !talos && in.MachineConfig != "":
		return errInvalid("machineConfig: only Talos takes a machine configuration, and the profile %s is for %s", ref, system)
	case system != "" && !talos && in.Params[v1alpha1.ParamNetworkFromConfig] != "":
		return errInvalid("params.%s: only Talos takes it", v1alpha1.ParamNetworkFromConfig)
	case system != "" && !talos:
		return nil
	case in.MachineConfig == "":
		return errInvalid("machineConfig: is required: Talos needs a machine configuration, as talosctl gen config writes one for each kind of machine")
	}
	info, err := install.ReadMachineConfig([]byte(in.MachineConfig))
	if err != nil {
		return errInvalid("machineConfig: %s", machineconfig.Words(err))
	}
	if name := in.Params[v1alpha1.ParamHostname]; talos && info.Hostname != "" && !strings.EqualFold(info.Hostname, name) {
		return errInvalid("params.%s: the machine configuration names the host %q, and the request %q: change one of them; each machine of a cluster needs a name of its own",
			v1alpha1.ParamHostname, info.Hostname, name)
	}
	return nil
}

// checkTalosDisks refuses Talos with a decision about the disks that gives it
// more than one of them.
func checkTalosDisks(h *v1alpha1.MeshiHost, kept *v1alpha1.DiskDecision) error {
	dec, err := hostdisks.ReadDecision(kept)
	if err != nil {
		return nil // (hostdisks.Free says so before)
	}
	n := 0
	for _, d := range dec.Write {
		if d.Use == disks.UseSystem {
			n++
		}
	}
	if n > 1 {
		return errConflict("Talos takes one disk, and the decision about the disks of %s gives it %d: decide again", v1alpha1.Title(h), n)
	}
	return nil
}

// checkConfigSecret refuses an install whose machine configuration meshi
// cannot store, as somebody made a Secret of that name by hand.
func (s *Server) checkConfigSecret(ctx context.Context, h *v1alpha1.MeshiHost) error {
	err := machineconfig.Check(ctx, s.reader, h)
	if errors.Is(err, hostsecret.ErrNotManaged) {
		return errConflict("%s", err)
	}
	return err
}

// storeMachineConfig stores the machine configuration of the install that was
// just asked for (request id). Where that does not work it takes the request
// back, as nothing could come of it. Of the file it logs nothing.
func (s *Server) storeMachineConfig(ctx context.Context, h *v1alpha1.MeshiHost, id, config string) error {
	err := machineconfig.Put(logf.IntoContext(ctx, s.opts.Log), s.opts.Client, s.reader, h, id, []byte(config))
	if err == nil {
		return nil
	}
	// the request's own time may be over
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), takeBackTimeout)
	defer cancel()
	kv := []any{"host", h.Namespace + "/" + h.Name, "id", id}
	back := s.takeBack(ctx, h.Namespace, h.Name, id)
	if err := machineconfig.Tidy(ctx, s.reader, s.opts.Client, h); err != nil {
		s.opts.Log.Error(err, "the machine configuration of an install may be left over", append(kv, "secret", v1alpha1.HostInstallSecretName(h.Name))...)
	}
	if errors.Is(err, machineconfig.ErrWithdrawn) {
		return errConflict("%s: ask again", err)
	}
	s.opts.Log.Error(err, "the machine configuration of an install could not be stored", append(kv, "cancelled", back == nil)...)
	switch {
	case back != nil:
		s.opts.Log.Error(back, "an install without its machine configuration could not be cancelled", kv...)
		return newError(http.StatusInternalServerError, CodeInternal,
			"the machine configuration could not be stored, and the install could not be cancelled either: look at the host, and cancel it there")
	case errors.Is(err, hostsecret.ErrNotManaged):
		return errConflict("%s", err)
	}
	return newError(http.StatusInternalServerError, CodeInternal, "the machine configuration could not be stored, and the install was cancelled: ask again")
}

// takeBack removes the operation request id from a host, where that still
// asks for it. The controller has begun the operation by now, and writes the host
// with each of its steps: where that beats this write time and again, it goes on
// trying until ctx is over.
func (s *Server) takeBack(ctx context.Context, ns, name, id string) error {
	ctx, gone := withdraws(ctx)
	for {
		h, err := s.freshHost(ctx, ns, name)
		if err == nil {
			err = s.patchHostLocked(ctx, ns, name, h, "metadata.annotations", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
				if req := operationRequest(h); req == nil || req.ID != id {
					return nil, nil
				}
				gone.from(h)
				return removeRequest(h), nil
			})
		}
		var answer *apiError
		switch {
		case inprocess.IsLost(err):
			return gone.refusal(hostRef(ns, name))
		case !errors.As(err, &answer):
			return err
		case answer.Status == http.StatusNotFound:
			return nil // the host is gone, and its request with it
		case answer.Status != http.StatusConflict || ctx.Err() != nil:
			return err
		}
	}
}
