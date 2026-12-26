// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package contract holds the contract between meshi and the API that
// keeps its objects. It is written once, against a client and a REST
// configuration, and runs on every store: on a database of
// internal/sqlstore always, which is SQLite unless the run is for PostgreSQL
// (internal/testenv), and on a real kube-apiserver (envtest) when
// KUBEBUILDER_ASSETS names one. So a rule that the database copies from
// the API server is checked against the API server itself.
//
// Where the two differ on purpose, the case says so and why
// (harness.database). What only the database has, such as its keys, its
// version guard and its lock, is tested in internal/sqlstore.
//
// The package has tests only.
package contract
