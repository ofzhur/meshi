// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func parse(t *testing.T, args ...string) Options {
	t.Helper()
	o := DefaultOptions()
	fs := flag.NewFlagSet("meshi", flag.ContinueOnError)
	o.BindFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatalf("parsing %v: %v", args, err)
	}
	return o
}

func TestFlagsDefaults(t *testing.T) {
	o, err := parse(t).Complete()
	if err != nil {
		t.Fatal(err)
	}
	want := Options{
		APIBindAddress: ":8080", HealthProbeBindAddress: ":8081", MetricsBindAddress: ":8082",
		DefaultNamespace: "default", DefaultSyncInterval: 15 * time.Minute, MaxConcurrentOperations: 4,
		AuthMode: "token", TokensDir: "/etc/meshi/tokens",
		MaxAutomaticOperationsPerAccount: 2, AcquisitionForNewAccounts: true,
	}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("defaults:\n got %+v\nwant %+v", o, want)
	}
}

func TestFlagsAll(t *testing.T) {
	o, err := parse(t,
		"--api-bind-address=127.0.0.1:9080", "--health-probe-bind-address=:9081", "--metrics-bind-address=0",
		"--leader-elect", "--leader-election-namespace=meshi-system", "--watch-namespaces= team-a,team-b,,team-a ",
		"--default-namespace=team-b", "--cluster-namespaces=clusters, clusters-test,", "--multi-namespace", "--default-sync-interval=30m", "--max-concurrent-operations=8",
		"--max-automatic-operations-per-account=5", "--acquisition-for-new-accounts=false",
		"--auth-mode=none", "--tokens-dir=/run/tokens", "--ui-dir=/srv/ui", "--ump-storage=https://mirror.example.com/dl",
	).Complete()
	if err != nil {
		t.Fatal(err)
	}
	want := Options{
		APIBindAddress: "127.0.0.1:9080", HealthProbeBindAddress: ":9081", MetricsBindAddress: "0",
		LeaderElect: true, LeaderElectionNamespace: "meshi-system", WatchNamespaces: []string{"team-a", "team-b"},
		DefaultNamespace: "team-b", ClusterNamespaces: []string{"clusters", "clusters-test"}, MultiNamespace: true, DefaultSyncInterval: 30 * time.Minute, MaxConcurrentOperations: 8,
		AuthMode: "none", TokensDir: "/run/tokens", UIDir: "/srv/ui", UmpStorage: "https://mirror.example.com/dl",
		MaxAutomaticOperationsPerAccount: 5,
	}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("flags:\n got %+v\nwant %+v", o, want)
	}
}

func TestDefaultNamespaceFromWatchNamespaces(t *testing.T) {
	o, err := parse(t, "--watch-namespaces=team-a,team-b").Complete()
	if err != nil {
		t.Fatal(err)
	}
	if o.DefaultNamespace != "team-a" {
		t.Errorf("default namespace %q, want the first watched one, team-a", o.DefaultNamespace)
	}
	// Zero values take the defaults too (programs that embed the manager).
	o, err = Options{APIBindAddress: ":8080", TokensDir: "/t"}.Complete()
	if err != nil {
		t.Fatal(err)
	}
	if o.DefaultNamespace != "default" || o.DefaultSyncInterval != 15*time.Minute || o.MaxConcurrentOperations != 4 || o.MaxAutomaticOperationsPerAccount != 2 || o.AuthMode != "token" {
		t.Errorf("zero values: %+v", o)
	}
}

