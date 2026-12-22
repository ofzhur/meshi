// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// TestRescueCleanup: what the cleanup of a way into the rescue system
// does, by the record it left: nothing before an arm of its own may have
// gone out, and nothing to the server before a reset may have.
func TestRescueCleanup(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	armed := &install.Checkpoint{Rescue: &install.Rescue{Armed: true}}
	used := &install.Checkpoint{Rescue: &install.Rescue{}}
	for _, tc := range []struct {
		name string
		rec  rescueRecord
		want []string
	}{
		{"nothing recorded", rescueRecord{}, nil},
		{"checked", rescueRecord{Power: v1alpha1.PowerOn, Rescue: &install.Checkpoint{}}, nil},
		{"refused: armed by someone else, or the provider said no", rescueRecord{Rescue: used}, nil},
		{"armed", rescueRecord{Rescue: armed}, []string{"leave-rescue"}},
		{"armed, the reset recorded", rescueRecord{Rescue: armed, ResetAt: &at}, []string{"leave-rescue", "boot-back"}},
		{"the arm used up", rescueRecord{Rescue: used, ResetAt: &at}, []string{"leave-rescue", "boot-back"}},
		{"on its way back", rescueRecord{Rescue: used, ResetAt: &at, Back: &rescueBack{SentAt: &at}}, []string{"leave-rescue", "boot-back"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rec.cleanup(); !slices.Equal(got, tc.want) {
				t.Errorf("cleanup %q, want %q", got, tc.want)
			}
			// the action's cleanup reads the same from its checkpoint
			op := &v1alpha1.OperationStatus{Checkpoint: (&rescueAcquisition{rescueRecord: tc.rec}).String()}
			if got := acquireRescueCode.cleanup(op); !slices.Equal(got, tc.want) {
				t.Errorf("the action's cleanup %q, want %q", got, tc.want)
			}
		})
	}
	if got := acquireRescueCode.cleanup(&v1alpha1.OperationStatus{}); len(got) != 0 {
		t.Errorf("without a checkpoint: %q", got)
	}
	// a checkpoint nobody reads: the steps say so
	if got := acquireRescueCode.cleanup(&v1alpha1.OperationStatus{Checkpoint: "{"}); len(got) != 2 {
		t.Errorf("a broken checkpoint: %q", got)
	}
}

// TestRescueNoteReset: the time of the reset is there while the reset may
// have gone out, and stays the first one.
func TestRescueNoteReset(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	rec := &rescueRecord{Rescue: &install.Checkpoint{Step: install.StepEnterProviderRescue}}
	for i, tc := range []struct {
		phase   string
		started bool
		want    time.Duration // since now; below 0: none
	}{
		{"", false, -1},
		{install.PhaseArm, true, -1},
		{install.PhaseReset, false, -1},
		{install.PhaseReset, true, 4 * time.Minute},
		{install.PhaseReset, false, -1}, // refused
		{install.PhaseReset, true, 6 * time.Minute},
		{install.PhaseWait, false, 6 * time.Minute},
	} {
		rec.Rescue.Phase, rec.Rescue.Started = tc.phase, tc.started
		rec.noteReset(now.Add(time.Duration(i+1) * time.Minute))
		switch {
		case tc.want < 0 && rec.ResetAt != nil, tc.want >= 0 && (rec.ResetAt == nil || !rec.ResetAt.Time.Equal(now.Add(tc.want))):
			t.Errorf("%d: phase %q, started %v: the reset at %v", i, tc.phase, tc.started, rec.ResetAt)
		}
	}
	rec.Rescue.Step, rec.Rescue.Phase = install.StepDone, ""
	if rec.noteReset(now); rec.ResetAt == nil {
		t.Error("leaving the rescue system forgot the reset")
	}
}

