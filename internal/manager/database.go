// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
	"github.com/ofzhur/meshi/internal/sdnotify"
	"github.com/ofzhur/meshi/internal/sqlstore"
)

// DatabaseVariable is the environment variable that names the database
// when the flag --database does not.
const DatabaseVariable = "MESHI_DATABASE"

// What is different by default with a database (docs/design.md, "Flags").
const (
	// DatabaseSystemNamespace is meshi's own namespace.
	DatabaseSystemNamespace = "meshi"
	// databaseHost is where the API, the UI, the probes and the metrics
	// listen: nobody else's machine reaches them.
	databaseHost = "127.0.0.1"
	// tokensName is the directory of the token files, beside the database.
	tokensName = "tokens"
)

// databasePrefix is what --database begins with.
const databasePrefix = "sqlite:"

// databaseName is what the messages call Database: the flag or the
// variable that it comes from.
func (o Options) databaseName() string {
	if o.databaseFrom == "" {
		return "--database"
	}
	return o.databaseFrom
}

// databaseFile is the file that Database names. Its errors do not repeat
// the value: of another kind of database it may hold a password.
func (o Options) databaseFile() (string, error) {
	file, ok := strings.CutPrefix(o.Database, databasePrefix)
	switch {
	case !ok:
		return "", fmt.Errorf("%s must be %s<file>, such as %s/var/lib/meshi/meshi.db, or the URL of a database on a PostgreSQL server, such as %s; meshi knows no other database",
			o.databaseName(), databasePrefix, databasePrefix, examplePostgres)
	case file == "":
		return "", fmt.Errorf("%s names no file: write it right after the colon, as in %s/var/lib/meshi/meshi.db", o.databaseName(), databasePrefix)
	case strings.HasPrefix(file, "//"):
		return "", fmt.Errorf("%s is no URL: write the file right after the colon, as in %s/var/lib/meshi/meshi.db", o.databaseName(), databasePrefix)
	case strings.Contains(file, "://"):
		return "", fmt.Errorf("%s has a URL behind %s, which is for a file: for a database on a PostgreSQL server leave that word out, as in %s", o.databaseName(), databasePrefix, examplePostgres)
	}
	return file, nil
}

// databaseKeyFile is the key file of the database in file.
func (o Options) databaseKeyFile(file string) string {
	if o.DatabaseKeyFile != "" {
		return o.DatabaseKeyFile
	}
	return file + ".key"
}

// CompleteFlags finishes options that fs has parsed (BindFlags), where it
// matters whether a flag was given. It takes --database from getenv when
// the flag was not given, and with a database it gives the addresses and
// --tokens-dir other defaults, asks getenv whether this is a container, and
// refuses --kubeconfig, which is no flag of BindFlags. Without a database it
// changes nothing. A --database, --database-key-file,
// --database-password-file or --sign-in that is given and empty is refused, as
// from a script whose variable is not set: who writes the flag wants neither a
// cluster, nor the key beside the database, nor a server that asks for no
// password, nor another way to sign in than the one they wrote down. The URL of
// a database in any other flag is refused before something repeats it.
func (o *Options) CompleteFlags(fs *flag.FlagSet, getenv func(string) string) error {
	given, elsewhere := map[string]bool{}, ""
	fs.Visit(func(f *flag.Flag) {
		given[f.Name] = true
		if f.Name != "database" && strings.Contains(strings.ToLower(f.Value.String()), "postgre") && strings.Contains(f.Value.String(), "://") {
			elsewhere = f.Name
		}
	})
	if elsewhere != "" {
		return fmt.Errorf("--%s has the URL of a database, which is not repeated here, as a password may be in it: write it into $%s, or without the password behind --database=", elsewhere, DatabaseVariable)
	}
	if given["database-key-file"] && o.DatabaseKeyFile == "" {
		return errors.New("--database-key-file is empty: name a file, or leave the flag out to have the key beside the database")
	}
	if given["database-password-file"] && o.DatabasePasswordFile == "" {
		return errors.New("--database-password-file is empty: name a file, or leave the flag out when the server asks for no password")
	}
	if given["sign-in"] && o.SignIn == "" {
		return errors.New("--sign-in is empty: use " + signInValues + ", or leave the flag out")
	}
	if !given["database"] {
		o.Database = getenv(DatabaseVariable)
		if o.Database == "" {
			return nil
		}
		o.databaseFrom = "$" + DatabaseVariable
	}
	if o.Database == "" {
		return fmt.Errorf("--database is empty: write %s<file> or %s, or leave the flag out to keep everything in Kubernetes", databasePrefix, formPostgres)
	}
	if given["kubeconfig"] {
		return fmt.Errorf("--kubeconfig does not go with %s: meshi keeps everything in the database, and reaches no cluster. Leave one of them out", o.databaseName())
	}
	var file string
	var err error
	if o.onPostgres() {
		_, err = o.postgres()
	} else {
		file, err = o.databaseFile()
	}
	if err != nil {
		return err
	}
	for name, address := range map[string]*string{
		"api-bind-address": &o.APIBindAddress, "health-probe-bind-address": &o.HealthProbeBindAddress, "metrics-bind-address": &o.MetricsBindAddress,
	} {
		if !given[name] {
			*address = databaseHost + *address // which is a port with a colon
		}
	}
	o.container = getenv(ContainerVariable) != ""
	if !given["tokens-dir"] {
		o.defaultTokens = true
		if o.onPostgres() {
			// In the database: every meshi on it needs the same ones.
			o.TokensDir, o.tokenSecret = "", true
		} else {
			o.TokensDir = filepath.Join(filepath.Dir(absolute(file)), tokensName)
		}
		o.makeTokens = o.AuthMode != apiserver.AuthModeNone && o.AuthConfig == ""
	}
	return nil
}

