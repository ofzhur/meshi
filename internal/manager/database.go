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
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	"github.com/ofzhur/meshi/config/crd"
	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/auth/token"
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
		return "", fmt.Errorf("%s must be %s<file>, such as %s/var/lib/meshi/meshi.db; meshi knows no other database", o.databaseName(), databasePrefix, databasePrefix)
	case file == "":
		return "", fmt.Errorf("%s names no file: write it right after the colon, as in %s/var/lib/meshi/meshi.db", o.databaseName(), databasePrefix)
	case strings.HasPrefix(file, "//"):
		return "", fmt.Errorf("%s is no URL: write the file right after the colon, as in %s/var/lib/meshi/meshi.db", o.databaseName(), databasePrefix)
	}
	return file, nil
}

// CompleteFlags finishes options that fs has parsed (BindFlags), where it
// matters whether a flag was given. It takes --database from getenv when
// the flag was not given, and with a database it gives the addresses and
// --tokens-dir other defaults and refuses --kubeconfig, which is no flag
// of BindFlags. Without a database it changes nothing. A --database or
// --database-key-file that is given and empty is refused, as from a script
// whose variable is not set: who writes the flag wants neither a cluster
// nor the key beside the database.
func (o *Options) CompleteFlags(fs *flag.FlagSet, getenv func(string) string) error {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if given["database-key-file"] && o.DatabaseKeyFile == "" {
		return errors.New("--database-key-file is empty: name a file, or leave the flag out to have the key beside the database")
	}
	if !given["database"] {
		o.Database = getenv(DatabaseVariable)
		if o.Database == "" {
			return nil
		}
		o.databaseFrom = "$" + DatabaseVariable
	}
	if o.Database == "" {
		return fmt.Errorf("--database is empty: write %s<file>, or leave the flag out to keep everything in Kubernetes", databasePrefix)
	}
	if given["kubeconfig"] {
		return fmt.Errorf("--kubeconfig does not go with %s: meshi keeps everything in the database, and reaches no cluster. Leave one of them out", o.databaseName())
	}
	file, err := o.databaseFile()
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
	if !given["tokens-dir"] {
		o.TokensDir = filepath.Join(filepath.Dir(absolute(file)), tokensName)
		o.makeTokens = o.AuthMode != apiserver.AuthModeNone && o.AuthConfig == ""
	}
	return nil
}

// validateDatabase checks the options of a database, and refuses those
// that mean nothing with one.
func (o Options) validateDatabase() []error {
	if o.Database == "" {
		if o.DatabaseKeyFile != "" {
			return []error{errors.New("--database-key-file needs --database: without it there is nothing to encrypt")}
		}
		return nil
	}
	var errs []error
	if _, err := o.databaseFile(); err != nil {
		errs = append(errs, err)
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
	// tokenFiles are the token files as they were when checkTokenFile last
	// looked at them.
	tokenFiles map[string]fs.FileInfo
}

// OpenDatabase opens the database of opts and makes what is missing: the
// database, its key file, and with CompleteFlags' default of --tokens-dir
// the token files. Its errors are for the person who starts meshi.
func OpenDatabase(ctx context.Context, opts Options) (*Database, error) {
	opts, err := opts.Complete()
	if err != nil {
		return nil, err
	}
	file, err := opts.databaseFile()
	if err != nil {
		return nil, err
	}
	keyFile := opts.DatabaseKeyFile
	if keyFile == "" {
		keyFile = file + ".key"
	}
	crds, err := fs.Sub(crd.Bases, "bases")
	if err != nil {
		return nil, err
	}
	log := opts.logger().WithName("database")
	opened := "opened the database"
	if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
		opened = "made a new, empty database"
	}
	store, err := sqlstore.Open(ctx, sqlstore.Options{File: file, KeyFile: keyFile, CRDs: crds, Log: log})
	if err != nil {
		return nil, err
	}
	log.Info(opened, "file", absolute(file), "keyFile", absolute(keyFile))
	db := &Database{store: store, log: log, tokenFiles: map[string]fs.FileInfo{}}
	if err := metrics.Registry.Register(store.Metrics()); err != nil {
		return nil, errors.Join(fmt.Errorf("the metrics of the database: %w", err), store.Close())
	}
	// With the lock of the database, so that two starts at once do not both
	// make them.
	if opts.makeTokens {
		if err := makeTokens(opts.TokensDir, log); err != nil {
			if errors.Is(err, fs.ErrPermission) {
				err = fmt.Errorf("%w: the user who runs meshi needs the right to make files there; or name a directory with tokens of your own with --tokens-dir", err)
			}
			return nil, errors.Join(fmt.Errorf("making the tokens: %w", err), db.Close())
		}
	}
	dirs := append(directories(file), directories(keyFile)...)
	if opts.AuthMode == apiserver.AuthModeToken && opts.TokensDir != "" {
		for _, role := range tokenRoles {
			db.checkTokenFile(opts.TokensDir, role)
		}
		dirs = append(dirs, absolute(opts.TokensDir))
	}
	checkDirectories(dirs, log)
	return db, nil
}