func TestOptionsRefused(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--auth-mode=basic"}, `--auth-mode "basic": use token or none`},
		{[]string{"--tokens-dir="}, "--tokens-dir is empty"},
		{[]string{"--api-bind-address=0"}, "--api-bind-address is empty"},
		{[]string{"--api-bind-address=8080"}, "--api-bind-address: address 8080: missing port in address"},
		{[]string{"--default-sync-interval=30s"}, "--default-sync-interval 30s is shorter than 1m0s"},
		{[]string{"--max-concurrent-operations=-1"}, "--max-concurrent-operations -1"},
		{[]string{"--max-automatic-operations-per-account=-1"}, "--max-automatic-operations-per-account -1"},
		{[]string{"--watch-namespaces=Team_A"}, `--watch-namespaces: "Team_A" is not a namespace name`},
		{[]string{"--default-namespace=a.b"}, `--default-namespace: "a.b" is not a namespace name`},
		{[]string{"--leader-election-namespace=-x"}, `--leader-election-namespace: "-x" is not a namespace name`},
		{[]string{"--watch-namespaces=team-a", "--default-namespace=default"}, `--default-namespace "default" is not one of --watch-namespaces team-a`},
		{[]string{"--cluster-namespaces=clusters,Team_A"}, `--cluster-namespaces: "Team_A" is not a namespace name`},
		{[]string{"--cluster-namespaces=clusters,default"}, "--cluster-namespaces: default is a namespace of the inventory"},
		{[]string{"--cluster-namespaces=team-a", "--default-namespace=team-a"}, "--cluster-namespaces: team-a is a namespace of the inventory"},
		{[]string{"--cluster-namespaces=team-b", "--watch-namespaces=team-a,team-b"}, "--cluster-namespaces: team-b is a namespace of the inventory"},
	} {
		_, err := parse(t, tc.args...).Complete()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want an error with %q", tc.args, err, tc.want)
		}
	}
	// Every problem is named at once.
	_, err := parse(t, "--auth-mode=x", "--max-concurrent-operations=-2").Complete()
	if err == nil || !strings.Contains(err.Error(), "--auth-mode") || !strings.Contains(err.Error(), "--max-concurrent-operations") {
		t.Errorf("two problems: %v", err)
	}
}

// TestUmpStorage: the storage's URL has no credentials, and a refused one
// shows none of them.
func TestUmpStorage(t *testing.T) {
	for _, ok := range []string{"", "https://mirror.example.com/dl", "http://192.0.2.10:8080"} {
		o, err := parse(t, "--ump-storage="+ok).Complete()
		if err != nil || o.UmpStorage != ok {
			t.Errorf("%q: %q, %v", ok, o.UmpStorage, err)
		}
	}
	const user, password = "mirror-user", "mirror-password"
	for url, want := range map[string]string{
		"mirror.example.com/dl":                                           "is not an http or https URL",
		"ftp://mirror.example.com/dl":                                     "is not an http or https URL",
		"https:///dl":                                                     "names no host",
		"https://mirror.example.com/dl?token=" + password:                 "has a query or a fragment",
		"https://mirror.example.com/dl#" + password:                       "has a query or a fragment",
		"https://" + user + "@mirror.example.com/dl":                      "holds an @",
		"https://" + user + ":" + password + "@mirror.example.com/dl":     "holds an @",
		"https://" + user + ":" + password + "@mirror.example.com:abc/dl": "holds an @",
		// a password that is not escaped moves into the port, the path,
		// the query or the fragment
		"https://" + user + ":" + password + "/x@mirror.example.com/dl":   "holds an @",
		"https://" + user + ":" + password + "#x@mirror.example.com/dl":   "holds an @",
		"https://" + user + ":" + password + "?x@mirror.example.com/dl":   "holds an @",
		"https://" + user + ":12345/" + password + "@mirror.example.com/": "holds an @",
		"https://" + user + ":12345#" + password + "@mirror.example.com/": "holds an @",
		"https://mirror.example.com:" + password + "/dl":                  "not a URL",
	} {
		_, err := parse(t, "--ump-storage="+url).Complete()
		if err == nil || !strings.Contains(err.Error(), "--ump-storage: ") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", url, err, want)
			continue
		}
		if strings.Contains(err.Error(), user) || strings.Contains(err.Error(), password) {
			t.Errorf("%s: the message shows the credentials: %v", url, err)
		}
	}
}

