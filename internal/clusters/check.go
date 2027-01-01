// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package clusters

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/profile"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validation/path"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/machineconfig"
	"github.com/ofzhur/meshi/internal/osprofile"
)

// bootstrapValue is the key of the machine configuration in the Secret that a
// bootstrap provider makes for a Machine (Cluster API's contract).
const bootstrapValue = "value"

// storageWait is how long a check waits for ump's storage.
const storageWait = 20 * time.Second

// waits is what a MeshiMachine waits for, as its conditions say it. It says nothing
// that people may not know who see the machine, and neither the inventory nor the Secrets.
type waits struct{ reason, message string }

func wrongConfig(format string, args ...any) *waits {
	return &waits{v1alpha1.ReasonWrongConfig, fmt.Sprintf(format, args...)}
}

func wrongProfile(format string, args ...any) *waits {
	return &waits{v1alpha1.ReasonWrongProfile, fmt.Sprintf(format, args...)}
}

// wrongProfileFor says what is wrong with a published profile in ump's words, and own of a
// MeshiOSProfile. Ump's words quote the profile, and that one is the inventory's: people
// read the conditions of a machine who may not see it.
func wrongProfileFor(ref v1alpha1.MachineOSProfile, err error, own string) *waits {
	if ref.Source == v1alpha1.ProfileOwn {
		return wrongProfile("%s %s", profileNamed(ref), own)
	}
	return wrongProfile("%s: %s", profileNamed(ref), strings.TrimPrefix(machineconfig.Words(err), "profile "+ref.Name+": "))
}

// profileNamed is a machine's profile as its conditions name it.
func profileNamed(ref v1alpha1.MachineOSProfile) string {
	if ref.Source == v1alpha1.ProfileOwn {
		return "the MeshiOSProfile " + ref.Name
	}
	return "the profile " + ref.Name
}

// storageAway is what a machine waits for whose profile nobody can check now. That is no
// word against the profile; but what cannot be checked takes no server.
var storageAway = &waits{v1alpha1.ReasonWaitingForStorage, "ump's storage, which has the OS profiles, cannot be read now: meshi asks again every minute"}

// notRead says whether an error about a profile is one of ump's storage, which cannot be
// read now.
func notRead(err error) bool {
	return errors.Is(err, osprofile.ErrStorage) || errors.Is(err, osprofile.ErrEntries)
}

// system is what a machine is to be installed with, checked as far as that goes without
// a server.
type system struct {
	profiles *osprofile.Cache
	profile  *profile.Profile
	// archs are the architectures that the profile is for; none where nobody says.
	archs []string
	check osprofile.InstallCheck
}

// checker reads and checks what a machine is to be installed with.
type checker struct {
	// inventory reads the profiles of your own, in namespace; live reads Secrets, by
	// name and past every cache.
	inventory, live client.Reader
	namespace       string
	profiles        *osprofile.Cache
}

