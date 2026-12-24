// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package sqlstore keeps meshi's objects in an SQLite database instead of
// in Kubernetes.
//
// meshi's code uses the Kubernetes client (controller-runtime) for
// everything it keeps, and goes on doing so: Store.RESTConfig is a client
// configuration whose requests do not go over a network but into this
// package, which answers them as an API server would. There is no port
// and no socket for them (internal/inprocess), no API server and no etcd.
//
// # What it copies from the API server
//
// Custom resources follow the CRD files, through the API server's own
// library (k8s.io/apiextensions-apiserver): pruning, defaults when reading
// and when writing, validation, CEL rules, list types, ratcheting. Beside
// it are resourceVersions and conflicts, the status subresource,
// generation, managedFields, finalizers, preconditions, dry run, field
// validation, selectors, JSON and merge patches, and lists and watches
// that fit together, with 410 Expired when a watch begins too early.
//
// The package contract tests these on both stores. Some need a changed CRD
// or a database that has forgotten something, and are tested here, on
// SQLite only: pruning and defaults when reading, ratcheting, and 410
// Expired. So is the end of old Events.
//
// A new kind needs its CRD file and a new version of the objects (below),
// and no other code here. Secrets, Events and Leases have no CRD; their
// rules are in builtin.go.
//
// # What is different
//
//   - There are no Namespaces, no users and no RBAC. Whoever has the
//     Store may do everything.
//   - There is no garbage collector. Dependents are deleted with their
//     owner, in one transaction, and a write that names an owner that does
//     not exist is refused with 404.
//   - A watch sees the newest state of an object: changes that come faster
//     than it reads are one event.
//   - Server-side apply, strategic merge patches of Secrets, lists in
//     parts, reading old states, streaming lists, and deletion in the
//     foreground or without the dependents are refused. The clients in use
//     either do not ask for them or do without when they are refused.
//   - An object that is larger than etcd takes is refused with 413, where
//     an API server passes on etcd's error.
//
// # The database
//
// Every write is one transaction that takes the next number of one counter,
// the revision. It is the resourceVersion of what was written. Rows are
// never read by SQL beyond their key and revision: what the objects mean
// is the CRDs' business. createTables describes the tables.
//
// One process has the database open at a time; a lock file beside it keeps
// a second one out. A write is on the disk before its caller hears of it.
//
// The data of Secrets is encrypted with AES-256-GCM, bound to its object,
// with a key from a file of its own (Keys). Store.RotateKey puts a new one
// in the place of the old one. What is deleted is
// overwritten in the database, and the write-ahead log is emptied after
// it, so a deleted credential is nowhere in the database's files any more.
// While a long read is running, by another program for example, the log
// keeps it, and is emptied soon after the read has ended (wal.go).
//
// File is the database as files, for backups, restores and checks. It
// holds the lock file while no other process does, and what only reads
// works beside one that has the database open.
//
// Errors leave the package as a Kubernetes status in one place,
// Store.status. They name what a client can act on; the cause, with its
// files and statements, goes to the log.
//
// # Two version numbers
//
// The database says which tables and which objects it holds. A meshi that
// knows less than that does not open it; one that knows more updates it
// when it opens it, in one transaction, once a copy of it as it was lies
// beside it (sqliteDialect.catchUp). An older meshi opens that copy.
//
//   - The version of the tables is the length of migrations. It changes
//     when the tables, their columns or what is in a column change: add a
//     migration at its end. Migrations that a release has run stay as they
//     are.
//   - The version of the objects goes up with a change of a CRD after which
//     an older meshi must not write the objects any more, because it would
//     drop, misread or leave behind something: a new kind (an older meshi
//     does not delete its objects with their owner, and nothing else would
//     later), a new field, a new value of an enum or a wider range, another
//     meaning of an old field. Another description, a narrower rule, or a
//     new default needs no new number. The same holds for the rules in
//     builtin.go.
//
// All changes between two releases share one step: only what a release has
// written has to be told apart. Whether the number of these sources is
// released already says formats in version.go, whose first line then has
// the release's name.
//
// # What is SQLite's
//
// The rules of the API are the same whatever keeps the objects, and so are
// nearly all statements. The rest is behind the interface dialect: opening
// and closing, how transactions begin, count and end, the tables and their
// updates, the id of the key in what is sealed, what an error means, and what
// a deletion leaves behind. sqliteDialect has it, in sqlite.go, the files
// sqlite_*.go, wal.go and update.go. Only sqlite.go and sqlite_*.go import
// the driver, and TestDriver checks that.
//
// File is about a file altogether, and not behind the interface: file.go and
// check.go have backups, restores and checks (VACUUM INTO, integrity_check,
// and the names beside the database).
//
// # PostgreSQL later
//
// It needs a dialect of its own; the interface says what the Store counts on.
// Beside that, some places still take it for granted that one process has the
// database, in a file on its own machine:
//
//   - hub wakes the watches of this process only. Several need something
//     like NOTIFY, and a dialect cannot call the Store.
//   - A read that fails ends its watch, and a write that fails is not tried
//     again. Over a network a connection breaks now and then, and after a
//     commit it may be unknown whether it was stored. Neither can just run a
//     second time. writeTx.delete has marked its object by then, and would
//     store nothing. A feed whose first read fails takes the next one for a
//     later one, and would leave out a DELETED.
//   - compactRegularly goes by the clock of this process, and the rows have
//     the time of transaction.clock.
//   - RotateKey changes the key file of this machine, and nobody else has
//     one. The first key in it seals (writeTx.sealKey), also before the others
//     have that key.
package sqlstore