// validateDatabase checks the options of a database, and refuses those
// that mean nothing with one.
func (o Options) validateDatabase() []error {
	if o.onPostgres() || o.shared() {
		return o.validatePostgres()
	}
	var errs []error
	if o.Database == "" {
		if o.DatabaseKeyFile != "" {
			errs = append(errs, errors.New("--database-key-file needs --database: without it there is nothing to encrypt"))
		}
		if o.DatabasePasswordFile != "" {
			errs = append(errs, errors.New("--database-password-file needs --database with the URL of a database on a PostgreSQL server, such as "+examplePostgres))
		}
		return errs
	}
	if _, err := o.databaseFile(); err != nil {
		errs = append(errs, err)
	}
	if o.DatabasePasswordFile != "" {
		errs = append(errs, fmt.Errorf("--database-password-file does not go with %s: the database is a file, which has no password. Leave it out", o.databaseName()))
	}
	if o.LeaderElect {
		errs = append(errs, fmt.Errorf("--leader-elect does not go with %s: only one meshi at a time has a database open, so there is nobody to elect. Leave it out", o.databaseName()))
	}
	if o.LeaderElectionNamespace != "" {
		errs = append(errs, fmt.Errorf("--leader-election-namespace does not go with %s: there is no leader election. Leave it out", o.databaseName()))
	}
	return errs
}

// Database is a database of meshi's own while this process has it open.
type Database struct {
	store *sqlstore.Store
	log   logr.Logger
	// path is the file with symbolic links resolved, beside which the socket
	// for the commands is. It is empty for a database on a server: a command
	// opens that itself.
	path string
	// keyFile is the file with the keys.
	keyFile string
	// signIn is how people sign in (settleSignIn).
	signIn signIn
	// tokenFiles are the token files as they were when checkTokenFile last
	// looked at them.
	tokenFiles map[string]fs.FileInfo
}

// OpenDatabase opens the database of opts and makes what is missing: the file,
// or the tables in an empty database on a server, the key file, and with
// CompleteFlags' default of --tokens-dir the shared tokens, where they are the
// way to sign in (settleSignIn). It makes
// none of them when meshi cannot listen at its address: that decides how
// people sign in, and a wrong one would decide for good. Its errors are for
// the person who starts meshi.
func OpenDatabase(ctx context.Context, opts Options) (*Database, error) {
	opts, err := opts.Complete()
	if err != nil {
		return nil, err
	}
	if opts.onPostgres() {
		return openPostgres(ctx, opts)
	}
	file, err := opts.databaseFile()
	if err != nil {
		return nil, err
	}
	keyFile := opts.databaseKeyFile(file)
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		return nil, err
	}
	log := opts.logger().WithName("database")
	store, opened, err := openStore(ctx, sqlstore.Options{File: file, KeyFile: keyFile, CRDs: crds, Log: log, First: opts.firstObjects()}, func() error {
		return checkAddress(ctx, "the API and the UI (--api-bind-address)", opts.APIBindAddress)
	})
	if err != nil {
		return nil, err
	}
	log.Info(opened, "file", absolute(file), "keyFile", absolute(keyFile))
	db := &Database{store: store, log: log, keyFile: absolute(keyFile), tokenFiles: map[string]fs.FileInfo{}}
	if db.path, err = sqlstore.Path(file); err != nil {
		return nil, errors.Join(err, store.Close())
	}
	if err := db.begin(ctx, opts, append(directories(file), directories(keyFile)...)); err != nil {
		return nil, err
	}
	return db, nil
}

