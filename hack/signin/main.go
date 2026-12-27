// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command signin signs a person in to a meshi of the tests, as the sign-in
// page does, and prints what the API answers them then:
//
//	meshi user initial-password | signin -state admin.json -own Own-password-of-15 -get /api/v1/session
//
// The first time it reads the one-time password from its standard input, sets
// up an authenticator app when meshi asks for one, and chooses the password of
// -own. It keeps both in the file of -state, and signs in with them when there
// is that file. So it is for a meshi that nobody else uses: the tests of the
// packages (packaging/test.sh) and of the Docker Compose files. With -terminal it
// opens the WebSocket of a terminal then, and prints what meshi says to a page that
// says nothing.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ofzhur/meshi/internal/testsignin"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "signin:", err)
		os.Exit(1)
	}
}

func run() error {
	url := flag.String("url", "http://127.0.0.1:8080", "where meshi is")
	name := flag.String("name", "admin", "the user")
	state := flag.String("state", "", "file with the password and the app of the user")
	own := flag.String("own", "", "password to choose when meshi asks for one")
	get := flag.String("get", "/api/v1/session", "path of the API to print")
	terminal := flag.String("terminal", "", "path of a terminal on a host in the API, to open in the place of -get")
	connect := flag.String("connect", "", "address to connect to, whatever the name in -url is")
	ca := flag.String("ca", "", "file with the certificate authority to trust")
	flag.Parse()
	if *state == "" {
		return errors.New("-state is missing")
	}
	person := testsignin.Person{Name: *name, Next: *own}
	b, err := os.ReadFile(*state)
	switch {
	case err == nil:
		err = json.Unmarshal(b, &person)
	case errors.Is(err, fs.ErrNotExist):
		b, err = io.ReadAll(os.Stdin)
		person.Password = strings.TrimSpace(string(b))
	}
	if err != nil {
		return err
	}
	transport, err := transportTo(*connect, *ca)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	session, err := person.SignIn(ctx, *url, transport)
	if err != nil {
		return err
	}
	if b, err = json.Marshal(person); err != nil {
		return err
	}
	if err := os.WriteFile(*state, b, 0o600); err != nil {
		return err
	}
	fmt.Println("steps:", strings.Join(session.Steps, " "))
	if *terminal != "" {
		message, err := session.Terminal(ctx, *terminal)
		if err != nil {
			return fmt.Errorf("a terminal at %s: %w", *terminal, err)
		}
		fmt.Println(message)
		return nil
	}
	var answer json.RawMessage
	if err := session.Do(ctx, http.MethodGet, *get, nil, &answer); err != nil {
		return fmt.Errorf("GET %s: %w", *get, err)
	}
	fmt.Println(string(answer))
	return nil
}

// transportTo connects to address, where it is given, and trusts the
// certificate authority in the file ca beside those of the system.
func transportTo(address, ca string) (*http.Transport, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if address != "" {
		t.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, address)
		}
	}
	if ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%s has no certificate", ca)
		}
		t.TLSClientConfig = &tls.Config{RootCAs: roots}
	}
	return t, nil
}