// TestRescueBack: when the reset back to the disks, or the switch-off,
// goes out: once, and again only where it may not have gone out and the
// server shows that it did not, or, in a cleanup, where it did nothing.
func TestRescueBack(t *testing.T) {
	sent := metav1.NewTime(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))
	for _, tc := range []struct {
		name     string
		back     rescueBack
		after    time.Duration
		cleaning bool
		want     backMove
	}{
		{"nothing sent", rescueBack{}, 0, false, sendIt},
		{"accepted", rescueBack{SentAt: &sent, Accepted: true}, backLimit - time.Second, false, lookOn},
		{"accepted, in vain", rescueBack{SentAt: &sent, Accepted: true}, backLimit, false, giveUp},
		{"accepted, in vain, in the cleanup", rescueBack{SentAt: &sent, Accepted: true}, backLimit, true, sendIt},
		{"accepted, in the cleanup", rescueBack{SentAt: &sent, Accepted: true}, backLimit - time.Second, true, lookOn},
		{"no answer", rescueBack{SentAt: &sent}, resetTakes - time.Second, false, lookOn},
		{"no answer, and nothing happened", rescueBack{SentAt: &sent}, resetTakes, false, sendIt},
		{"a shutdown", rescueBack{SentAt: &sent, Accepted: true, Soft: true}, backLimit - time.Second, true, lookOn},
		{"a shutdown, no answer", rescueBack{SentAt: &sent, Soft: true}, backLimit - time.Second, false, lookOn},
		{"a shutdown, in vain", rescueBack{SentAt: &sent, Accepted: true, Soft: true}, backLimit, false, sendIt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.back.next(sent.Add(tc.after), tc.cleaning); got != tc.want {
				t.Errorf("next %d, want %d", got, tc.want)
			}
		})
	}
}

// TestRescueNotReset: nothing is sent to a server no reset was recorded
// for, whatever it shows or does not.
func TestRescueNotReset(t *testing.T) {
	for _, power := range []v1alpha1.PowerState{v1alpha1.PowerOn, v1alpha1.PowerOff, v1alpha1.PowerUnknown} {
		// without a reconciler, anything it would ask or send fails the test
		trip := &rescueTrip{s: &stepRun{cleaning: true}, rec: &rescueRecord{Power: power, Rescue: &install.Checkpoint{Rescue: &install.Rescue{Armed: true}}}}
		if out := trip.bootBack(context.Background()); out.done == nil || out.err != nil || trip.rec.Back.SentAt != nil {
			t.Errorf("%s: %+v", power, out)
		}
	}
}

// TestRescueNotDisks: where the provider reports no host keys, the first
// one counts, but not one of a server that shows the key recorded of the
// system on its disks, of whatever type.
func TestRescueNotDisks(t *testing.T) {
	srv, err := installtest.Start(installtest.Options{Address: "198.51.100.11"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	keys := srv.HostKeys(installtest.SystemRunning)
	_, other, err := sshkey.Generate("meshi-test", "cloud-main")
	if err != nil {
		t.Fatal(err)
	}
	silent := func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("connection refused") }
	type testCase struct {
		name, recorded string
		dial           func(context.Context, string, string) (net.Conn, error)
		want           string
	}
	cases := []testCase{
		{"none recorded", "", silent, ""},
		{"the key shown", ssh.FingerprintSHA256(keys[0]), silent, errOtherSystem.Error()},
		{"its key of another type", ssh.FingerprintSHA256(keys[1]), srv.Dial, errOtherSystem.Error()},
		{"another server's", ssh.FingerprintSHA256(other), srv.Dial, ""},
		{"no answer", ssh.FingerprintSHA256(keys[1]), silent, "the server shows no host key to compare with the recorded one"},
	}
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384(), elliptic.P521()} {
		key, dial := serverWithCurve(t, curve)
		cases = append(cases, testCase{"its key of " + curve.Params().Name, ssh.FingerprintSHA256(key), dial, errOtherSystem.Error()})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := &v1alpha1.MeshiHost{Status: v1alpha1.MeshiHostStatus{
				Addresses: v1alpha1.HostAddresses{IPv4: "198.51.100.11"}, Inspection: &v1alpha1.InspectionStatus{HostKey: tc.recorded},
			}}
			trip := &rescueTrip{s: &stepRun{r: &HostReconciler{Options: Options{Dial: tc.dial}}, host: h}, rec: &rescueRecord{Rescue: &install.Checkpoint{}}}
			got := ""
			if err := trip.notDisks(context.Background(), keys[0]); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("notDisks: %q, want %q", got, tc.want)
			}
		})
	}
}