// Config is a client configuration of the database.
func (d *Database) Config() *rest.Config {
	// Writes that name no field manager get the program's name, as an API
	// server takes it from the client.
	return d.store.RESTConfig(filepath.Base(os.Args[0]))
}

// Run is Run with everything kept in the database. It does not close it.
func (d *Database) Run(ctx context.Context, opts Options) error {
	opts.database = d
	return Run(ctx, d.Config(), opts)
}

// Close closes the database. Nothing may run on it any more.
func (d *Database) Close() error {
	metrics.Registry.Unregister(d.store.Metrics())
	return d.store.Close()
}

// ready is the readiness check "database": it passes while meshi can read
// the database. One that cannot be written, as with a full disk, does not
// count: meshi then still shows everything.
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
// readiness check, and the message that says that meshi is ready.
func addDatabase(mgr ctrl.Manager, opts Options, srv *apiserver.Server, stack *authStack, log logr.Logger) error {
	if err := mgr.AddReadyzCheck("database", opts.database.ready); err != nil {
		return fmt.Errorf("adding the database readiness check: %w", err)
	}
	checks := []healthz.Checker{apiListening(srv)}
	if stack != nil {
		checks = append(checks, stack.ready)
	}
	if err := mgr.Add(&welcome{opts: opts, srv: srv, stack: stack, checks: checks, log: log}); err != nil {
		return fmt.Errorf("adding the message that meshi is ready: %w", err)
	}
	return nil
}

// welcome says where the UI is and how to sign in, once both work. The
// controllers start meanwhile, so the log may go on with lines of theirs.
type welcome struct {
	opts   Options
	srv    *apiserver.Server
	stack  *authStack
	checks []healthz.Checker
	log    logr.Logger
}

var _ manager.Runnable = (*welcome)(nil)

// Start implements manager.Runnable. The manager calls it when its cache
// has synced.
func (w *welcome) Start(ctx context.Context) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for !w.ready() {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
	w.log.Info("meshi is ready: " + w.text())
	return nil
}

func (w *welcome) ready() bool {
	for _, check := range w.checks {
		if check(nil) != nil {
			return false
		}
	}
	return true
}

// text never has a token in it, only the file that has.
func (w *welcome) text() string {
	url := "http://" + browserAddress(w.srv.Addr())
	sessions := w.stack != nil && w.stack.gate.isOpen()
	if sessions {
		url = w.stack.gate.publicURL()
	}
	if w.opts.AuthMode == apiserver.AuthModeNone {
		return "open " + url + "; it asks nobody to sign in (--auth-mode none)"
	}
	// An operator writes a token with the umask there is, and the file's
	// directory may not be there yet.
	const private = "(mode 600, in a directory of mode 700, which you may have to make)"
	admin, where := adminToken(w.opts.TokensDir)
	switch {
	case sessions && w.stack.gate.tokenSignIn() && admin:
		return "open " + url + " and sign in; the admin token is one way, and " + where
	case sessions && w.stack.gate.tokenSignIn() && w.opts.TokensDir != "":
		// The first administrator's password is in a Secret, and nothing
		// shows one here.
		return fmt.Sprintf("open %s and sign in; if nobody can yet, write an admin token of at least %d characters into the file %s %s and sign in with it",
			url, token.MinLength, tokenFile(w.opts.TokensDir, authz.RoleAdmin), private)
	case sessions:
		return "open " + url + " and sign in"
	case admin:
		return "open " + url + " and sign in with the admin token; " + where
	}
	if w.opts.TokensDir == "" {
		return "its UI is at " + url + ", but nobody can sign in: --tokens-dir is empty, and --auth-config sets no publicURL"
	}
	return fmt.Sprintf("its UI is at %s, but there is no admin token to sign in with: write one of at least %d characters into the file %s %s",
		url, token.MinLength, tokenFile(w.opts.TokensDir, authz.RoleAdmin), private)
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