// checked reads the machine configuration and the profile of a machine and has ump check
// both; the waits say what is wrong with them. The network of the file is looked at last,
// for each server by itself (system.refuses): only a server has an address.
func (c checker) checked(ctx context.Context, mm *v1alpha1.MeshiMachine, m *clusterv1.Machine) (*system, *waits, error) {
	file, info, wrong, err := c.machineConfig(ctx, m)
	if wrong != nil || err != nil {
		return nil, wrong, err
	}
	if want := machineType(m); info.MachineType != want {
		return nil, wrongConfig("the machine configuration is for a %s, and the Machine is to be a %s", info.MachineType, want), nil
	}
	hostname, of := info.Hostname, "the host name in the machine configuration"
	if hostname == "" {
		hostname, of = mm.Name, "the machine configuration gives no host name, and the MeshiMachine's"
	}
	if strings.Contains(hostname, ".") {
		return nil, wrongConfig("%s has a dot: Talos takes only what is before it, and Cluster API would never find the node", of), nil
	}
	if _, err := v1alpha1.CheckHostname(hostname); err != nil {
		return nil, wrongConfig("%s is not one: lower-case letters, digits and hyphens, at most 63", of), nil
	}

	ctx, cancel := context.WithTimeout(ctx, storageWait)
	defer cancel()
	p, archs, wrong, err := c.profile(ctx, mm.Spec.OSProfile)
	if wrong != nil || err != nil {
		return nil, wrong, err
	}
	ref := mm.Spec.OSProfile
	if profile.Family(p.OS) != "talos" {
		if ref.Source == v1alpha1.ProfileOwn {
			return nil, wrongProfile("%s is not for Talos, and machines of a cluster are installed with it", profileNamed(ref)), nil
		}
		return nil, wrongProfile("%s is for %s, and machines of a cluster are installed with Talos", profileNamed(ref), p.OS), nil
	}
	s := &system{profiles: c.profiles, profile: p, archs: archs, check: osprofile.InstallCheck{
		Hostname: hostname, MachineConfig: file, NetworkFromConfig: mm.Spec.NetworkFromConfig,
	}}
	// First without the file: what is said then is about the profile alone. Then whether
	// ump's storage has what the profile names, and the file last.
	err = osprofile.CheckInstall(ctx, c.profiles, p, osprofile.InstallCheck{Hostname: hostname})
	if err != nil && !errors.Is(err, install.ErrNeedsMachineConfig) {
		if notRead(err) {
			return nil, c.away(ctx, ref, err), nil
		}
		return nil, wrongProfileFor(ref, err, "cannot be installed: the dialog that installs a host says why"), nil
	}
	switch err := osprofile.CheckStorage(ctx, c.profiles, p, "", ""); {
	case err == nil:
	case notRead(err):
		return nil, c.away(ctx, ref, err), nil
	case errors.Is(err, install.ErrNotInStorage):
		return nil, wrongProfile("%s is for a version of Talos that ump's storage does not have", profileNamed(ref)), nil
	default:
		return nil, wrongProfile("the installer in ump's storage is too old for %s", profileNamed(ref)), nil
	}
	anywhere := s.check
	anywhere.NetworkFromConfig = true
	if err := osprofile.CheckInstall(ctx, c.profiles, p, anywhere); err != nil {
		if notRead(err) {
			return nil, c.away(ctx, ref, err), nil
		}
		return nil, wrongConfig("%s", machineconfig.Words(err)), nil
	}
	return s, nil, nil
}

// away is storageAway, with why in the log.
func (c checker) away(ctx context.Context, ref v1alpha1.MachineOSProfile, err error) *waits {
	logf.FromContext(ctx).V(1).Info("the OS profile cannot be checked now", "profile", ref.Name, "error", err.Error())
	return storageAway
}

// refuses says why the system does not go on a server.
func (s *system) refuses(ctx context.Context, h *v1alpha1.MeshiHost, acct *v1alpha1.MeshiAccount) refusal {
	arch := h.Status.Provider.Arch
	if hw := h.Status.Hardware; hw != nil && hw.Arch != "" {
		arch = hw.Arch // (what a login read)
	}
	if arch != "" && len(s.archs) > 0 && !slices.Contains(s.archs, arch) {
		return refusedArch
	}
	ctx, cancel := context.WithTimeout(ctx, storageWait)
	defer cancel()
	with := s.check
	with.Provider, with.Address = string(acct.Spec.Type), h.Status.Addresses.IPv4
	err := osprofile.CheckInstall(ctx, s.profiles, s.profile, with)
	if err == nil {
		// (checked asked for any architecture; a profile of your own names none)
		err = osprofile.CheckStorage(ctx, s.profiles, s.profile, with.Provider, arch)
	}
	switch {
	case err == nil:
		return fits
	case errors.Is(err, install.ErrMachineConfigNetwork):
		return refusedNetwork
	case notRead(err):
		return refusedStorage
	}
	return refusedProfile
}

