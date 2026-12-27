// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package sqlstore keeps meshi's objects in an SQL database instead of in
// Kubernetes: in SQLite, and one day in PostgreSQL ("Two databases" below).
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
// The package contract tests these on a real API server and on the
// databases. Some need a changed CRD or a database that has forgotten
// something, and are tested here, on the databases only: pruning and defaults
// when reading, ratcheting, and 410 Expired. So is the end of old Events.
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
// with a key from a file of its own (Keys). The first key in it seals.
// Store.RotateKey puts a new one in the place of the old one. What is deleted is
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
// # Two databases
//
// The rules of the API are the same whatever keeps the objects, and so are
// nearly all statements. The rest is behind the interface dialect: opening
// and closing, how transactions begin, count and end, the tables and their
// updates, the id of the key in what is sealed, what an error means, and what
// a deletion leaves behind. sqliteDialect has it for SQLite, in sqlite.go, the
// files sqlite_*.go, wal.go and update.go, and postgresDialect for PostgreSQL,
// in postgres.go and postgres_*.go. Only sqlite*.go and postgres*.go import
// the drivers, and TestDriver checks that.
//
// The sections above are about SQLite where they speak of files. File is
// about one altogether, and not behind the interface: file.go and check.go
// have backups, restores and checks (VACUUM INTO, integrity_check, and the
// names beside the database).
//
// # PostgreSQL
//
// Options.Postgres selects it: the settings of a connection, which ParsePostgres
// reads from a URL. Several processes may have the database open, each with
// watches of its own, and all of them may write.
//
//   - ParsePostgres knows a few parameters of a URL and refuses every other one,
//     with a sentence that repeats nothing of the URL, since a password may be
//     anywhere in it. No environment variable and no file of libpq counts, and
//     what is not checked (a way without TLS, or with any certificate) somebody
//     has written out (Postgres.Unprotected). The password's file is read for
//     each new connection (postgresPassword).
//   - Every write begins with a lock on the row of meta, which has the
//     counter. So writes run one after the other, whoever makes them, and
//     their revisions are in the order of their commits. Nothing may wait for
//     anything else while it has that lock.
//   - A read has the state of one moment (REPEATABLE READ), a write the newest
//     one (READ COMMITTED: it may have waited for the lock).
//   - The rows have their time from the server, and compact goes by it.
//   - A connection breaks now and then. A write whose connection breaks before
//     its COMMIT begins again as a whole, with what it had read (Store.whole).
//     After the COMMIT was sent, the server is asked whether it is stored
//     (postgresEnd): each write leaves a row in the table commits, which is
//     there or not. If the server waits for a standby, its answer does too.
//     While the server does not say, nobody knows whether the write is stored,
//     and the client gets inprocess.Unknown. A read is not repeated: its
//     client begins it again.
//   - Nobody may keep the lock of the writes by standing still. The server ends
//     a transaction whose process is frozen or cut off after some 10 s
//     (abandonedSettings), and what it does not end itself, the first write that
//     has waited for 15 s does (postgresDialect.endAbandoned). Nothing of it is
//     stored. The other sessions of a machine that is gone it ends within a
//     minute and a half (sessionSettings), as nobody can rename the database
//     before.
//   - The server is not in this process, and each statement takes the time of
//     the way there and back. So what a write does to many objects goes in
//     few messages (transaction.execAll).
//   - The tables have versions of their own (postgresMigrations), and no copy
//     is made before an update: that is up to who runs the server. Several
//     processes may start at once: one makes or updates the tables, in one
//     transaction that has all of them locked. It waits a minute for the reads
//     and writes that run, 1.5 s at a time, and then says which sessions were
//     in its way. A read of a frozen meshi it ends. All others wait behind it
//     meanwhile, and are ready all the same.
//   - An older meshi that runs meanwhile finds other versions in the row of
//     meta, with its next write, list or look, so after 5 s at most. From then
//     on it answers every request with 503, and has to end (Store.Over). Until
//     then a GET of an object that is there reads nothing else, and may answer
//     with what the newer one has stored. Two releases with the same versions
//     work side by side.
//
// # The key of several processes
//
// Each process has a key file of its own, with a copy of the same keys, and all
// of them have to seal with one key: what is sealed with another, the others
// cannot open. So the row of meta names the key that seals (seal_key), whatever
// comes first in a file, and each write reads it with the lock of the writes.
//
//   - The first start stores that name in the transaction that makes the
//     tables. It takes the first key of the file, or makes the file. Nobody else
//     ever makes one: whoever finds tables needs their key, and Open says which
//     one that is when the file lacks it.
//   - A process reads its file again when it has changed (at each look, so
//     within 5 s), and when a Secret needs a key that it does not know. Until
//     that is there, requests for the Secret get 503, watches wait, and the log
//     has one line. While it lacks the key that seals, the process is not ready
//     either (Store.Ping). A key that was read once stays in memory (keyring).
//   - A new key takes two steps, with people who copy the file between them.
//     Store.AddKey adds it to the file here, and meta names it as the next one.
//     Nothing uses it. Store.SwitchKey refuses to go on while a process lacks
//     it. Then all processes seal with it from one moment on, and every Secret is
//     sealed again, 100 in a transaction. The transaction that finds no more ends
//     the change. Until then meta names the key as the next one, too: so AddKey
//     refuses another one, and a run that is cut off is finished by the next one,
//     on any machine. The old keys stay in the files, so everybody can open every
//     Secret all the time.
//     Where a person adds the line of the key by hand, Store.UseKey names it as the
//     next one. Store.KeyChange says how far a change is.
//   - Who has which key, the names of the sessions say (sessionName), which
//     pg_stat_activity shows. A process that is not connected at that moment is
//     not seen. So SwitchKey also refuses to go on in the first 30 s of a
//     history, or after a crash of the server (returnTime): after that, after a
//     restart, or when another one has taken over, the processes come back one
//     after the other. One that comes back later without the key is as with any
//     key that a file lacks: 503 for the Secrets, and it can store none.
//   - A key that no file has any more is given up by ForgetKeyOnServer, in one
//     transaction, and while no process is connected and no Lease lasts. The new
//     key file is there before that is stored, and says for which lost key it
//     was made: after an end that did not come, the next one goes on with it.
//
// # Servers and histories
//
// A database on a server can go back, or go on elsewhere, while a process has
// it open. A standby that takes over may lack the last writes, a backup that is
// put back lacks more, and a copy goes its own way. A revision may stand for
// another state then than the one that a cache has with it. So the row of meta
// names a history, and where it was written (postgresMeta):
//
//   - When the server, its start, its timeline, the database or the table is
//     another one, or the database lacks a revision that this process has seen,
//     the next write begins a new history. It stores only that, and then starts
//     again. The lookout does the same, so it takes 5 s at most, also where
//     nobody writes.
//   - The counter jumps to where no other branch of the database comes. All
//     that was before counts as compacted, and a watch belongs to the history
//     that it began with. So every watch gets 410 and every cache reads its
//     lists again, but none goes on with what is not there.
//   - meta also keeps when writes may have been lost the last time
//     (Store.LostAt). A server that was only started again has lost none, but
//     begins a new history as well: it looks the same when its files were put
//     back. So meta has the last revision of each history before, and a process
//     that has seen more, or a history that is not there at all, says that
//     writes are lost, also when another process has begun the present one.
//     Whoever asks for a write can have it refused where some are, in its own
//     transaction (inprocess.UnlessLost).
//   - pg_restore stores one table after the other, unless it is told to do all
//     at once, and makes their primary keys at the end. Until every table has
//     its key, no list, watch or write goes on, and no history begins: nobody
//     would hear of the rows that are yet to come. A GET answers with an object
//     that is there. When it finds none, it asks for the keys of the tables too:
//     the object may be yet to come.
//   - All connections of a process are to one server. The newest one says which,
//     and those to another are refused at their next use (servers). The process
//     is not ready while the connection that writes, or the one that listens,
//     is still to another one.
//
// What nobody finds here:
//
//   - Two servers that both take writes for good. Whoever lets a standby take
//     over has to make sure that the old server has ended. While all
//     connections of a process are to the old one, the process works there, and
//     what it writes is lost. A new connection ends that, after 30 minutes at
//     the latest.
//   - A server that was set back together with its memory, as a snapshot of a
//     virtual machine can do it, or tables whose rows alone were replaced by
//     older ones (pg_restore --data-only). Only the counter tells then, and
//     only a process that runs on and has seen a higher one. A look has to come
//     before others have written so much that the counter is past that again,
//     and after the last of the rows: nobody hears of those that come later.
//   - That writes are lost, when the files of the server were put back, as from
//     a snapshot of its disk, and no process runs on that has seen more than
//     they hold. Every watch begins again then, but LostAt stays as it was.
//     Another server, or tables that were made anew, are always found.
//
// # Several processes
//
// What a process sees of the writes of the others, on PostgreSQL:
//
//   - A read or a list has every write that was answered before it began,
//     whichever process made it. So has a write: conflicts, owners and names
//     that are taken are the same for all.
//   - A watch, and with it a cache, comes a little later. A write announces
//     itself, and the watches of its kinds read then: usually after some
//     milliseconds, as those of the process that wrote. An announcement can get
//     lost, so each process also looks at the counter every 5 s, and every
//     second while it cannot listen (lookout). So a watch is 5 s late at most
//     while the connections of its process work. They may also die without a
//     word, as when a firewall between has forgotten them. If new ones work, a
//     watch is 14 s late at most then: 10 s until a look has failed, and twice
//     2 s, for it may be given two dead readers before a new one
//     (postgresDialect.pool). A read that was on its way at that moment, or
//     that began within a second after another one, ends only after its 30 s.
//     When all four readers have one, the watches wait for that.
//   - Each watch has every change, once, and in the order of the revisions,
//     which is the same in all processes. Only the changes that came while it
//     was busy may be one event, as with one process.
//   - The resourceVersion of one process is good in every other one: for an
//     update, and for a watch that goes on there.
//
// A watch that cannot read the database, for its connection is broken or the
// server is away, keeps its place and tries again, for as long as its client is
// there (Store.follow). After more than an hour it gets 410. So does one that
// needs a deletion that is forgotten (compactions), whichever process forgot
// it: every process forgets them, one after the other. The time for that goes
// by the clock of the server. Each process keeps when its looks had no answer
// (Store.Absences), for those who count time by what is stored.
//
// The announcements go to every user of the database. They have the revision
// and the kinds, and no names. The server ends the transactions that announce
// something one after the other, those of its other databases too: where
// somebody else's waits for a standby, meshi's writes wait for that, and fail
// after 15 s.
//
// The store does not choose which process does what is to be done once. That is
// internal/leader, with a Lease in the database. A write that is made with
// AsLeader is stored only while that Lease names its process, and while the
// database has lost nothing since that process took the lead (leader.go).
package sqlstore