// begin does what every start does with its open database. dirs are the
// directories of meshi's own files. After an error the database is closed.
func (d *Database) begin(ctx context.Context, opts Options, dirs []string) error {
	if err := metrics.Registry.Register(d.store.Metrics()); err != nil {
		return errors.Join(fmt.Errorf("the metrics of the database: %w", err), d.store.Close())
	}
	if err := d.settleSignIn(ctx, opts); err != nil {
		return errors.Join(err, d.Close())
	}
	// With the lock of the database, so that two starts at once do not both
	// make them; on a server the Secret can be made once. Where people have
	// accounts of their own, nobody has asked for a token that opens
	// everything, and it might stay unknown.
	if opts.makeTokens && d.signIn.word == SignInToken {
		if err := d.makeTokens(ctx, opts); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				err = fmt.Errorf("%w: the user who runs meshi needs the right to make files there; or name a directory with tokens of your own with --tokens-dir", err)
			}
			return errors.Join(fmt.Errorf("making the tokens: %w", err), d.Close())
		}
	}
	if opts.AuthMode == apiserver.AuthModeToken && opts.TokensDir != "" {
		for _, role := range token.Roles {
			d.checkTokenFile(opts.TokensDir, role)
		}
		dirs = append(dirs, absolute(opts.TokensDir))
	}
	checkDirectories(dirs, d.log)
	return nil
}

// lockWait is how long a start waits for another process that has the
// database open. One of meshi's commands that came first, as people type
// one right after the start, is done by then; another meshi is not.
const lockWait = 5 * time.Second

// openStore opens the database of opts, and waits for lockWait while
// another process has it open, unless ctx ends before. opened is what the
// log says of it. An error of before leaves everything as it is.
func openStore(ctx context.Context, opts sqlstore.Options, before func() error) (store *sqlstore.Store, opened string, err error) {
	file, err := sqlstore.OpenFile(opts.File, true)
	for end := time.Now().Add(lockWait); err == nil && file.InUse() && ctx.Err() == nil && time.Now().Before(end); {
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
			file, err = sqlstore.OpenFile(opts.File, true)
		}
	}
	if err != nil {
		return nil, "", err
	}
	// With the lock: another meshi on this database has the address too, and
	// whoever had it until now may have made the database, as a restore does.
	if !file.InUse() {
		if err := before(); err != nil {
			return nil, "", errors.Join(err, file.Close())
		}
	}
	opened = "opened the database"
	if _, err := os.Stat(file.Name()); errors.Is(err, fs.ErrNotExist) {
		opened = "made a new, empty database"
	}
	store, err = file.Open(ctx, opts) // an ErrInUse when it still is
	return store, opened, err
}

// Config is a client configuration of the database.
func (d *Database) Config() *rest.Config {
	// Writes that name no field manager get the program's name, as an API
	// server takes it from the client.
	return d.store.RESTConfig(filepath.Base(os.Args[0]))
}

// Run is Run with everything kept in the database. It does not close it.
// When the database is not for this meshi any more, Run stops as when ctx
// ends, and says why.
func (d *Database) Run(ctx context.Context, opts Options) error {
	// The manager would find that out beside everything else that it starts,
	// and meshi could say that it is ready right before it ends.
	if opts.MetricsBindAddress != "0" { // no metrics
		if err := checkAddress(ctx, "the metrics (--metrics-bind-address)", opts.MetricsBindAddress); err != nil {
			return err
		}
	}
	opts.database, opts.builtIn = d, d.signIn.settings
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	over := d.store.Over()
	forget := context.AfterFunc(over, stop)
	defer forget()
	err := Run(ctx, d.Config(), opts)
	return errors.Join(context.Cause(over), err)
}

// checkAddress fails when meshi cannot listen on address, which is for what,
// as when another program has the port or the machine does not have the
// address.
func checkAddress(ctx context.Context, what, address string) error {
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return l.Close()
}

// Close closes the database. Nothing may run on it any more.
func (d *Database) Close() error {
	metrics.Registry.Unregister(d.store.Metrics())
	return d.store.Close()
}

