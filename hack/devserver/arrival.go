// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/controller"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
)

// arrivalAccount is the seeded account whose new servers meshi moves to the ISP's
// rescue system by itself ("New servers by themselves" in docs/accounts.md). Its
// fake Cloud project takes orders: a server that somebody orders there is up at
// once, with the account's key.
const arrivalAccount = "new-servers-demo"

// ArrivalToken is the API token of its project.
const ArrivalToken = "dev-new-servers-token"

const (
	// arrivalFirst is the server that the project has at first, which answers no SSH.
	arrivalFirst = 43000001
	// arrivalOrders is how many servers can be ordered: each has an address of its
	// own, from arrivalNet.
	arrivalOrders = 40
	// fromSnapshot is the image of an ordered server that has the disks of another one.
	fromSnapshot = "snapshot"
)

// arrivalNet is where the addresses of the ordered servers begin.
var arrivalNet = netip.MustParseAddr("192.0.2.100")

// arrivals is the project of arrivalAccount: the fake Cloud, which it adds the
// servers to that somebody orders.
type arrivals struct {
	*fakehetzner.Cloud

	mu      sync.Mutex
	ordered int
	// sshd is where an ordered server answers, and key the one it lets in, beside
	// those that the project has; nil where nothing answers, as with --no-meshi.
	sshd *sshServers
	key  ssh.PublicKey
}

func newArrivals() *arrivals {
	return &arrivals{Cloud: fakehetzner.NewCloud(ArrivalToken, []fakehetzner.CloudServer{{
		ID: arrivalFirst, Name: "app-old-01", Type: "cx22", Location: "nbg1", IPv4: "192.0.2.71", IPv6Net: "2001:db8:10:11::/64",
		Image: "debian-12", Created: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC),
	}})}
}

// answersAt has the servers that are ordered from now on answer at sshd, and let key in.
func (a *arrivals) answersAt(sshd *sshServers, key ssh.PublicKey) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sshd, a.key = sshd, key
}

// isFor says whether a request has the token of the project.
func (a *arrivals) isFor(req *http.Request) bool {
	token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	return subtle.ConstantTimeCompare([]byte(token), []byte(ArrivalToken)) == 1
}

// beside serves the project with another one, as one address of Hetzner Cloud serves
// all of them: an account that somebody adds with its token finds it there.
func (a *arrivals) beside(other http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if a.isFor(req) {
			a.ServeHTTP(w, req)
			return
		}
		other.ServeHTTP(w, req)
	})
}

// ServeHTTP takes the orders, and leaves everything else to the fake Cloud, which
// takes none.
func (a *arrivals) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != "/servers" || !a.isFor(req) {
		a.Cloud.ServeHTTP(w, req)
		return
	}
	var order struct {
		Name  string `json:"name"`
		Image string `json:"image"`
	}
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(status int, code string, err error) {
		answer(status, map[string]any{"error": map[string]any{"code": code, "message": err.Error()}})
	}
	if err := json.NewDecoder(io.LimitReader(req.Body, 1<<16)).Decode(&order); err != nil {
		refuse(http.StatusBadRequest, "invalid_input", fmt.Errorf("the order is no JSON: %w", err))
		return
	}
	srv, err := a.order(order.Name, order.Image)
	if err != nil {
		refuse(http.StatusUnprocessableEntity, "unprocessable_entity", err)
		return
	}
	answer(http.StatusCreated, map[string]any{"server": map[string]any{"id": srv.ID, "name": srv.Name, "public_net": map[string]any{"ipv4": map[string]any{"ip": srv.IPv4}}}})
}

// order adds a server, with a fresh system or, from a snapshot, with what somebody
// had on the disks of another one.
func (a *arrivals) order(name, image string) (fakehetzner.CloudServer, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ordered == arrivalOrders {
		return fakehetzner.CloudServer{}, fmt.Errorf("the dev server has addresses for %d servers: start it again", arrivalOrders)
	}
	if image == "" {
		image = "debian-12"
	}
	a.ordered++
	if name == "" {
		name = fmt.Sprintf("app-new-%02d", a.ordered)
	}
	addr := arrivalNet
	for range a.ordered {
		addr = addr.Next()
	}
	now := time.Now()
	srv := fakehetzner.CloudServer{
		ID: arrivalFirst + int64(a.ordered), Name: name, Type: "cx22", Location: "nbg1", IPv4: addr.String(),
		IPv6Net: fmt.Sprintf("2001:db8:11:%x::/64", a.ordered), Image: image, Created: now,
	}
	var m *installtest.Machine
	if a.sshd != nil {
		var err error
		if m, err = startOrdered(srv, now); err != nil {
			return srv, err
		}
		a.sshd.add(addr, m)
		for _, key := range append(a.PublicKeys(), a.key) {
			m.Allow(installtest.SystemRunning, "root", key)
		}
	}
	a.AddServer(srv)
	if m == nil {
		return srv, nil
	}
	return srv, a.SetMachine(srv.ID, m)
}

