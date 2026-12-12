// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package authz

// The RBAC authentication needs in meshi's own namespace
// (--system-namespace): the three kinds, their status, and the
// finalizers of users, whose Secrets carry owner references to them, and
// the Secrets of internal/secrets (config/rbac, via make generate).
// Secrets are read with GET only, never listed or watched. The chart's
// Role <fullname>-auth holds the same rules.
//
// +kubebuilder:rbac:groups=auth.meshi.zhurko.de,resources=meshiusers;meshirolebindings;meshisessions,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=auth.meshi.zhurko.de,resources=meshiusers/status;meshisessions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=auth.meshi.zhurko.de,resources=meshiusers/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update;patch;delete
