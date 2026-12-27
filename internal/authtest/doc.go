// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package authtest holds meshi's end-to-end tests of sign-in. They build
// meshi's manager as the binary does (manager.New) and run it against one
// envtest: several installations side by side, each with its own system
// namespace, auth.yaml and shared tokens, and one to three replicas per
// installation, each with its own cache and API server. The identity
// providers are the fakes of oidctest and githubtest.
//
//   - replicas_test.go: what one replica does, the others see at once:
//     sessions, sign-out, the step and login cookies, the keyring, the
//     activity, lockouts, TOTP codes, eviction, bindings written with
//     kubectl, the bootstrap user, a secret store that does not answer,
//     and publicURL set at runtime.
//   - access_test.go: the rules of access through the API: escalation,
//     resets, re-created users, the shared token on the administration
//     routes, a person of one namespace, forged session records, bindings
//     written with kubectl, and provider groups that change.
//   - leak_test.go: no secret in the logs, the audit log, the API's
//     answers, the Kubernetes events, the metrics, the auth objects or
//     the accounts and hosts (an account's SSH password and the private
//     half of a key meshi generated included).
//   - install_test.go: the same for an install of an operating system: a
//     password in the server's fstab, a value in the profile's userdata,
//     the rescue system's root password and the private key.
//   - terminal_test.go: terminals on a host, on two replicas: off, turned on
//     while they run, a right that is taken away and a replica that stops.
//
// The tests need kube-apiserver and etcd (KUBEBUILDER_ASSETS, as make
// test sets it); without them, or with -short, they are skipped.
package authtest