// serverWithCurve answers SSH with two host keys, an Ed25519 key and an
// ECDSA key of a curve, and lets nobody in. It returns the ECDSA key and
// what connects to the server, whatever the address.
func serverWithCurve(t *testing.T, curve elliptic.Curve) (ssh.PublicKey, func(context.Context, string, string) (net.Conn, error)) {
	t.Helper()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		return nil, errors.New("key refused")
	}}
	add := func(key any, err error) ssh.PublicKey {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		cfg.AddHostKey(signer)
		return signer.PublicKey()
	}
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	add(ed, err)
	ec := add(ecdsa.GenerateKey(curve, rand.Reader))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, _, _, _ = ssh.NewServerConn(conn, cfg)
				_ = conn.Close()
			}()
		}
	}()
	return ec, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	}
}

// TestHostKeyAsked: a server shows one of its host keys; meshi asks for
// the one it knows, or for one of each type where it knows a fingerprint
// only.
func TestHostKeyAsked(t *testing.T) {
	public := func(key any, err error) ssh.PublicKey {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return signer.PublicKey()
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	ed := public(edKey, err)
	ec := public(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	rs := public(rsa.GenerateKey(rand.Reader, 2048))
	for _, tc := range []struct {
		name            string
		rescue, running ssh.PublicKey
		byFingerprint   bool
		want            []string
	}{
		{"nothing known", nil, nil, false, []string{ssh.KeyAlgoED25519}},
		{"both known", ed, ec, false, []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256}},
		{"of one type", ed, ed, false, []string{ssh.KeyAlgoED25519}},
		{"a fingerprint", nil, nil, true, []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA}},
		{"a fingerprint and the rescue system's", rs, nil, true, []string{ssh.KeyAlgoRSA, ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521}},
	} {
		if got := hostKeyTypes(tc.rescue, tc.running, tc.byFingerprint); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	for typ, first := range map[string]string{
		ssh.KeyAlgoED25519: ssh.KeyAlgoED25519, ssh.KeyAlgoRSA: ssh.KeyAlgoRSASHA512,
		ssh.KeyAlgoECDSA256: ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384: ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521: ssh.KeyAlgoECDSA521,
	} {
		got := hostKeyAlgorithms(typ)
		if len(got) != 6 || got[0] != first {
			t.Errorf("algorithms for %s: %q", typ, got)
		}
	}
	for _, key := range []ssh.PublicKey{ed, ec, rs} {
		line := string(ssh.MarshalAuthorizedKey(key))
		if got := parseHostKey(line); got == nil || !sameKey(got, key) {
			t.Errorf("%s does not read back", key.Type())
		}
	}
	if parseHostKey("") != nil || parseHostKey("SHA256:abc") != nil || sameKey(ed, ec) {
		t.Error("what is no key reads as one")
	}
}

// TestRescueErrors: what meshi says of the errors a way into the rescue
// system ends with, and which refusals mean that nothing happened.
func TestRescueErrors(t *testing.T) {
	api := func(status int, code string) error {
		return fmt.Errorf("account one: %w", &provider.APIError{Provider: "test", Status: status, Code: code, Message: "no"})
	}
	refused := errors.New("dial tcp: connection refused")
	waited := fmt.Errorf("%w: the rescue system of node-1 did not let the entry in as root within 30s: %w", install.ErrWaited, refused)
	for _, tc := range []struct {
		name  string
		typ   v1alpha1.ProviderType
		phase string
		err   error
		want  string
	}{
		{"armed before", robotType, "", fmt.Errorf("%w: x", install.ErrArmedBefore), errRescueArmed.Error()},
		{"waited", robotType, install.PhaseWait, waited, "the rescue system did not let meshi in within 15m0s of the server's reset: dial tcp: connection refused"},
		{
			"still the old system", robotType, install.PhaseWait, fmt.Errorf("%w: %w: node-1 still runs: %w", install.ErrWaited, install.ErrLookAtServer, refused),
			"the server still runs the system it ran before, 15m0s after its reset into the rescue system",
		},
		{"an arm nobody knows of", robotType, install.PhaseArm, fmt.Errorf("%w: x", install.ErrLookAtServer), errArmUnknown.Error()},
		{"another system", robotType, install.PhaseWait, fmt.Errorf("%w: x", install.ErrLookAtServer), errOtherSystem.Error()},
		{
			"the recorded host key", cloudType, install.PhaseWait, fmt.Errorf("%w: node-1: %w", install.ErrWaited, fmt.Errorf("ssh: handshake failed: %w", errOtherSystem)),
			"after its reset the server runs another system than the provider's rescue system",
		},
		{"a Read token", cloudType, install.PhaseArm, api(403, "forbidden"), errReadToken.Error()},
		{"Robot's refusal", robotType, install.PhaseArm, api(403, "FORBIDDEN"), api(403, "FORBIDDEN").Error()},
		{"a rate limit", cloudType, install.PhaseArm, api(403, "rate_limit_exceeded"), api(403, "rate_limit_exceeded").Error()},
		{"a limit of the project", cloudType, install.PhaseArm, api(403, "resource_limit_exceeded"), api(403, "resource_limit_exceeded").Error()},
		{"any other", robotType, "", refused, refused.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trip := &rescueTrip{
				s:   &stepRun{account: &v1alpha1.MeshiAccount{Spec: v1alpha1.MeshiAccountSpec{Type: tc.typ}}},
				rec: &rescueRecord{Rescue: &install.Checkpoint{Phase: tc.phase}},
			}
			if got := trip.failed(tc.err); got == nil || got.Error() != tc.want {
				t.Errorf("failed: %v, want %s", got, tc.want)
			}
			if trip.failed(nil) != nil {
				t.Error("no error became one")
			}
		})
	}
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{api(404, "RESET_NOT_AVAILABLE"), true},
		{api(500, "INTERNAL_ERROR"), true},
		{api(429, ""), true},
		{api(502, ""), false},
		{api(504, ""), false},
		{errors.Join(provider.ErrActionAccepted, api(500, "")), false},
		{context.DeadlineExceeded, false},
		{refused, false},
	} {
		if got := refusedByProvider(tc.err); got != tc.want {
			t.Errorf("refusedByProvider(%v) = %v", tc.err, got)
		}
	}
}