// ready is the readiness check "database": it passes while meshi can read
// the database. One that cannot be written, as with a full disk, does not
// count: reads go on.
func (d *Database) ready(req *http.Request) error { return d.store.Ping(req.Context()) }

// absolute is file as the log names it: nobody has to know the directory
// that meshi was started in.
func absolute(file string) string {
	if abs, err := filepath.Abs(file); err == nil {
		return abs
	}
	return file
}

// addDatabase adds to mgr what meshi has with a database only: the
// readiness check, the socket for its commands where the database is a file,
// and the message that says that meshi is ready.
func addDatabase(mgr ctrl.Manager, opts Options, ready *readiness, srv *apiserver.Server, stack *authStack, rec audit.Recorder, log logr.Logger) error {
	if err := ready.add("database", opts.database.ready); err != nil {
		return err
	}
	checks := []healthz.Checker{apiListening(srv)}
	if opts.database.path != "" {
		commands, err := opts.database.commands(mgr, opts, stack, rec, log.WithName("commands"))
		if err != nil {
			return fmt.Errorf("setting up the commands: %w", err)
		}
		if err := mgr.Add(commands); err != nil {
			return fmt.Errorf("adding the commands to the manager: %w", err)
		}
		checks = append(checks, commands.Settled)
	}
	if stack != nil {
		checks = append(checks, stack.started) // the text names the command that shows the one-time password
	}
	if err := mgr.Add(&welcome{opts: opts, srv: srv, stack: stack, reader: mgr.GetAPIReader(), checks: checks, log: log}); err != nil {
		return fmt.Errorf("adding the message that meshi is ready: %w", err)
	}
	return nil
}

// welcome says where the UI is and how to sign in, once both work and the
// commands do too, and tells systemd the same. The controllers start
// meanwhile, so the log may go on with lines of theirs.
type welcome struct {
	opts   Options
	srv    *apiserver.Server
	stack  *authStack
	reader client.Reader // past the cache
	checks []healthz.Checker
	log    logr.Logger
}

var (
	_ manager.Runnable               = (*welcome)(nil)
	_ manager.LeaderElectionRunnable = (*welcome)(nil)
)

// NeedLeaderElection is false: a meshi that does not lead serves the UI as
// well, and systemd ends a service that does not say that it is ready.
func (w *welcome) NeedLeaderElection() bool { return false }