func TestLeaderElectionNamespace(t *testing.T) {
	old := namespaceFile
	t.Cleanup(func() { namespaceFile = old })
	dir := t.TempDir()

	if ns, err := leaderElectionNamespace("from-flag"); err != nil || ns != "from-flag" {
		t.Errorf("flag: %q, %v", ns, err)
	}
	namespaceFile = filepath.Join(dir, "missing")
	if _, err := leaderElectionNamespace(""); err == nil || !strings.Contains(err.Error(), "--leader-election-namespace") {
		t.Errorf("outside a pod: %v", err)
	}
	namespaceFile = filepath.Join(dir, "namespace")
	if err := os.WriteFile(namespaceFile, []byte("meshi-system\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ns, err := leaderElectionNamespace(""); err != nil || ns != "meshi-system" {
		t.Errorf("in a pod: %q, %v", ns, err)
	}
	if err := os.WriteFile(namespaceFile, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := leaderElectionNamespace(""); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("empty namespace file: %v", err)
	}
}

func TestUIFS(t *testing.T) {
	embedded, err := uiFS("")
	if err != nil || embedded == nil {
		t.Fatalf("embedded: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	fsys, err := uiFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := fs.ReadFile(fsys, "index.html"); err != nil || string(b) != "<!doctype html>" {
		t.Errorf("--ui-dir: %q, %v", b, err)
	}
	if _, err := uiFS(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "--ui-dir") {
		t.Errorf("missing directory: %v", err)
	}
	if _, err := uiFS(filepath.Join(dir, "index.html")); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a file: %v", err)
	}
}

// TestFlagsAuth: the flags of authentication, and --tokens-dir empty
// with --auth-config.
func TestFlagsAuth(t *testing.T) {
	authConfig := filepath.Join(t.TempDir(), "auth.yaml")
	o, err := parse(t,
		"--auth-config="+authConfig, "--tokens-dir=", "--system-namespace=meshi-system",
		"--allowed-hosts=meshi.example.com, 192.0.2.7,meshi.example.com", "--trusted-proxies=10.0.0.0/8,192.0.2.1", "--node-addresses=192.0.2.8,2001:db8::8",
	).Complete()
	if err != nil {
		t.Fatal(err)
	}
	if o.AuthConfig != authConfig || o.TokensDir != "" || o.SystemNamespace != "meshi-system" ||
		!reflect.DeepEqual(o.AllowedHosts, []string{"meshi.example.com", "192.0.2.7"}) ||
		!reflect.DeepEqual(o.TrustedProxies, []string{"10.0.0.0/8", "192.0.2.1"}) || !reflect.DeepEqual(o.NodeAddresses, []string{"192.0.2.8", "2001:db8::8"}) {
		t.Errorf("flags: %+v", o)
	}
	if !o.signInPossible() {
		t.Error("auth mode token with --auth-config: sign-in sessions are possible")
	}

	o, err = parse(t, "--auth-mode=none", "--proxy-user-header=X-Forwarded-User", "--trusted-proxies=10.0.0.0/8").Complete()
	if err != nil {
		t.Fatal(err)
	}
	if o.ProxyUserHeader != "X-Forwarded-User" || o.signInPossible() || o.SystemNamespace != "" {
		t.Errorf("auth mode none: %+v", o)
	}
	// The proxies may come from auth.yaml.
	if _, err := parse(t, "--auth-mode=none", "--proxy-user-header=X-Forwarded-User", "--auth-config="+authConfig).Complete(); err != nil {
		t.Errorf("proxies in auth.yaml: %v", err)
	}
}

// TestSystemNamespace: --system-namespace defaults to the pod's
// namespace when sign-in sessions are possible, and is needed outside a
// pod; without --auth-config nothing is read.
func TestSystemNamespace(t *testing.T) {
	old := namespaceFile
	t.Cleanup(func() { namespaceFile = old })
	dir := t.TempDir()
	authConfig := filepath.Join(dir, "auth.yaml")

	namespaceFile = filepath.Join(dir, "missing")
	if o, err := parse(t).Complete(); err != nil || o.SystemNamespace != "" {
		t.Errorf("without --auth-config: %q, %v", o.SystemNamespace, err)
	}
	if o, err := parse(t, "--auth-mode=none", "--auth-config="+authConfig).Complete(); err != nil || o.SystemNamespace != "" {
		t.Errorf("auth mode none: %q, %v", o.SystemNamespace, err)
	}
	_, err := parse(t, "--auth-config="+authConfig).Complete()
	if err == nil || !strings.Contains(err.Error(), "--auth-config needs --system-namespace when meshi does not run in a pod") {
		t.Errorf("outside a pod: %v", err)
	}
	if o, err := parse(t, "--auth-config="+authConfig, "--system-namespace=meshi").Complete(); err != nil || o.SystemNamespace != "meshi" {
		t.Errorf("the flag: %q, %v", o.SystemNamespace, err)
	}

	namespaceFile = filepath.Join(dir, "namespace")
	if err := os.WriteFile(namespaceFile, []byte("meshi-system\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if o, err := parse(t, "--auth-config="+authConfig).Complete(); err != nil || o.SystemNamespace != "meshi-system" {
		t.Errorf("in a pod: %q, %v", o.SystemNamespace, err)
	}
	if o, err := parse(t, "--auth-config="+authConfig, "--system-namespace=other").Complete(); err != nil || o.SystemNamespace != "other" {
		t.Errorf("the flag in a pod: %q, %v", o.SystemNamespace, err)
	}
	if err := os.WriteFile(namespaceFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := parse(t, "--auth-config="+authConfig).Complete(); err == nil || !strings.Contains(err.Error(), "--system-namespace") || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("an empty namespace file: %v", err)
	}
}

func TestAuthOptionsRefused(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--tokens-dir="}, "it may be empty only with --auth-config"},
		{[]string{"--tokens-dir=" + file}, "is not a directory"},
		{[]string{"--auth-config=" + dir, "--system-namespace=meshi"}, "is a directory; name the file, as " + dir + "/auth.yaml"},
		{[]string{"--allowed-hosts=https://meshi.example.com"}, `--allowed-hosts: allowed host "https://meshi.example.com" is not a host name or an IP address`},
		{[]string{"--allowed-hosts=meshi.example.com:8443"}, "--allowed-hosts"},
		{[]string{"--node-addresses=192.0.2.8,node-1"}, `--node-addresses: "node-1" is not an IP address`},
		{[]string{"--trusted-proxies=10.0.0.0/33"}, `--trusted-proxies: trusted proxy "10.0.0.0/33" is not a CIDR`},
		{[]string{"--proxy-user-header=X-Forwarded-User", "--trusted-proxies=10.0.0.1"}, "--proxy-user-header X-Forwarded-User needs --auth-mode none"},
		{[]string{"--auth-mode=none", "--proxy-user-header=X-Forwarded-User"}, "needs the proxy's address in --trusted-proxies"},
		{[]string{"--auth-mode=none", "--proxy-user-header=X User", "--trusted-proxies=10.0.0.1"}, `--proxy-user-header "X User" is not a header name`},
		{[]string{"--system-namespace=Meshi_System"}, `--system-namespace: "Meshi_System" is not a namespace name`},
	} {
		_, err := parse(t, tc.args...).Complete()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: got %v, want an error with %q", tc.args, err, tc.want)
		}
	}
	o := parse(t)
	o.DevelopmentIdleTimeout = -time.Second
	if _, err := o.Complete(); err == nil || !strings.Contains(err.Error(), "the development idle timeout -1s is negative") {
		t.Errorf("a negative development idle timeout: %v", err)
	}
}

func TestListFlag(t *testing.T) {
	var l listFlag
	if err := l.Set(" a, b,,a ,c "); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual([]string(l), []string{"a", "b", "c"}) || l.String() != "a,b,c" {
		t.Errorf("list %q", l)
	}
	if err := l.Set(""); err != nil || l != nil {
		t.Errorf("an empty value: %q, %v", l, err)
	}
	if (*listFlag)(nil).String() != "" {
		t.Error("a nil list is not empty")
	}
	for _, h := range []string{"X-Forwarded-User", "x_user", "Remote-User"} {
		if !headerName(h) {
			t.Errorf("%q is a header name", h)
		}
	}
	for _, h := range []string{"", "X User", "X:User", "X-Üser"} {
		if headerName(h) {
			t.Errorf("%q is no header name", h)
		}
	}
}