// startOrdered starts what plays an ordered server.
func startOrdered(srv fakehetzner.CloudServer, now time.Time) (*installtest.Machine, error) {
	survey := installtest.DefaultSurvey()
	// its system starts a moment after the order
	age := inspecttest.Age{Made: now.Add(time.Second)}
	if srv.Image == fromSnapshot {
		var err error
		if survey, err = inspecttest.SurveyOf(inspecttest.DisksData); err != nil {
			return nil, fmt.Errorf("the disks of %s: %w", srv.Name, err)
		}
		age = inspecttest.UsedForLong(now)
	}
	var m *installtest.Machine
	age.Log = &inspecttest.SSHLog{}
	m, err := installtest.Start(installtest.Options{Address: srv.IPv4, ImageVersion: controller.DefaultRescueVersion, Exec: func(c *installtest.Command) (int, bool) {
		say := func(text string) (int, bool) {
			_, _ = io.Copy(io.Discard, c.Stdin)
			_, _ = io.WriteString(c.Stdout, text)
			return 0, true
		}
		inRescue := c.System == installtest.SystemRescue
		if !inRescue && c.Line != inspect.LookCommand && c.Line != inspect.AgeCommand {
			// (these two come with a login that asked something else before)
			age.Log.Meshi(time.Now())
		}
		switch {
		case c.Line == inspect.AgeCommand && !inRescue:
			// (meshi can ask sooner than the system would have started)
			said, asked := age, time.Now()
			if said.Made.After(asked) {
				said.Made = asked
			}
			return say(said.Answer(asked, m.HostKeys(c.System)...))
		case (c.Line == inspect.Command || c.Line == inspect.AcquireCommand) && inRescue:
			return say(inspecttest.AcquireCloudRescue)
		}
		return answers(inspecttest.AcquireCloudDisk)(c)
	}})
	if err != nil {
		return nil, fmt.Errorf("starting what plays %s: %w", srv.Name, err)
	}
	if err := m.SetDisks(survey); err != nil {
		return nil, fmt.Errorf("the disks of %s: %w", srv.Name, err)
	}
	return m, nil
}

// seedArrivals creates arrivalAccount with its Secret, pointing at its project, and a
// key as meshi's API makes one. meshi has known the account's servers for an hour: it
// takes a server for a new one only 10 minutes after it began to (docs/accounts.md).
func seedArrivals(ctx context.Context, c client.Client, url string) error {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: arrivalAccount + "-credentials"},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"token": ArrivalToken, "url": url},
	}
	if err := c.Create(ctx, sec); err != nil {
		return fmt.Errorf("creating secret %s/%s: %w", namespace, sec.Name, err)
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: arrivalAccount},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerCloud, SyncInterval: &metav1.Duration{Duration: syncInterval},
			CredentialsRef: v1alpha1.SecretReference{Name: sec.Name},
			Description:    "A project whose new servers meshi makes ready by itself (dev server)",
			HostLabels:     map[string]string{"pool": "app"},
			Acquisition: &v1alpha1.AcquisitionSpec{Enabled: true, Rescue: &v1alpha1.RescueSpec{
				Required: new(true), NewServers: true, TrustFirstHostKey: true,
			}},
		},
	}
	if err := seedKey(ctx, c, acct); err != nil {
		return err
	}
	if err := c.Create(ctx, acct); err != nil {
		return fmt.Errorf("creating account %s/%s: %w", namespace, arrivalAccount, err)
	}
	acct.Status.Acquisition = &v1alpha1.AccountAcquisitionStatus{Known: &v1alpha1.KnownServers{
		Secret: ispclient.CredentialsOf(sec), IDs: []string{fmt.Sprint(arrivalFirst)}, ClosedAt: new(metav1.NewTime(time.Now().Add(-time.Hour))),
	}}
	if err := c.Status().Update(ctx, acct); err != nil {
		return fmt.Errorf("writing what meshi knows of account %s/%s: %w", namespace, arrivalAccount, err)
	}
	return nil
}

// printArrivals says in the banner how to order a server in the project, which is at
// url.
func printArrivals(w io.Writer, url string) {
	fmt.Fprintf(w, `
The account %s has meshi take its new servers by itself. Order one:

  curl -H 'Authorization: Bearer %s' -d '{"name":"app-01"}' %s/servers

It comes with the next sync (Sync now on the account's card is quicker), and waits
in the rescue system about a minute later: nobody has to do anything. One with
"image":"%s" has the disks of another server, and is left to you.
To see how that begins, delete %s and add a Hetzner Cloud account
with the token %s: servers that you order 10 minutes after its
first sync are new ones.
`, arrivalAccount, ArrivalToken, url, fromSnapshot, arrivalAccount, ArrivalToken)
}
