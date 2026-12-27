// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/internal/apiserver"
	"github.com/ofzhur/meshi/internal/auth/config"
)

// This file decides how people sign in to a meshi with a database: with
// --sign-in, with what the database notes, or with neither.
//
// The note is an object in the database, and is made in the transaction that
// makes the tables. So a database without one is from a meshi that did not
// know --sign-in, or somebody has said with another flag how people sign in,
// and it stays with the shared tokens: moved, put back from a backup, brought
// up to date, or copied without the files beside it. And a first start that is
// killed at any moment leaves a new database, or one that has the note.
//
// The note goes one way only, from the tokens to people. A second factor that
// is off, and tokens in the place of people, are there while the flag says so:
// nobody finds them in a backup, or after somebody has taken the flag out.

// The values of --sign-in.
const (
	// SignInTwoFactor: people sign in with a password and the code of an app.
	SignInTwoFactor = "two-factor"
	// SignInPassword: with a password alone, which has to be longer.
	SignInPassword = "password"
	// SignInToken: with the shared tokens.
	SignInToken = "token"
)

// signInValues are they for a message.
const signInValues = SignInTwoFactor + ", " + SignInPassword + " or " + SignInToken

// ContainerVariable is the environment variable that meshi's image sets. An
// address like :8080 is then that of a container, which nobody reaches before
// somebody publishes a port, and does not count as one in the network.
const ContainerVariable = "MESHI_CONTAINER"

// The note, a Lease that nobody holds: the store has such objects already, so
// neither the tables nor their version change with it, and nothing in it is
// encrypted, so it outlives the key file.
const (
	signInNote       = "meshi-sign-in"
	signInAnnotation = "auth.meshi.zhurko.de/sign-in"
)

// signIn is how people sign in to a meshi with a database.
type signIn struct {
	// word is a value of --sign-in. It is empty where that has no say, with
	// --auth-config and --auth-mode none.
	word string
	// settings are those that meshi has built in for people, nil without.
	settings *config.Config
	// why says where nobody has asked for the tokens why it is not people, and
	// here that they could sign in at this address all the same.
	why  string
	here bool
	// only says where people can sign in when other machines may reach meshi.
	only string
}

// people says whether people sign in with accounts of their own.
func (o Options) people() bool { return o.SignIn == SignInTwoFactor || o.SignIn == SignInPassword }

// signInElsewhere says whether --auth-config or --auth-mode none say how
// people sign in.
func (o Options) signInElsewhere() bool {
	return o.AuthMode != apiserver.AuthModeToken || o.AuthConfig != ""
}

// validateSignIn checks --sign-in.
func (o Options) validateSignIn() []error {
	switch {
	case o.SignIn == "":
		return nil
	case !slices.Contains([]string{SignInTwoFactor, SignInPassword, SignInToken}, o.SignIn):
		return []error{fmt.Errorf("--sign-in %q: use %s", o.SignIn, signInValues)}
	case o.Database == "":
		return []error{errors.New("--sign-in is for a meshi with --database. On Kubernetes the chart's value api.auth.signIn says how people sign in, or an auth.yaml (--auth-config). Leave the flag out")}
	case o.AuthConfig != "":
		return []error{errors.New("--sign-in does not go with --auth-config: that file says how people sign in. Leave --sign-in out, and write into the file what you want; local.mfa.required: false turns the second factor off there")}
	case o.AuthMode != apiserver.AuthModeToken:
		return []error{fmt.Errorf("--sign-in does not go with --auth-mode %s, where nobody signs in. Leave one of them out", o.AuthMode)}
	}
	if at := o.place(); o.people() && at.url == "" && at.why != "" {
		return []error{fmt.Errorf("--sign-in=%s is not possible here: %s. Let it listen on this machine only, as with --api-bind-address=%s%s. Or put HTTPS in front of it, and say in an auth.yaml how people sign in (--auth-config)",
			o.SignIn, at.why, databaseHost, DefaultAPIBindAddress)}
	}
	return nil
}

// validateNoTokens checks an empty --tokens-dir where no other flag says how
// people sign in. With a database they may have accounts, which is known once
// it is open (settleSignIn).
func (o Options) validateNoTokens() []error {
	if o.Database == "" || o.SignIn == SignInToken {
		return []error{errors.New("--tokens-dir is empty: auth mode token reads the tokens from there; it may be empty only with --auth-config, or on a database whose people have accounts (--sign-in=two-factor or password), which then turns the shared tokens off")}
	}
	if at := o.place(); at.url == "" && at.why != "" {
		return []error{fmt.Errorf("--tokens-dir is empty, so there are no shared tokens, and nobody can sign in with an account either: %s. Leave --tokens-dir out", at.why)}
	}
	return nil
}