// machineType is what a machine configuration calls the machine that a Machine is.
func machineType(m *clusterv1.Machine) string {
	if isControlPlane(m) {
		return "controlplane"
	}
	return "worker"
}

// machineConfig reads the machine configuration that the bootstrap provider made for a
// Machine, which names its Secret. What is wrong with it is said in ump's words, with keys
// and line numbers and without a value of the file.
func (c checker) machineConfig(ctx context.Context, m *clusterv1.Machine) (install.MachineConfig, *install.MachineConfigInfo, *waits, error) {
	name := *m.Spec.Bootstrap.DataSecretName
	var s corev1.Secret
	var err error
	// (the client asks nobody for a name that would change the path of its request)
	noName := len(path.IsValidPathSegmentName(name)) > 0
	if !noName {
		err = c.live.Get(ctx, types.NamespacedName{Namespace: m.Namespace, Name: name}, &s)
	}
	switch {
	case noName, apierrors.IsNotFound(err):
		return nil, nil, &waits{v1alpha1.ReasonWaitingForBootstrapData, fmt.Sprintf("there is no Secret %s, which the Machine names", name)}, nil
	case apierrors.IsForbidden(err):
		logf.FromContext(ctx).Error(err, "meshi may not read the Secret that a Machine names", "secret", name)
		return nil, nil, &waits{v1alpha1.ReasonWaitingForBootstrapData, fmt.Sprintf("meshi may not read the Secret %s, which the Machine names: it lacks the right to get Secrets in this namespace", name)}, nil
	case err != nil:
		return nil, nil, nil, fmt.Errorf("reading the Secret %s/%s: %w", m.Namespace, name, err)
	}
	file := install.MachineConfig(s.Data[bootstrapValue])
	if len(file) == 0 {
		return nil, nil, wrongConfig("the Secret %s has no machine configuration in its key %s", name, bootstrapValue), nil
	}
	info, err := install.ReadMachineConfig(file)
	if err != nil {
		return nil, nil, wrongConfig("%s", machineconfig.Words(err)), nil
	}
	return file, info, nil, nil
}

// profile reads the profile of a machine, and says for which architectures it is.
func (c checker) profile(ctx context.Context, ref v1alpha1.MachineOSProfile) (*profile.Profile, []string, *waits, error) {
	if ref.Source == v1alpha1.ProfileOwn {
		var own v1alpha1.MeshiOSProfile
		if err := c.inventory.Get(ctx, types.NamespacedName{Namespace: c.namespace, Name: ref.Name}, &own); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, nil, wrongProfile("the inventory has no MeshiOSProfile %s", ref.Name), nil
			}
			return nil, nil, nil, fmt.Errorf("reading the MeshiOSProfile %s/%s: %w", c.namespace, ref.Name, err)
		}
		p, err := osprofile.Parse(ref.Name, own.Spec.YAML)
		if err != nil {
			return nil, nil, wrongProfileFor(ref, err, "is not valid: its condition Valid, in the inventory, says why"), nil
		}
		return p, osprofile.Summarize(ctx, c.profiles, p).Archs, nil, nil
	}
	snap := c.profiles.Catalogue(ctx)
	if snap.Catalogue == nil {
		return nil, nil, storageAway, nil
	}
	entry, ok := snap.Lookup(ref.Name)
	if !ok {
		return nil, nil, wrongProfile("ump's storage publishes no profile %s", ref.Name), nil
	}
	f, err := c.profiles.Profile(ctx, ref.Name)
	switch {
	case errors.Is(err, osprofile.ErrNotFound), errors.Is(err, osprofile.ErrUnreadable):
		return nil, nil, wrongProfileFor(ref, err, ""), nil
	case err != nil:
		return nil, nil, c.away(ctx, ref, err), nil
	}
	return f.Profile, entry.Archs, nil, nil
}