// Start implements manager.Runnable. The manager calls it when its cache
// has synced.
func (w *welcome) Start(ctx context.Context) error {
	defer w.tell(sdnotify.Stopping)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !w.ready() {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
	w.log.Info("meshi is ready: " + w.text(ctx))
	w.tell(sdnotify.Ready)
	<-ctx.Done()
	return nil
}

// tell tells systemd, where that has started meshi. meshi runs on when it
// cannot: systemd ends a service itself that it does not hear of.
func (w *welcome) tell(state string) {
	if err := sdnotify.Send(state); err != nil {
		w.log.Error(err, "systemd does not know what this service is doing")
	}
}

func (w *welcome) ready() bool {
	for _, check := range w.checks {
		if check(nil) != nil {
			return false
		}
	}
	return true
}

// text never has a token in it, only the file that has, or the command
// that shows it.
func (w *welcome) text(ctx context.Context) string {
	url := "http://" + browserAddress(w.srv.Addr())
	sessions := w.stack != nil && w.stack.gate.isOpen()
	if sessions {
		url = w.stack.gate.publicURL()
	}
	if w.opts.AuthMode == apiserver.AuthModeNone {
		return "open " + url + "; it asks nobody to sign in (--auth-mode none)"
	}
	admin, where := adminToken(w.opts.TokensDir)
	if w.opts.tokenSecret {
		admin, where = adminSecret(ctx, w.opts.tokenSource(w.reader), w.command("token show admin"))
	}
	if w.opts.builtIn != nil {
		text := w.accounts(ctx, w.opts.builtIn.File.PublicURL, sessions)
		if admin {
			text += ". The admin token works too, and " + where
		}
		return text
	}
	switch {
	case sessions && w.stack.gate.tokenSignIn() && admin:
		return "open " + url + " and sign in; the admin token is one way, and " + where
	case sessions && w.stack.gate.tokenSignIn() && !w.opts.noTokens():
		return "open " + url + " and sign in; if nobody can yet, " + w.command("user initial-password") +
			" shows the first administrator's one-time password, and " + w.command("token rotate admin") + " makes an admin token"
	case sessions:
		return "open " + url + " and sign in; " + w.command("user initial-password") + " shows the first administrator's one-time password while there is one"
	case admin:
		return "open " + url + " and sign in with the admin token; " + where
	}
	if w.opts.noTokens() {
		return "its UI is at " + url + ", but nobody can sign in: --tokens-dir is empty, and --auth-config sets no publicURL"
	}
	return "its UI is at " + url + ", but there is no admin token to sign in with: " + w.command("token rotate admin") + " makes one"
}

// accounts is the text where people sign in with the settings that meshi has
// built in, at url. sessions says that they can.
func (w *welcome) accounts(ctx context.Context, url string, sessions bool) string {
	if !sessions {
		return "its UI is at " + url + ", but nobody can sign in with an account yet: the lines above say why"
	}
	show := w.command("user initial-password")
	if first, err := w.stack.local.InitialPassword(ctx); err == nil {
		return "open " + url + " and sign in as " + first.Username + " with the one-time password, which is in the database and works until " +
			first.ExpiresAt.UTC().Format("2006-01-02 15:04 MST") + ": " + show + " shows it"
	}
	return "open " + url + " and sign in; if nobody can, " + show + " says what to do"
}

// command is one of meshi's commands for this database, to copy.
func (w *welcome) command(words string) string {
	if w.opts.onPostgres() {
		return "'" + w.opts.commandLine(words) + "'"
	}
	return fmt.Sprintf("'meshi %s --database %s%s'", words, databasePrefix, w.opts.database.path)
}

// adminToken says whether the admin role has a token, and where it is.
func adminToken(dir string) (ok bool, where string) {
	if dir == "" {
		return false, ""
	}
	file := tokenFile(dir, authz.RoleAdmin)
	b, err := os.ReadFile(file)
	text := strings.TrimSpace(string(b))
	switch {
	case err != nil || len(text) < token.MinLength:
		return false, ""
	case strings.HasPrefix(strings.ToLower(text), token.VerifierPrefix):
		return true, "its hash is in the file " + file
	}
	return true, "it is in the file " + file
}

// adminSecret is adminToken for tokens that are in the database, which show
// shows.
func adminSecret(ctx context.Context, src token.Source, show string) (ok bool, where string) {
	switch token.NewStore(token.Options{Source: src}).State(ctx, authz.RoleAdmin) {
	case token.StateVerifier:
		return true, "only its hash is in the database"
	case token.StateOK, token.StateUnread: // the command says if there is none
		return true, show + " shows it"
	}
	return false, ""
}

// browserAddress is the address that a browser on this machine reaches a
// listener at.
func browserAddress(a net.Addr) string {
	tcp, ok := a.(*net.TCPAddr)
	if !ok {
		return a.String()
	}
	if tcp.IP.IsUnspecified() {
		return net.JoinHostPort("localhost", fmt.Sprint(tcp.Port))
	}
	return tcp.String()
}

// tokenFile is the file of role's token in dir.
func tokenFile(dir string, role authz.Role) string { return absolute(filepath.Join(dir, string(role))) }

// directories are the directories that file is found through: its own,
// and for a symbolic link also that of the file it leads to.
func directories(file string) []string {
	file = absolute(file)
	dirs := []string{filepath.Dir(file)}
	if target, err := filepath.EvalSymlinks(file); err == nil {
		dirs = append(dirs, filepath.Dir(target))
	}
	return dirs
}

// checkDirectories warns of those of dirs that other users may write in.
// The files there are private, but whoever may write in the directory can
// put others in their place: a token of their own makes them admin.
func checkDirectories(dirs []string, log logr.Logger) {
	if runtime.GOOS == "windows" { // whose directories have no such mode
		return
	}
	var seen []fs.FileInfo
	for _, dir := range dirs {
		st, err := os.Stat(dir)
		if err != nil || slices.ContainsFunc(seen, func(other fs.FileInfo) bool { return os.SameFile(st, other) }) {
			continue
		}
		seen = append(seen, st)
		uid, other := sqlstore.OtherOwner(st)
		if !other && st.Mode().Perm()&0o022 == 0 {
			continue
		}
		details := []any{"directory", dir, "mode", st.Mode().Perm().String()}
		if other {
			details = append(details, "owner", uid)
		}
		log.Info("WARNING: other users can write in this directory, so they can put files of their own in the place of meshi's and become its administrator: "+
			"give it to the user who runs meshi (chown), and nobody else the right to write (chmod 700)", details...)
	}
}