// splitAddress is the host and the port of an address to listen on.
func splitAddress(address string) (host string, port int, err error) {
	host, name, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, err
	}
	port, err = net.LookupPort("tcp", name)
	return host, port, err
}

// place is where people find a meshi that has no auth.yaml. A password goes
// over http within one machine only.
type place struct {
	// url is where a browser on this machine finds it; empty when that is not
	// at a name of the machine's own, or not at the same one after every start.
	url string
	// network says that other machines may reach it too.
	network bool
	// why says for both why people do not sign in there. It is empty for an
	// address that validate refuses.
	why string
}

// place looks at the addresses in the flags.
func (o Options) place() place {
	const keeps = ", and http does not keep a password from the network"
	listens := "meshi listens on " + o.APIBindAddress
	host, port, err := splitAddress(o.APIBindAddress)
	if err != nil {
		return place{}
	}
	if port == 0 {
		return place{why: listens + ", whose port is not known before it starts"}
	}
	at := place{}
	ip, err := netip.ParseAddr(host)
	ip = ip.Unmap()
	switch {
	case host == "" || err == nil && ip.IsUnspecified():
		// All addresses, 127.0.0.1 among them.
		host = databaseHost
		if !o.container {
			at.network, at.why = true, listens+", which other machines may reach"+keeps
		}
	case err == nil && ip.IsLoopback():
		host = ip.String()
	case !strings.EqualFold(host, "localhost"):
		return place{network: true, why: listens + ", an address in the network" + keeps}
	}
	at.url = "http://" + strings.ToLower(net.JoinHostPort(host, strconv.Itoa(port)))
	if config.LoopbackNames(at.url) == nil {
		return place{why: listens + ", and over http people sign in at 127.0.0.1, [::1] or localhost only"}
	}
	for _, name := range o.AllowedHosts {
		if config.LoopbackNames("http://"+net.JoinHostPort(strings.Trim(name, "[]"), "80")) == nil {
			at.network, at.why = true, "meshi answers for "+name+" (--allowed-hosts)"+keeps
			break
		}
	}
	return at
}

// firstSignIn is what a new database notes, "" for nothing.
func (o Options) firstSignIn() string {
	switch at := o.place(); {
	case o.signInElsewhere():
		return ""
	case o.people():
		return SignInTwoFactor
	case o.SignIn == SignInToken:
		return SignInToken
	case o.noTokens(): // --tokens-dir= leaves nothing but accounts
		return SignInTwoFactor
	case !o.defaultTokens: // --tokens-dir says how
		return ""
	case at.url == "" || at.network:
		return SignInToken
	}
	return SignInTwoFactor
}

// decideSignIn says how people sign in to a meshi whose database notes noted.
func (o Options) decideSignIn(noted string) (signIn, error) {
	if o.signInElsewhere() {
		return signIn{}, nil
	}
	word, at := o.SignIn, o.place()
	if word == "" {
		word = noted
	}
	switch word {
	case SignInTwoFactor, SignInPassword:
		if at.url == "" { // the note says so, and no flag: validateSignIn refuses that
			return signIn{word: SignInToken, why: at.why}, nil
		}
		settings, err := config.BuiltIn(at.url, word == SignInTwoFactor)
		if err != nil {
			return signIn{}, fmt.Errorf("the settings of the sign-in: %w", err)
		}
		s := signIn{word: word, settings: settings}
		if at.network || o.container {
			s.only = at.url
		}
		return s, nil
	case SignInToken, "":
		s := signIn{word: SignInToken}
		switch {
		case o.SignIn != "" || !o.defaultTokens: // a flag says so
		case at.network || at.url == "":
			s.why = at.why
		case noted == SignInToken:
			// The first start was in the network, or had the flag: whoever has
			// gone back to this machine alone would never hear of it.
			s.why, s.here = "the database has noted that at its first start", true
		}
		return s, nil
	}
	return signIn{}, fmt.Errorf("the database notes that people sign in with %q, which this meshi does not know: a newer one has written that. Start that version, or say with --sign-in how people sign in: %s", noted, signInValues)
}

// peopleSetup says how people get accounts of their own on a meshi whose
// shared tokens are the way to sign in.
func (o Options) peopleSetup() apiserver.PeopleSetup {
	switch {
	case o.AuthMode != apiserver.AuthModeToken, o.builtIn != nil:
		// Nobody signs in, or people do.
		return apiserver.PeopleSetup{}
	case o.AuthConfig != "":
		return apiserver.PeopleSetup{How: apiserver.PeopleInFile}
	case o.Database == "":
		ns, err := podNamespace()
		return apiserver.PeopleSetup{How: apiserver.PeopleByChart, OwnNamespace: err == nil && ns == o.DefaultNamespace}
	}
	if at := o.place(); at.url == "" || at.network {
		return apiserver.PeopleSetup{How: apiserver.PeopleOverHTTPS}
	}
	out := apiserver.PeopleSetup{How: apiserver.PeopleByFlag, Container: o.container}
	if o.SignIn != "" {
		out.Replaces = "--sign-in=" + o.SignIn
	}
	return out
}