// wrapped is an account of a fake Robot with its provider wrapped for
// ump's library.
func wrapped(t *testing.T, concurrency int) (*rescueProvider, *ispclient.Account) {
	t.Helper()
	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", stepsSecret)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "meshi-test", Name: "robot-credentials"},
		Data:       map[string][]byte{"login": []byte("#ws+meshitest"), "password": []byte(stepsSecret), "url": []byte(newServer(t, robot))},
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: "meshi-test", Name: "robot-main"},
		Spec:       v1alpha1.MeshiAccountSpec{Type: robotType, CredentialsRef: v1alpha1.SecretReference{Name: "robot-credentials"}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(sec).Build()
	a, err := ispclient.New(c, ispclient.Options{Concurrency: concurrency}).Get(context.Background(), acct)
	if err != nil {
		t.Fatal(err)
	}
	p, err := newRescueProvider(a)
	if err != nil {
		t.Fatal(err)
	}
	return p, a
}

// TestRescueProviderSlots: every call ump's library makes takes one of the
// account's slots, and the arm, which may register a key, waits for the
// account's reads.
func TestRescueProviderSlots(t *testing.T) {
	p, a := wrapped(t, 1)
	m := provider.Machine{Provider: string(robotType), Account: "robot-main", ID: fmt.Sprint(fakehetzner.RobotWorker1)}
	calls := map[string]func(context.Context) error{
		"RescueEnabled": func(ctx context.Context) error { _, err := p.RescueEnabled(ctx, m); return err },
		"EnableRescue": func(ctx context.Context) error {
			_, err := p.EnableRescue(ctx, m, provider.RescueOptions{})
			return err
		},
		"DisableRescue": func(ctx context.Context) error { return p.DisableRescue(ctx, m) },
		"PowerState":    func(ctx context.Context) error { _, err := p.PowerState(ctx, m); return err },
		"Reboot":        func(ctx context.Context) error { return p.Reboot(ctx, m, provider.RebootHard) },
		"PowerOn":       func(ctx context.Context) error { return p.PowerOn(ctx, m) },
		"PowerOff":      func(ctx context.Context) error { return p.PowerOff(ctx, m, true) },
	}
	err := a.Do(context.Background(), func(context.Context) error {
		for name, call := range calls {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			if err := call(ctx); err == nil || !strings.Contains(err.Error(), "waiting for a free slot of account meshi-test/robot-main") {
				t.Errorf("%s while the account's slot is taken: %v", name, err)
			}
			cancel()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	p, a = wrapped(t, 2)
	_, pub, err := sshkey.Generate("meshi-test", "robot-main")
	if err != nil {
		t.Fatal(err)
	}
	arm := func() error {
		_, err := p.EnableRescue(context.Background(), m, provider.RescueOptions{Keys: []provider.PublicKey{{Name: "k", Data: string(ssh.MarshalAuthorizedKey(pub))}}})
		return err
	}
	armed := make(chan error, 1)
	err = a.Read(context.Background(), func(ctx context.Context) error {
		go func() { armed <- arm() }()
		select {
		case err := <-armed:
			t.Errorf("the arm did not wait for the account's read: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		// the others do not wait for reads
		_, err := p.RescueEnabled(ctx, m)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-armed; err != nil {
		t.Errorf("the arm: %v", err)
	}
}

// TestRescueProviderForwards: ump's library sees through the wrapper what
// the provider can do: with Robot, it checks the rescue system's host key
// against the fingerprints Robot reports, and needs no word of meshi's.
func TestRescueProviderForwards(t *testing.T) {
	p, a := wrapped(t, 1)
	m := provider.Machine{Provider: string(robotType), Account: "robot-main", ID: fmt.Sprint(fakehetzner.RobotWorker1), Name: "node-1", IPv4: "192.0.2.11"}
	if p.Type() != string(robotType) || p.Account() != "robot-main" || !slices.Equal(p.Capabilities(), a.Provider.Capabilities()) {
		t.Errorf("%s %s %v", p.Type(), p.Account(), p.Capabilities())
	}
	if !p.ReportsRescueHostKeys(m) || p.RescueTakesNoKey(m) || p.RescueReboots(m) {
		t.Error("the wrapper hides what Robot reports")
	}

	for _, report := range []installtest.Report{installtest.ReportMD5, installtest.ReportSHA256, installtest.ReportWrongKeys, installtest.ReportNothing} {
		srv, err := installtest.Start(installtest.Options{Address: m.IPv4, BootTime: 5 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		isp := installtest.NewProvider(srv)
		isp.Report = report
		a.Provider = isp
		p, err := newRescueProvider(a)
		if err != nil {
			t.Fatal(err)
		}
		for _, reboots := range []bool{true, false} {
			if isp.ArmReboots = reboots; p.RescueReboots(srv.Listed()) != reboots {
				t.Errorf("the wrapper hides whether the arm reboots the server (%v)", reboots)
			}
		}
		private, _, err := sshkey.Generate("meshi-test", "robot-main")
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.ParsePrivateKey(private)
		if err != nil {
			t.Fatal(err)
		}
		waits := install.Waits{Rescue: 10 * time.Second, Down: time.Second, Poll: 5 * time.Millisecond}
		if report == installtest.ReportWrongKeys {
			waits.Rescue = 50 * time.Millisecond
		}
		e := &install.RescueEntry{Provider: p, Machine: srv.Listed(), Signers: []ssh.Signer{signer}, Dial: srv.Dial, ArmedBefore: install.RefuseArmed, Waits: waits}
		cp, err := install.StartRescue(e)
		if report == installtest.ReportNothing {
			if !errors.Is(err, install.ErrNoHostKey) {
				t.Errorf("a provider that reports no host keys: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		err = install.EnterRescue(context.Background(), e, &cp)
		if report == installtest.ReportWrongKeys {
			if !errors.Is(err, install.ErrWaited) || cp.HostKeys.Rescue != "" {
				t.Errorf("other host keys than reported: %v", err)
			}
			continue
		}
		if err != nil || cp.HostKeys.Rescue == "" {
			t.Errorf("entering with the host keys reported as %d: %v", report, err)
		}
	}

	a.Provider = inventoryOnly{a.Provider}
	if _, err := newRescueProvider(a); err == nil || !strings.Contains(err.Error(), "has no rescue system") {
		t.Errorf("a provider without a rescue system: %v", err)
	}
}

// inventoryOnly is a provider that only lists servers.
type inventoryOnly struct{ provider.Provider }

// TestKeyName: the key's name at the ISP, as the documents tell it.
func TestKeyName(t *testing.T) {
	acct := &v1alpha1.MeshiAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "meshi-system", Name: "robot-main"}}
	if got := keyName(acct); got != "meshi-meshi-system-robot-main" {
		t.Errorf("key name %q", got)
	}
}