// newSignInNote is the note in the namespace ns.
func newSignInNote(ns, word string) *coordinationv1.Lease {
	return &coordinationv1.Lease{
		TypeMeta:   metav1.TypeMeta{APIVersion: coordinationv1.SchemeGroupVersion.String(), Kind: "Lease"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: signInNote, Annotations: map[string]string{signInAnnotation: word}},
	}
}

// firstObjects are those that a new database begins with
// (sqlstore.Options.First).
func (o Options) firstObjects() []*unstructured.Unstructured {
	word := o.firstSignIn()
	if word == "" {
		return nil
	}
	n := &unstructured.Unstructured{}
	n.SetGroupVersionKind(coordinationv1.SchemeGroupVersion.WithKind("Lease"))
	n.SetNamespace(o.SystemNamespace)
	n.SetName(signInNote)
	n.SetAnnotations(map[string]string{signInAnnotation: word})
	return []*unstructured.Unstructured{n}
}

// notedSignIn reads the note, "" without one.
func notedSignIn(ctx context.Context, c client.Reader, ns string) (string, error) {
	var n coordinationv1.Lease
	err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: signInNote}, &n)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("reading how people sign in: %w", err)
	}
	return n.Annotations[signInAnnotation], nil
}

// noteSignIn writes the note, over the one that is there. Another meshi on the
// database may do the same at once.
func noteSignIn(ctx context.Context, c client.Client, ns, word string) error {
	for attempt := 1; ; attempt++ {
		err := writeSignIn(ctx, c, ns, word)
		if attempt == 5 || !apierrors.IsConflict(err) && !apierrors.IsAlreadyExists(err) {
			return err
		}
	}
}

func writeSignIn(ctx context.Context, c client.Client, ns, word string) error {
	var n coordinationv1.Lease
	err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: signInNote}, &n)
	if apierrors.IsNotFound(err) {
		return c.Create(ctx, newSignInNote(ns, word))
	}
	if err != nil {
		return err
	}
	metav1.SetMetaDataAnnotation(&n.ObjectMeta, signInAnnotation, word)
	return c.Update(ctx, &n)
}

// settleSignIn decides how people sign in, from the note of the open database
// and the flags, and says in the log what nobody has asked for. It notes that
// people do when the flag has moved a database with tokens over to them.
func (d *Database) settleSignIn(ctx context.Context, opts Options) error {
	c, err := client.New(d.Config(), client.Options{})
	if err != nil {
		return err
	}
	noted, err := notedSignIn(ctx, c, opts.SystemNamespace)
	if err != nil {
		return err
	}
	if d.signIn, err = opts.decideSignIn(noted); err != nil {
		return err
	}
	if d.signIn.word == SignInToken && opts.noTokens() {
		return errors.New("--tokens-dir is empty, and the shared tokens are the way to sign in to this database, so nobody could: leave --tokens-dir out, or add --sign-in=two-factor for accounts with a password and a second factor")
	}
	https := "put HTTPS in front of meshi, and say in an auth.yaml how people sign in (--auth-config; docs/install.md, \"Sign-in for people\")"
	others := ""
	if opts.onPostgres() {
		https += ". Every meshi on the database needs the same file"
		others = ". The other meshis on the database do the same once they are started again without a --sign-in of their own"
	}
	if opts.people() && (noted == "" || noted == SignInToken) {
		if err := noteSignIn(ctx, c, opts.SystemNamespace, SignInTwoFactor); err != nil {
			// As with a full disk. It holds as long as the flag is there.
			d.log.Error(err, "the database could not note that people sign in with accounts of their own: it holds only while --sign-in is there, and the next start tries again")
		} else {
			d.log.Info("people sign in with accounts of their own from now on, also without --sign-in: the database notes it. The shared tokens that are there go on working" + others)
		}
	}
	if d.signIn.why != "" {
		how := https
		if d.signIn.here {
			how = "start meshi once with --sign-in=two-factor; the tokens go on working" + others + ". If you want the tokens, --sign-in=token says so, and ends this warning"
		}
		d.log.Info("WARNING: no second factor: the shared tokens are the way to sign in, because " + d.signIn.why + ". For accounts with a second factor, " + how)
	}
	if d.signIn.word == SignInPassword {
		d.log.Info("WARNING: no second factor: with --sign-in=password a password is enough for whoever has no app yet. Without the flag, their next sign-in sets one up")
	}
	if d.signIn.only != "" {
		d.log.Info("people sign in at " + d.signIn.only + " only, on the machine where that leads to meshi: http does not keep a password from the network. From another machine use a tunnel (ssh -L); or " + https)
	}
	return nil
}
