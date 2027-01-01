// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/ofzhur/ump/pkg/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/sshkey"
)

const (
	robotType = v1alpha1.ProviderHetznerRobot
	cloudType = v1alpha1.ProviderHetznerCloud
)

// bothTypes are the providers with a rescue system meshi enters.
var bothTypes = []v1alpha1.ProviderType{robotType, cloudType}

// rescueHost is a host whose server somebody can log in to: a fake Robot
// or Hetzner Cloud with an installtest.Machine behind it. The test calls
// the host controller itself (directHost), and stops it where it likes.
type rescueHost struct {
	*directHost
	typ     v1alpha1.ProviderType
	robot   *fakehetzner.Robot
	cloud   *fakehetzner.Cloud
	server  int
	address string
	srv     *installtest.Machine
	pub     sshkey.Public
	private string

	mu sync.Mutex
	// output and status are what the script that reads the hardware
	// answers; commands are the command lines that ran in the rescue
	// system.
	output   string
	status   int
	commands []string
	// disks is the recorded look that ump's script answers there, nil for
	// none at all; looks are the scripts that came.
	disks *string
	looks []string
	// stay answers the script that closes the rescue system for passwords;
	// without it that succeeds. stays counts the scripts.
	stay  func(*installtest.Command) (int, bool)
	stays int
	// uses answers whether the disks are in use in the rescue system (the lines
	// of inspecttest.DiskUseAnswer); without it nothing uses them. useCalls are the
	// command lines that came, and heldAt is the start of the system whose kernel
	// writes to no disk of the server since, 0 for none (holds).
	uses     func(command string) [][]string
	useCalls []string
	heldAt   int
	// requests counts the requests to the ISP, and stopRequest stops meshi
	// right after the ISP carried out the n-th.
	requests, stopRequest int
	// calls are those requests, "GET /reset/2345678", and switched what those
	// did that switch the server, with what it ran: "press: running" (see
	// switchedBy).
	calls, switched []string
	// slow, when set, is how long after the provider's request the system that
	// the server runs, which seems to ignore it (ignoreButton), is off: at
	// downAt, unless the server restarted or went off since, of which it had seen
	// powered.
	slow    time.Duration
	downAt  time.Time
	powered int
	// hard: whoever asks for a move allows the reset of a server that does not
	// shut down.
	hard bool
	// refuses, when set, is asked at each request, by its number, and what it
	// returns is the ISP's answer, which then does nothing.
	refuses func(n int) *fakeAnswer
	// late, when set, has Robot tell the power that the server had so long ago,
	// of which powers are the changes (keepPower).
	late   time.Duration
	powers []powerSince
	// stopWrite stops meshi right after its n-th write of the host's
	// status, stopRecord right after the first one with such a checkpoint,
	// stopEffect right after the side effect of that name (the n-th of it:
	// "reset 2", or the first of two: "reset 2 or power-on 1") took effect;
	// atEffect is called there instead where it is set. stopped says that it
	// happened, stoppedAt what was recorded then.
	stopWrite  int
	stopRecord func(*rescueAcquisition) bool
	stopEffect string
	atEffect   func()
	stopped    bool
	stoppedAt  *rescueAcquisition
	// loses is set once the database lost its last changes (lose).
	loses bool
	// following is closed once what beside was to do is done: the ISP's answers
	// wait for that.
	following chan struct{}
	writes    int
	cancel    context.CancelFunc
	// atWrite is called before each write of the host's status, with the
	// checkpoint in it; an error is the API server's answer.
	atWrite func(*rescueAcquisition) error
	// beforeWrite is called once, before the next write of the host's
	// status.
	beforeWrite func()
	// between is called before each look of the host controller at the host, and
	// looked after each that ended.
	between, looked func()
	// checkpoints are the checkpoints written, for the search for secrets.
	checkpoints []string
	// cleanupWrite is the number of the write that began the cleanup, and
	// cleanupEffects the number of side effects the server had seen then.
	cleanupWrite, cleanupEffects int
	// diskWrites counts the writes of the host's MeshiHostDisks (an
	// installHost's), and stopDiskWrite stops meshi right after the n-th;
	// usedBy counts the writes that marked its decision as an operation's.
	diskWrites, stopDiskWrite, usedBy int
	// restarted is what the server ran at each request to its provider that
	// restarts or switches it, with the request ("reset: running").
	restarted []string
	// writeSteps is the step the operation was at with each write of the
	// host's status, "cleanup" once it cleans up.
	writeSteps []string
	// lost, when set, is the error of a write whose answer did not come, with
	// which the host controller may end a look.
	lost error
	// says are the lines of the operation's progress, as they were written.
	says []string
	// again is when the last reconcile asked to run again, and everyLook says that
	// until has the clock go on by no more than that.
	again     time.Duration
	everyLook bool
	// log is the host controller's log; the zero value logs nothing.
	log logr.Logger
}

// rescueSetup is how a rescueHost starts.
type rescueSetup struct {
	typ     v1alpha1.ProviderType
	off     bool
	account func(*v1alpha1.MeshiAccount)
	host    func(*v1alpha1.MeshiHost)
	machine func(*installtest.Options)
	// login gives the host a login of its own, a password for root on port
	// 2222, where the system on its disks answers: the account knows
	// nothing of that port, and only the host's login saw the host key.
	login bool
	// refuses: the running system of an installHost does not let the account's
	// key in.
	refuses bool
}

// rescueHost makes a fake ISP with a server somebody can log in to, its
// account (rescue, with an SSH key meshi made) and its host, listed and
// Available.
func (s *testSuite) rescueHost(t *testing.T, setup rescueSetup) *rescueHost {
	t.Helper()
	ns := s.namespace(t)
	d := &rescueHost{typ: setup.typ}
	d.directHost = &directHost{
		t: t, s: s, action: v1alpha1.ActionAcquireRescue,
		clock: &testClock{now: time.Now().UTC().Truncate(time.Second)},
		audit: &audit.MemoryRecorder{}, events: events.NewFakeRecorder(1000),
	}
	var credentials map[string]string
	if d.typ == cloudType {
		d.cloud = fakehetzner.NewDefaultCloud(stepsSecret)
		d.cloud.SetActionDuration(0)
		credentials = map[string]string{"token": stepsSecret, "url": newServer(t, d.watched(d.cloud))}
	} else {
		d.robot = fakehetzner.NewDefaultRobot("#ws+meshitest", stepsSecret)
		credentials = map[string]string{"login": "#ws+meshitest", "password": stepsSecret, "url": newServer(t, d.watched(d.robot))}
	}
	s.secret(t, ns, "rescue-credentials", credentials)
	d.setKey(ns, true)
	s.account(t, ns, "rescue", d.typ, "rescue-credentials", func(a *v1alpha1.MeshiAccount) {
		a.Labels = map[string]string{labelDirect: "true"}
		a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: "rescue-ssh"}, PasswordToNewHostKey: d.typ == cloudType}
		if setup.account != nil {
			setup.account(a)
		}
	})
	d.server, d.address, d.output = fakehetzner.RobotWorker1, "192.0.2.11", inspecttest.AcquireAMDRyzenNVMe
	if d.typ == cloudType {
		d.server, d.address, d.output = fakehetzner.CloudWebFSN, "198.51.100.11", inspecttest.AcquireCloudVM
	}
	recording := inspecttest.DisksEmpty
	d.disks = &recording
	d.addHost(setup)
	if setup.login {
		s.giveLogin(t, d.key, v1alpha1.HostLogin{Auth: v1alpha1.LoginPassword, Port: 2222, HostKey: d.runningKey()}, ownPassword)
	}
	return d
}

// watched is the provider's API, which keeps what the server runs when a
// request comes that restarts or switches it.
func (d *rescueHost) watched(api http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		what := path.Base(req.URL.Path)
		if strings.HasPrefix(req.URL.Path, "/reset/") {
			what = "reset"
		}
		if req.Method == http.MethodPost && slices.Contains([]string{"reset", "reboot", "poweron", "poweroff", "shutdown"}, what) && d.srv != nil {
			ran := d.srv.System()
			d.mu.Lock()
			d.restarted = append(d.restarted, what+": "+ran)
			d.mu.Unlock()
		}
		if d.srv != nil {
			ran := d.srv.System()
			did := switchedBy(req, ran)
			d.mu.Lock()
			d.calls = append(d.calls, req.Method+" "+req.URL.Path)
			d.mu.Unlock()
			answer := d.refused()
			d.waitBeside()
			if answer != nil {
				answer.write(w, d.typ)
				return
			}
			d.mu.Lock()
			if did != "" {
				d.switched = append(d.switched, did+": "+ran)
			}
			if did == pressed && d.slow > 0 {
				d.downAt, d.powered = d.clock.Now().Add(d.slow), d.powerings()
			}
			d.mu.Unlock()
		}
		d.serve(api, w, req)
		d.waitBeside()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.requests++; !d.stopped && d.cancel != nil && d.requests == d.stopRequest {
			d.stopped = true
			d.cancel()
		}
	})
}

// setKey writes an SSH key meshi would make to the account's Secret.
func (d *rescueHost) setKey(ns string, create bool) {
	d.t.Helper()
	private, pub, err := sshkey.Generate(ns, "rescue")
	if err != nil {
		d.t.Fatal(err)
	}
	d.private, d.pub = string(private), sshkey.Describe(pub, ns, "rescue")
	data := map[string]string{v1alpha1.SSHPrivateKey: d.private}
	if create {
		d.s.secret(d.t, ns, "rescue-ssh", data)
	} else {
		d.s.updateSecret(d.t, ns, "rescue-ssh", data)
	}
}

// addHost starts the server's machine and creates its host.
func (d *rescueHost) addHost(setup rescueSetup) {
	t, ctx := d.t, context.Background()
	t.Helper()
	opts := installtest.Options{Address: d.address, Off: setup.off, BootTime: 20 * time.Millisecond, Exec: d.exec, Effect: d.effect}
	if setup.login {
		opts.RunningPort = 2222
	}
	if setup.machine != nil {
		setup.machine(&opts)
	}
	var err error
	if d.srv, err = installtest.Start(opts); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.srv.Close() })
	if d.typ == cloudType {
		err = d.cloud.SetMachine(int64(d.server), d.srv)
	} else {
		err = d.robot.SetMachine(d.server, d.srv)
	}
	if err != nil {
		t.Fatal(err)
	}
	ns := d.namespaceOf()
	h := &v1alpha1.MeshiHost{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "rescue-" + strconv.Itoa(d.server), Labels: map[string]string{labelDirect: "true"}},
		Spec:       v1alpha1.MeshiHostSpec{AccountRef: v1alpha1.LocalReference{Name: "rescue"}, ServerID: strconv.Itoa(d.server)},
	}
	seen := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	status := v1alpha1.MeshiHostStatus{
		Phase: v1alpha1.HostAvailable, FirstSeen: &seen, LastSeen: &seen, DetailsUpdated: &seen, Power: v1alpha1.PowerOn,
		Addresses: v1alpha1.HostAddresses{IPv4: d.address},
		Provider:  v1alpha1.ProviderInfo{Type: d.typ, ServerName: "node-1", Status: "running"},
		// as an inspection records it, which asks for an ECDSA key first
		Inspection: &v1alpha1.InspectionStatus{HostKey: ssh.FingerprintSHA256(d.srv.HostKeys(installtest.SystemRunning)[1]), LastInspected: &seen},
		Conditions: []metav1.Condition{{Type: v1alpha1.ConditionListed, Status: metav1.ConditionTrue, Reason: ReasonListed, Message: "listed", LastTransitionTime: seen}},
		History:    []v1alpha1.HistoryEntry{{Time: seen, Type: v1alpha1.HistoryDiscovered}},
	}
	if d.typ == cloudType {
		status.Provider.Kind, status.Provider.Product = "cloud", "cx22"
	} else {
		status.Provider.Kind, status.Provider.Product, status.Provider.Status = "bare-metal", "AX41-NVMe", "ready"
	}
	if setup.off {
		status.Power = v1alpha1.PowerOff
	}
	if in := status.Inspection; setup.login {
		in.HostKey, in.LoginHostKey = "", in.HostKey
	}
	want := &v1alpha1.MeshiHost{Status: status}
	if setup.host != nil {
		setup.host(want)
	}
	h.Spec.ConsumerRef, h.Spec.Hold = want.Spec.ConsumerRef, want.Spec.Hold
	if err := d.s.c.Create(ctx, h); err != nil {
		t.Fatalf("creating the host: %v", err)
	}
	d.key = client.ObjectKeyFromObject(h)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := d.s.c.Get(ctx, d.key, h); err != nil {
			return err
		}
		h.Status = want.Status
		return d.s.c.Status().Update(ctx, h)
	})
	if err != nil {
		t.Fatalf("writing the host's status: %v", err)
	}
	d.dial = d.srv.Dial
	d.c = interceptor.NewClient(d.s.c.(client.WithWatch), interceptor.Funcs{SubResourcePatch: d.patched})
	d.restart()
}

// namespaceOf is the namespace of the account.
func (d *rescueHost) namespaceOf() string {
	d.t.Helper()
	_, comment, _ := strings.Cut(d.pub.Line, "meshi:")
	ns, _, _ := strings.Cut(comment, "/")
	return ns
}

// exec answers the script that reads the hardware, the one that looks at the
// disks, those that ask whether they are in use, and the one that closes the
// system for passwords, in the rescue system only.
func (d *rescueHost) exec(c *installtest.Command) (int, bool) {
	switch {
	case c.System != installtest.SystemRescue:
		return 0, false
	case c.Line == inspect.LookCommand:
		return d.look(c)
	case c.Line == stayCommand:
		return d.staying(c)
	case inspecttest.AsksDiskUse(c.Line):
		return d.usesDisks(c)
	case c.Line != inspect.AcquireCommand:
		return 0, false
	}
	_, _ = io.Copy(io.Discard, c.Stdin)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.commands = append(d.commands, c.User+" "+c.Line)
	_, _ = io.WriteString(c.Stdout, d.output)
	return d.status, true
}

func (d *rescueHost) staying(c *installtest.Command) (int, bool) {
	if script, _ := io.ReadAll(c.Stdin); string(script) != stayScript || c.User != "root" {
		d.t.Errorf("%s was to run %q", c.User, script)
	}
	d.mu.Lock()
	d.stays++
	stay := d.stay
	d.mu.Unlock()
	if stay == nil {
		return 0, true
	}
	return stay(c)
}

func (d *rescueHost) usesDisks(c *installtest.Command) (int, bool) {
	_, _ = io.Copy(io.Discard, c.Stdin)
	d.expectHoldRecorded(c.Line)
	d.mu.Lock()
	d.useCalls = append(d.useCalls, c.Line)
	uses := d.uses
	d.mu.Unlock()
	var said [][]string
	if uses != nil {
		said = uses(c.Line)
	}
	d.mu.Lock()
	switch {
	case c.Line == inspect.ReleaseDisksCommand:
		said, d.heldAt = nil, 0
	case c.Line == inspect.HoldDisksCommand && len(said) == 0:
		d.heldAt = d.starts()
	}
	d.mu.Unlock()
	_, _ = io.WriteString(c.Stdout, inspecttest.DiskUseAnswer(said...))
	return 0, true
}

// expectHoldRecorded checks, as the command comes that holds the disks or takes
// that back, that the install which runs has recorded before that they may be held. After
// the database lost its last changes that record may be among them: the cleanup of such
// an install takes the hold back without it, and so does the first look at a server of
// which nothing is asked (freeDisks).
func (d *rescueHost) expectHoldRecorded(command string) {
	if command == inspect.DiskUseCommand {
		return
	}
	h, err := d.s.getHost(d.key.Namespace, d.key.Name)
	if err != nil {
		d.t.Error(err)
		return
	}
	op := h.Status.LastOperation
	rec, err := readInstallRecord(op.Checkpoint)
	d.mu.Lock()
	loses := d.loses
	d.mu.Unlock()
	if loses && command == inspect.ReleaseDisksCommand && err == nil && (!v1alpha1.OperationActive(h) || op.Cleanup != nil && rec.rescueRecord.Lost != nil) {
		return
	}
	if err != nil || op.State != v1alpha1.OperationRunning || !rec.Held || command == inspect.HoldDisksCommand && (op.Step != v1alpha1.StepLoadImage || op.Cleanup != nil) {
		d.t.Errorf("%q came while the last operation is %+v", command, op)
	}
}

// starts counts the systems that the server started, by what may start one.
func (d *rescueHost) starts() int {
	n := 1
	for _, name := range []string{"reset", "entry", "power-on", "reboot", "shutdown", "power-off"} {
		n += d.srv.Count(name)
	}
	return n
}

// holds says whether the rescue system that the server runs writes to none of its
// disks, as an install that began to jump had it.
func (d *rescueHost) holds() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.srv.System() == installtest.SystemRescue && d.heldAt == d.starts()
}

func (d *rescueHost) look(c *installtest.Command) (int, bool) {
	script, _ := io.ReadAll(c.Stdin)
	d.mu.Lock()
	d.looks = append(d.looks, string(script))
	recording := d.disks
	d.mu.Unlock()
	if recording == nil {
		return 0, false
	}
	_, _ = io.WriteString(c.Stdout, inspecttest.DisksAnswer(*recording, string(script)))
	return 0, true
}

// effect stops meshi, or calls atEffect, at the side effect it is to stop
// at.
func (d *rescueHost) effect(name string) {
	n := d.srv.Count(name)
	d.mu.Lock()
	stop := !d.stopped && slices.Contains(strings.Split(d.stopEffect, " or "), fmt.Sprintf("%s %d", name, n))
	cancel, at := d.cancel, d.atEffect
	if stop {
		d.stopped = true
	}
	d.mu.Unlock()
	switch {
	case !stop:
	case at != nil:
		at()
	case cancel != nil:
		cancel()
	}
}

// afterEffect does something right after a side effect that a request to the ISP
// has (named as in stopEffect), and before meshi gets the answer to that request.
// atEffect is called with the fakes' locks held, so what needs one of them cannot
// be done there, and beside it meshi may be faster.
func (d *rescueHost) afterEffect(name string, do func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopped, d.stopEffect = false, name
	d.atEffect = func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.beside(do)
	}
}

// beside does something that needs a lock which its caller holds, and has the
// ISP's answers wait until it is done. d.mu is held.
func (d *rescueHost) beside(do func()) {
	done := make(chan struct{})
	d.following = done
	go func() {
		defer close(done)
		do()
	}()
}

// waitBeside waits until what beside was to do is done.
func (d *rescueHost) waitBeside() {
	d.mu.Lock()
	following := d.following
	d.mu.Unlock()
	if following != nil {
		<-following
	}
}

// patched writes a status and, of a host, tells the server what was
// recorded, so that a side effect without its record shows (Problems);
// meshi stops after the write it is to stop after.
func (d *rescueHost) patched(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	h, ok := obj.(*v1alpha1.MeshiHost)
	if before := d.beforeWrite; ok && before != nil {
		d.beforeWrite = nil
		before()
	}
	if ok && d.atWrite != nil {
		if err := d.atWrite(recordOf(h)); err != nil {
			return err
		}
	}
	err := c.SubResource(sub).Patch(ctx, obj, patch, opts...)
	if err != nil || !ok {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cp := recordOf(h)
	if op := h.Status.LastOperation; op != nil && op.Checkpoint != "" {
		d.checkpoints = append(d.checkpoints, op.Checkpoint)
		switch {
		case cp.Back != nil && cp.Back.SentAt != nil:
			// the reset back to its disks has a record of meshi's own
			d.srv.Record(install.Checkpoint{Step: install.StepBootFromDisks, Started: true})
		case cp.Rescue != nil:
			d.srv.Record(cp.Rescue)
		}
	}
	d.writes++
	if op := h.Status.LastOperation; op != nil && op.Progress != "" {
		d.says = append(d.says, op.Progress)
	}
	switch op := h.Status.LastOperation; {
	case op == nil:
		d.writeSteps = append(d.writeSteps, "")
	case op.Cleanup != nil:
		d.writeSteps = append(d.writeSteps, "cleanup")
	default:
		d.writeSteps = append(d.writeSteps, op.Step)
	}
	if op := h.Status.LastOperation; d.cleanupWrite == 0 && op != nil && op.Cleanup != nil {
		d.cleanupWrite, d.cleanupEffects = d.writes, len(d.srv.Effects())
	}
	if !d.stopped && d.cancel != nil && (d.writes == d.stopWrite || d.stopRecord != nil && d.stopRecord(cp)) {
		d.stopped, d.stoppedAt = true, cp
		d.cancel()
	}
	return nil
}

// recordOf is the checkpoint in a host's status; an empty one for none.
func recordOf(h *v1alpha1.MeshiHost) *rescueAcquisition {
	if op := h.Status.LastOperation; op != nil {
		if cp, err := readRescueAcquisition(op.Checkpoint); err == nil {
			return cp
		}
	}
	return &rescueAcquisition{}
}

// once has the host controller look at the host once; where meshi stops
// in it, a new one goes on.
func (d *rescueHost) once() ctrl.Result {
	d.t.Helper()
	if d.between != nil {
		d.between()
	}
	d.goesDownLate()
	d.keepPower()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if d.log.GetSink() != nil {
		ctx = logf.IntoContext(ctx, d.log)
	}
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()
	res, err := d.r.Reconcile(ctx, ctrl.Request{NamespacedName: d.key})
	if ctx.Err() != nil {
		d.restart()
		return ctrl.Result{}
	}
	if err != nil && (d.lost == nil || !errors.Is(err, d.lost)) {
		d.t.Fatalf("reconcile: %v", err)
	}
	if d.again = res.RequeueAfter; d.looked != nil {
		d.looked()
	}
	return res
}

// run has the operation go on to its end, or until it is at a step (""
// for the end).
func (d *rescueHost) run(step string) *v1alpha1.MeshiHost {
	d.t.Helper()
	return d.until(step, func(h *v1alpha1.MeshiHost) bool { return step != "" && h.Status.LastOperation.Step == step })
}

// until has the operation go on until there says that it is where the test
// wants it (what names that; "" for the operation's end), each reconcile
// after the wait the last one asked for; a wait for the server that takes
// many looks goes by faster, and any other one that takes very many: a cleanup
// goes on for hours where the ISP does not take the start of a server. The
// server shuts down in real time, and the test's clock stands still for that
// once meshi has seen it stopping.
func (d *rescueHost) until(what string, there func(*v1alpha1.MeshiHost) bool) *v1alpha1.MeshiHost {
	d.t.Helper()
	for i := range 600 {
		stopping := d.srv.System() == installtest.SystemStopping
		res := d.once()
		h := d.host()
		if op := h.Status.LastOperation; op != nil && (isFinal(op.State) || there(h)) {
			if isFinal(op.State) && what != "" {
				d.t.Fatalf("the operation ended before %s: %s", what, op.Message)
			}
			return h
		}
		if stopping {
			d.awaitShutdown()
		}
		d.clock.Add(res.RequeueAfter)
		if op := h.Status.LastOperation; !d.everyLook && (i > 400 || i > 10 && op != nil && op.Step == v1alpha1.StepEnterRescue && res.RequeueAfter == rescueLook) {
			d.clock.Add(2 * time.Minute)
		}
	}
	d.t.Fatalf("the operation did not get there: %+v", d.host().Status.LastOperation)
	return nil
}

// awaitShutdown waits until the server is down, unless its system hangs in
// the shutdown.
func (d *rescueHost) awaitShutdown() {
	d.t.Helper()
	hangs := false
	d.srv.Configure(func(o *installtest.Options) { hangs = o.ShutdownTime < 0 })
	for end := time.Now().Add(waitTimeout); !hangs && d.srv.System() == installtest.SystemStopping; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			d.t.Fatal("the server did not shut down")
		}
	}
}

// awaitBoot waits until the server has started, where it does.
func (d *rescueHost) awaitBoot() {
	for end := time.Now().Add(waitTimeout); d.srv.System() == installtest.SystemBooting && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
}

// expectServer checks what the server runs and that its rescue system is
// not armed; its boot may take a moment.
func (d *rescueHost) expectServer(system string) {
	d.t.Helper()
	d.awaitBoot()
	if got := d.srv.System(); got != system || d.srv.Armed() {
		d.t.Errorf("the server runs %s, its rescue system armed: %v; want %s, not armed (%v)", got, d.srv.Armed(), system, d.srv.Effects())
	}
	if p := d.srv.Problems(); len(p) > 0 {
		d.t.Errorf("side effects without their record before them: %q", p)
	}
}

func (d *rescueHost) expectEffects(want ...string) {
	d.t.Helper()
	if got := d.srv.Effects(); !slices.Equal(got, want) {
		d.t.Errorf("the server saw %q, want %q", got, want)
	}
}

// keys are the keys at the ISP, by MD5 fingerprint.
func (d *rescueHost) keys() map[string]string {
	if d.cloud != nil {
		return d.cloud.Keys()
	}
	return d.robot.Keys()
}

// expectKeysListed checks that the account's status lists every key at the
// ISP, each of which an acquire-rescue registered.
func (d *rescueHost) expectKeysListed() {
	d.t.Helper()
	acct, err := d.s.getAccount(d.key.Namespace, "rescue")
	if err != nil {
		d.t.Fatal(err)
	}
	for md5 := range d.keys() {
		if !slices.ContainsFunc(acct.Status.KeysAtISP, func(k v1alpha1.KeyAtISP) bool { return k.FingerprintMD5 == md5 }) {
			d.t.Errorf("the key %s is at the ISP, and the account's status lists %+v", md5, acct.Status.KeysAtISP)
		}
	}
}

// expectNoSecrets looks for the account's credentials, its private key and
// the passwords of rescue systems in everything written: the host, what
// was on its disks, the account, the checkpoints, the audit log and the
// events.
func (d *rescueHost) expectNoSecrets() {
	d.t.Helper()
	acct, err := d.s.getAccount(d.key.Namespace, "rescue")
	if err != nil && !apierrors.IsNotFound(err) { // (a test may delete it)
		d.t.Fatal(err)
	}
	kept := d.s.hostDisks(d.t, d.key)
	d.mu.Lock()
	defer d.mu.Unlock()
	raw, err := json.Marshal([]any{d.host(), kept, acct, d.checkpoints, d.audit.Events(), d.seen, drain(d.events)})
	if err != nil {
		d.t.Fatal(err)
	}
	secrets := []string{stepsSecret, strings.TrimSpace(strings.Split(d.private, "\n")[2])}
	if d.cloud != nil {
		secrets = append(secrets, d.cloud.RescuePasswords()...)
	}
	for i, secret := range secrets {
		if len(secret) < 8 {
			d.t.Fatalf("secret %d is %d characters long: nothing to look for", i, len(secret))
		}
		if strings.Contains(string(raw), secret) {
			d.t.Errorf("secret %d shows in what meshi wrote", i)
		}
	}
}

// TestAcquireRescue: an acquisition through the rescue system, from its
// request to its end, on Robot and on Hetzner Cloud: the server ends as it
// was, on from its disks or off; what is recorded is what an acquire
// records; the recorded host key stays; the key at the ISP is listed.
func TestAcquireRescue(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		for _, off := range []bool{false, true} {
			for _, enabled := range []bool{false, true} {
				name := string(typ) + map[bool]string{true: ", off", false: ", on"}[off] + map[bool]string{true: ", acquisition on", false: ""}[enabled]
				t.Run(name, func(t *testing.T) {
					setup := rescueSetup{typ: typ, off: off}
					if enabled {
						setup.account = func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true} }
						setup.host = func(h *v1alpha1.MeshiHost) {
							setAcquired(h, v1alpha1.AcquiredFailed, "the server does not hold the account's key", time.Now())
							h.Status.Phase = v1alpha1.HostPending
						}
					}
					d := s.rescueHost(t, setup)
					before := d.host()
					req := d.request(false)
					if h := d.run(v1alpha1.StepCollect); enabled {
						if h.Status.Phase != v1alpha1.HostPending || acquiredReason(h) != v1alpha1.AcquiredInProgress {
							t.Errorf("meanwhile: %s, %q", h.Status.Phase, acquiredReason(h))
						}
					} else if h.Status.Phase != v1alpha1.HostAvailable || v1alpha1.AcquiredCondition(h) != nil {
						t.Errorf("meanwhile: %s, %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h))
					}
					if got := d.srv.System(); got != installtest.SystemRescue {
						t.Errorf("the server runs %s at collect", got)
					}
					h := d.run("")
					finished := d.clock.Now()

					back, system, effects := "the server starts from its disks", installtest.SystemRunning, []string{"arm", "power-off", "power-on", "reset"}
					if off {
						back, system, effects = "the server is switched off again", installtest.SystemOff, []string{"arm", "power-on", "power-off"}
					}
					d.expectServer(system)
					d.expectEffects(effects...)
					if len(d.commands) != 1 || d.commands[0] != "root "+inspect.AcquireCommand {
						t.Errorf("commands in the rescue system: %q", d.commands)
					}

					summary := hardwareSummary(h.Status.Hardware)
					d.expectEnd(h, req, v1alpha1.OperationSucceeded, "acquired through the rescue system: "+summary+"; "+back, audit.OperationSucceeded, "none")
					rec := h.Status.Acquisition
					if rec == nil || rec.Via != v1alpha1.AcquiredViaRescue || rec.Result != v1alpha1.AcquisitionAcquired || rec.OperationID != req.ID ||
						rec.By != "admin" || len(rec.Checks) != 3 || rec.Expected == nil || rec.Expected.Source == v1alpha1.HardwareSourceSSH ||
						rec.AcquiredAt == nil || !rec.AcquiredAt.Time.Equal(finished) {
						t.Errorf("record %+v", rec)
					}
					for _, c := range rec.Checks {
						if c.Result == v1alpha1.CheckFailed {
							t.Errorf("check %+v", c)
						}
					}
					if hw := h.Status.Hardware; hw.Source != v1alpha1.HardwareSourceSSH || len(hw.Disks) == 0 || hw.CollectedAt == nil {
						t.Errorf("hardware %+v", hw)
					}
					if h.Labels[v1alpha1.LabelArch] != h.Status.Hardware.Arch {
						t.Errorf("labels %v, arch %s", h.Labels, h.Status.Hardware.Arch)
					}
					if h.Status.Inspection.HostKey != before.Status.Inspection.HostKey {
						t.Errorf("the recorded host key became %q", h.Status.Inspection.HostKey)
					}
					wantPower := v1alpha1.PowerOn
					if off {
						wantPower = v1alpha1.PowerOff
					}
					if h.Status.Power != wantPower {
						t.Errorf("power %s", h.Status.Power)
					}
					reason := ""
					if enabled {
						reason = v1alpha1.AcquiredAcquired
					}
					if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != reason {
						t.Errorf("phase %s, %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h))
					}

					acct, err := s.getAccount(d.key.Namespace, "rescue")
					if err != nil {
						t.Fatal(err)
					}
					keys := acct.Status.KeysAtISP
					if len(keys) != 1 || keys[0].FingerprintMD5 != d.pub.MD5 || keys[0].FingerprintSHA256 != d.pub.SHA256 ||
						keys[0].Name != "meshi-"+d.key.Namespace+"-rescue-"+md5Digits(d.pub.MD5) || keys[0].RegisteredAt == nil {
						t.Errorf("keys at the ISP in the status: %+v", keys)
					}
					if got := d.keys(); len(got) != 1 || got[d.pub.MD5] != keys[0].Name {
						t.Errorf("keys at the ISP: %v", got)
					}
					d.expectNoSecrets()
				})
			}
		}
	}
}

// rescueCases are the two providers with a server that is on and one that
// is off.
func rescueCases(t *testing.T, run func(t *testing.T, setup rescueSetup)) {
	for _, typ := range bothTypes {
		for _, off := range []bool{false, true} {
			t.Run(string(typ)+map[bool]string{true: ", off", false: ", on"}[off], func(t *testing.T) {
				t.Parallel()
				run(t, rescueSetup{typ: typ, off: off})
			})
		}
	}
}

// expectAsBefore checks that the server runs what it ran before the
// operation, its rescue system not armed, and that the operation armed it
// at most once, shut it down or switched it off at most once, started it into it
// at most once and back at most once.
func (d *rescueHost) expectAsBefore(off bool) {
	d.t.Helper()
	system, resets := installtest.SystemRunning, 2
	if off {
		system, resets = installtest.SystemOff, 1
	}
	d.expectServer(system)
	if arms, n, offs := d.srv.Count("arm"), d.srv.Count("reset")+d.srv.Count("power-on"), d.srv.Count("power-off"); arms > 1 || n > resets || offs > 1 {
		d.t.Errorf("the server saw %q", d.srv.Effects())
	}
}

// TestAcquireRescueRestarts stops meshi right after every write of the
// operation's record, and right after every side effect before anything is
// recorded of it, on the way there, on the way back and in the cleanup;
// a new host controller goes on each time. Nothing is ever sent a second
// time, the server ends as it was, and the key at the ISP is listed. The
// operation goes on where it was: it fails only where meshi cannot know
// whether the arm went out. Whether the server was asked to shut down, or was
// started, the server shows.
func TestAcquireRescueRestarts(t *testing.T) {
	s := needSuite(t)
	const through, script, hostKey = "goes through", "the script fails", "the rescue system's host key is another"
	for _, way := range []string{through, script, hostKey} {
		fails := way != through
		t.Run(way, func(t *testing.T) {
			rescueCases(t, func(t *testing.T, setup rescueSetup) {
				if way == hostKey && setup.typ == cloudType {
					t.Skip("Hetzner Cloud reports no host keys")
				}
				start := func(t *testing.T) *rescueHost {
					d := s.rescueHost(t, setup)
					switch way {
					case script:
						d.output, d.status = "", 1
					case hostKey:
						d.robot.ReportHostKeys(fakehetzner.HostKeyReport{OtherKeys: true})
					}
					d.request(false)
					return d
				}
				d := start(t)
				d.run("")
				d.expectAsBefore(setup.off)
				effects := map[string]int{}
				var stops []string
				for _, e := range d.srv.Effects() {
					effects[e]++
					stops = append(stops, fmt.Sprintf("%s %d", e, effects[e]))
				}
				if d.writes < 8 || len(stops) < 3 {
					t.Fatalf("%d writes, side effects %q: nothing to stop at", d.writes, stops)
				}
				check := func(t *testing.T, d *rescueHost, mayFail func() bool) {
					t.Helper()
					h := d.run("")
					op := h.Status.LastOperation
					if fails || mayFail() {
						if op.State == v1alpha1.OperationFailed && !strings.HasSuffix(op.Message, "; cleanup: done") {
							t.Errorf("ended %s: %s", op.State, op.Message)
						}
					} else if op.State != v1alpha1.OperationSucceeded {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					if fails && op.State != v1alpha1.OperationFailed || op.State == v1alpha1.OperationSucceeded && h.Status.Acquisition.Result != v1alpha1.AcquisitionAcquired {
						t.Errorf("ended %s: %s, record %+v", op.State, op.Message, h.Status.Acquisition)
					}
					d.expectAsBefore(setup.off)
					d.expectKeysListed()
				}
				first := 1
				if way == hostKey {
					// the way there is as that of the others, with a long
					// wait in it
					first = d.cleanupWrite
				}
				for n := first; n <= d.writes; n++ {
					t.Run(fmt.Sprintf("after write %d", n), func(t *testing.T) {
						d := start(t)
						d.stopWrite = n
						check(t, d, func() bool { return false })
					})
				}
				for _, stop := range stops {
					t.Run("at "+stop, func(t *testing.T) {
						d := start(t)
						d.stopEffect = stop
						// whether an arm went out that meshi has no answer to
						// cannot be told from somebody else's
						check(t, d, func() bool { return stop == "arm 1" })
						if !d.stopped {
							t.Error("meshi did not stop")
						}
					})
				}
			})
		})
	}
}

// TestAcquireRescueFails: however the way through the rescue system fails,
// the cleanup brings the server back as it was, and the host is what it
// was before.
func TestAcquireRescueFails(t *testing.T) {
	s := needSuite(t)
	onAgain, offAgain := []string{"arm", "power-off", "power-on", "reset"}, []string{"arm", "power-on", "power-off"}
	for _, tc := range []struct {
		name  string
		only  v1alpha1.ProviderType
		setup func(*rescueHost)
		// message is in the operation's message; on and off are the side effects
		// on a server that is on and off, nil where that is not tried. hard allows
		// the reset.
		message string
		hard    bool
		on, off []string
	}{
		{
			name: "the script fails", message: "collect of acquire-rescue failed: running the acquisition script: it ended with exit status 1",
			setup: func(d *rescueHost) { d.output, d.status = "", 1 },
			on:    onAgain, off: offAgain,
		},
		{
			name: "other host keys, MD5", only: robotType, message: "enter-rescue of acquire-rescue failed: the rescue system did not let meshi in within 15m0s of the server's start: ",
			setup: func(d *rescueHost) { d.robot.ReportHostKeys(fakehetzner.HostKeyReport{OtherKeys: true}) },
			on:    onAgain, off: offAgain,
		},
		{
			name: "other host keys, SHA256", only: robotType, message: "enter-rescue of acquire-rescue failed: the rescue system did not let meshi in within 15m0s of the server's start: ",
			setup: func(d *rescueHost) {
				d.robot.ReportHostKeys(fakehetzner.HostKeyReport{OtherKeys: true, SHA256: true})
			},
			on: onAgain, off: offAgain,
		},
		{
			name: "unreadable host keys", only: robotType, message: "none of the reported fingerprints is in a form ump reads",
			setup: func(d *rescueHost) { d.robot.ReportHostKeys(fakehetzner.HostKeyReport{Unreadable: true}) },
			on:    onAgain, off: offAgain,
		},
		{
			// its own system answers all the time
			name: "the reset does nothing", message: "node-1 started from its own disks again, not into the rescue system, or the reset did not restart it: ", hard: true,
			setup: func(d *rescueHost) {
				d.ignoreButton(true)
				d.srv.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
			},
			on: []string{"arm", "reset", "disarm"},
		},
		{
			name: "the key changed after the start", message: "the account's key changed during the operation",
			setup: func(d *rescueHost) {
				d.stopEffect, d.atEffect = "power-on 1", func() { d.setKey(d.key.Namespace, false) }
			},
			on: onAgain, off: offAgain,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rescueCases(t, func(t *testing.T, setup rescueSetup) {
				if tc.only != "" && tc.only != setup.typ {
					t.Skip("Hetzner Cloud reports no host keys")
				}
				if setup.off && tc.off == nil {
					t.Skip("a server that is off is switched on")
				}
				setup.account = func(a *v1alpha1.MeshiAccount) { a.Spec.Acquisition = &v1alpha1.AcquisitionSpec{Enabled: true} }
				setup.host = func(h *v1alpha1.MeshiHost) {
					setAcquired(h, v1alpha1.AcquiredGrandfathered, "it was known before the account had its hosts acquired", time.Now())
				}
				d := s.rescueHost(t, setup)
				before := d.host()
				tc.setup(d)
				req := d.moveHard(v1alpha1.ThenBack, tc.hard)
				h := d.run("")
				effects := tc.on
				if setup.off {
					effects = tc.off
				}
				d.expectAsBefore(setup.off)
				d.expectEffects(effects...)
				op := h.Status.LastOperation
				if !strings.Contains(op.Message, tc.message) || !strings.HasSuffix(op.Message, "; cleanup: done") {
					t.Errorf("message %q, want %q", op.Message, tc.message)
				}
				d.expectEnd(h, req, v1alpha1.OperationFailed, op.Message, audit.OperationFailed, "done")
				rec := h.Status.Acquisition
				if rec == nil || rec.Via != v1alpha1.AcquiredViaRescue || rec.Result != v1alpha1.AcquisitionFailed || rec.FailedAt == nil || rec.AcquiredAt != nil {
					t.Errorf("record %+v", rec)
				}
				if h.Status.Phase != v1alpha1.HostAvailable || acquiredReason(h) != v1alpha1.AcquiredGrandfathered {
					t.Errorf("phase %s, %+v", h.Status.Phase, v1alpha1.AcquiredCondition(h))
				}
				if h.Status.Inspection.HostKey != before.Status.Inspection.HostKey || h.Status.Power != before.Status.Power || h.Status.Hardware != nil {
					t.Errorf("status %+v", h.Status)
				}
				d.expectNoSecrets()
			})
		})
	}
}

// TestAcquireRescueSilent: a server that answers nothing after its start into the
// rescue system is brought back to its disks all the same: it is asked to shut
// down once more, as meshi cannot tell what it runs, and started. The message does
// not say that it started.
func TestAcquireRescueSilent(t *testing.T) {
	s := needSuite(t)
	rescueCases(t, func(t *testing.T, setup rescueSetup) {
		d := s.rescueHost(t, setup)
		d.afterEffect("power-on 1", func() { d.srv.Cut(time.Hour) })
		req := d.request(false)
		h := d.run("")
		d.srv.Cut(0)
		if setup.off {
			d.expectAsBefore(true)
		} else {
			d.expectServer(installtest.SystemRunning)
			d.expectSwitched("press: running", "start: off", "press: rescue", "start: off")
		}
		end := "; cleanup: done"
		if !setup.off {
			end += "; the server was started from its disks, and does not answer yet"
		}
		if op := h.Status.LastOperation; op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, end) || d.srv.Count("arm") != 1 {
			t.Errorf("ended %s: %s; the server saw %q", op.State, op.Message, d.srv.Effects())
		}
	})
}

// TestAcquireRescueBackUnanswered: the provider does not say whether it
// took the reset back to the disks, and the server answers nothing. meshi
// does not take it for started from its disks, and says that it may still
// run the rescue system. Once the server shows the rescue system again, it
// is reset back.
func TestAcquireRescueBackUnanswered(t *testing.T) {
	s := needSuite(t)
	sent := func(cp *rescueAcquisition) bool { return cp.Back != nil && cp.Back.SentAt != nil && !cp.Back.Accepted }
	for _, tc := range []struct {
		name string
		// forward: the rescue system let meshi in, and the server falls
		// silent on the way back; else it never answers there.
		forward bool
		// stops: meshi stops before the reset goes out, instead of a
		// gateway's error.
		stops bool
		// answers: the server answers again after that reset; unknown: meshi
		// knows no host key of the system on its disks.
		answers, unknown bool
		// login: the host has a login of its own.
		login, back bool
		// changed: the account has another key by then, so that nobody can ask
		// the server what it runs from.
		changed bool
		only    v1alpha1.ProviderType
		// (a server that answers nothing is reset where a person allowed that)
	}{
		{name: "a gateway's error"},
		{name: "meshi stops", stops: true},
		{name: "a gateway's error in the last step", forward: true},
		{name: "meshi stops in the last step", forward: true, stops: true},
		{name: "a gateway's error, and the server answers again", answers: true, back: true},
		{name: "meshi stops, and the server answers again", stops: true, answers: true, back: true},
		{name: "the server answers again, with a key nobody knows", answers: true, unknown: true, back: true},
		// (Robot reported the rescue system's)
		{name: "the server answers again, with a key nobody knows, and lets nobody in", answers: true, unknown: true, changed: true, only: cloudType},
		{name: "a known rescue system answers again", forward: true, answers: true, unknown: true, back: true},
		{name: "the server answers again, a login of its own", answers: true, login: true, back: true},
	} {
		for _, typ := range bothTypes {
			if tc.only != "" && typ != tc.only {
				continue
			}
			t.Run(tc.name+", "+string(typ), func(t *testing.T) {
				t.Parallel()
				setup := rescueSetup{typ: typ, login: tc.login}
				if tc.unknown {
					// its SSH port is one meshi does not look at
					setup.machine = func(o *installtest.Options) { o.RunningPort = 2222 }
					setup.host = func(h *v1alpha1.MeshiHost) { h.Status.Inspection = nil }
				}
				d := s.rescueHost(t, setup)
				d.moveHard(v1alpha1.ThenBack, true)
				if tc.forward {
					d.run(v1alpha1.StepBootBack)
				} else {
					d.afterEffect("power-on 1", func() { d.srv.Cut(time.Hour) })
					d.until("the start", func(*v1alpha1.MeshiHost) bool { return d.srv.Count("power-on") == 1 })
				}
				d.srv.Cut(time.Hour)
				d.mu.Lock()
				d.atEffect, d.stopEffect, d.stopped = nil, "", false
				d.mu.Unlock()
				if tc.stops {
					d.stopRecord = sent
				} else {
					f := fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/*", Status: http.StatusBadGateway, Times: 1}
					if typ == cloudType {
						f.Path = "/servers/*/actions/reset"
						d.cloud.Fail(f)
					} else {
						d.robot.Fail(f)
					}
				}
				d.until("the reset back", func(h *v1alpha1.MeshiHost) bool { return sent(recordOf(h)) })
				if tc.changed {
					d.setKey(d.key.Namespace, false)
				}
				if tc.answers {
					d.srv.Cut(0)
				}
				op := d.run("").Status.LastOperation
				d.srv.Cut(0)
				if tc.back {
					d.expectAsBefore(false)
					end := "; cleanup: done"
					if tc.unknown {
						end += "; the server was started from its disks, and does not answer yet"
					}
					if op.State != map[bool]v1alpha1.OperationState{true: v1alpha1.OperationSucceeded, false: v1alpha1.OperationFailed}[tc.forward] ||
						!tc.forward && !strings.HasSuffix(op.Message, end) {
						t.Errorf("ended %s: %s", op.State, op.Message)
					}
					d.expectEffects("arm", "power-off", "power-on", "reset")
					return
				}
				d.expectServer(installtest.SystemRescue)
				d.expectEffects("arm", "power-off", "power-on")
				if op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "; cleanup did not finish at boot-back (") || !strings.Contains(op.Message, "the server may still run the rescue system") {
					t.Errorf("ended %s: %s", op.State, op.Message)
				}
				if want := "boot-back of acquire-rescue failed: the provider did not say whether it took the reset of server "; tc.forward != strings.HasPrefix(op.Message, want) {
					t.Errorf("message %q", op.Message)
				}
			})
		}
	}
}

// TestAcquireRescueRecordFails: a side effect whose record the API server
// did not take does not go out, and the cleanup undoes what the record
// there is says, not what was about to happen: a server that was not reset
// is not reset back.
func TestAcquireRescueRecordFails(t *testing.T) {
	s := needSuite(t)
	for _, tc := range []struct {
		name  string
		write func(*rescueAcquisition) bool
		// on and off are what a server that is on and one that is off sees; nil
		// for off where that write never comes.
		on, off []string
	}{
		{"of the arm", func(cp *rescueAcquisition) bool { return cp.Rescue != nil && cp.Rescue.Rescue != nil }, []string{}, []string{}},
		{"of the shutdown", func(cp *rescueAcquisition) bool { return cp.pressed() }, []string{"arm", "disarm"}, nil},
		{"of the start", func(cp *rescueAcquisition) bool { return cp.ResetAt != nil }, []string{"arm", "power-off", "disarm", "power-on"}, []string{"arm", "disarm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rescueCases(t, func(t *testing.T, setup rescueSetup) {
				// meshi finds no SSH where it looks, and has no host key of
				// the server: nothing it sees there tells that it runs on
				if setup.off && tc.off == nil {
					t.Skip("it is off")
				}
				setup.machine = func(o *installtest.Options) { o.RunningPort = 2222 }
				setup.host = func(h *v1alpha1.MeshiHost) { h.Status.Inspection = nil }
				d := s.rescueHost(t, setup)
				failed := 0
				d.atWrite = func(cp *rescueAcquisition) error {
					if failed > 0 || !tc.write(cp) {
						return nil
					}
					failed++
					return apierrors.NewInternalError(errors.New("etcdserver: leader changed"))
				}
				req := d.request(false)
				h := d.run("")
				op, end := h.Status.LastOperation, "; cleanup: done"
				if slices.Contains(tc.on, "power-on") && !setup.off {
					end += "; the server was started from its disks, and does not answer yet"
				}
				if failed != 1 || !strings.Contains(op.Message, "etcdserver: leader changed") || !strings.HasSuffix(op.Message, end) {
					t.Errorf("%d writes failed, message %q", failed, op.Message)
				}
				d.expectEnd(h, req, v1alpha1.OperationFailed, op.Message, audit.OperationFailed, "done")
				want := tc.on
				if setup.off {
					want = tc.off
				}
				d.expectEffects(want...)
				d.expectAsBefore(setup.off)
			})
		})
	}
}

// TestAcquireRescueDisksBooted: a server that was off starts from its disks
// instead of the rescue system, as somebody disarmed that one. Where its own
// system answers, nothing is sent to it: it is left on, and the message says
// so, also where nobody knows its host key and it lets nobody in, which no
// rescue system does. One that answers nothing is asked to shut down, and its
// power is cut where it is still on after a while.
func TestAcquireRescueDisksBooted(t *testing.T) {
	s := needSuite(t)
	const refused = "enter-rescue of acquire-rescue failed: the rescue system did not let meshi in within 15m0s of the server's start: "
	for _, tc := range []struct {
		name string
		typ  v1alpha1.ProviderType
		// allow lets meshi's key in to the server's own system; unknown
		// records no host key of it; silent has it answer nothing; ignores has
		// it stay on when it is asked to shut down; may lets the server be reset.
		allow, unknown, silent, ignores, may bool
		// on is what the message adds of a server that is left on.
		on string
		// refuse is the action Hetzner Cloud refuses, refusal how.
		refuse  string
		refusal fakehetzner.Failure
		// soft and hard are how often Hetzner Cloud is asked to shut the
		// server down and to cut its power.
		soft, hard int
	}{
		{name: "it lets meshi in", typ: cloudType, allow: true, on: stillRuns},
		{name: "it refuses meshi's key", typ: cloudType, on: stillRuns},
		{name: "no host key is recorded, and it lets meshi in", typ: cloudType, unknown: true, allow: true, on: stillRuns},
		{name: "no host key is recorded", typ: cloudType, unknown: true, on: mayRun},
		{name: "Robot, it lets meshi in", typ: robotType, allow: true, on: stillRuns},
		{name: "Robot, no host key is recorded, and it lets meshi in", typ: robotType, unknown: true, allow: true, on: stillRuns},
		{name: "Robot, no host key is recorded", typ: robotType, unknown: true, on: mayRun},
		{name: "Robot, it is silent", typ: robotType, silent: true},
		{name: "it is silent", typ: cloudType, silent: true, soft: 1},
		{name: "it is silent and ignores the shutdown", typ: cloudType, silent: true, ignores: true, soft: 1, on: mayRun},
		{name: "it is silent and ignores the shutdown, with the leave to reset it", typ: cloudType, silent: true, ignores: true, may: true, soft: 1, hard: 1},
		{
			// once a minute, until backLimit passed
			name: "it is silent, and every shutdown is refused", typ: cloudType, silent: true, may: true, soft: 5, hard: 1,
			refuse: "shutdown", refusal: fakehetzner.Failure{Status: http.StatusInternalServerError},
		},
		{
			// a wait as long as backLimit, in which nobody asked the system
			name: "it is silent, and the shutdown hits the rate limit", typ: cloudType, silent: true, soft: 2,
			refuse: "shutdown", refusal: fakehetzner.Failure{Status: http.StatusTooManyRequests, Times: 1},
		},
		{
			name: "it is silent and ignores the shutdown, and the power-off is refused", typ: cloudType, silent: true, ignores: true, may: true, soft: 1, hard: 3,
			refuse: "poweroff", refusal: fakehetzner.Failure{Status: http.StatusInternalServerError, Times: 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			setup := rescueSetup{typ: tc.typ, off: true}
			if tc.unknown {
				setup.host = func(h *v1alpha1.MeshiHost) { h.Status.Inspection = nil }
			}
			d := s.rescueHost(t, setup)
			if tc.allow {
				key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(d.pub.Line))
				if err != nil {
					t.Fatal(err)
				}
				d.srv.Allow(installtest.SystemRunning, "root", key)
			}
			effects := []string{"arm", "disarm", "power-on"}
			system := installtest.SystemRunning
			if tc.on == "" {
				system, effects = installtest.SystemOff, append(effects, "power-off")
			}
			d.atWrite = func(cp *rescueAcquisition) error {
				if cp.ResetAt != nil {
					d.srv.Disarm()
					if tc.silent {
						d.srv.Cut(24 * time.Hour)
					}
				}
				return nil
			}
			if tc.ignores {
				d.stopEffect, d.atEffect = "power-off 1", d.srv.PowerOn
				if tc.on == "" {
					effects = append(effects, "power-on", "power-off")
				} else {
					effects = append(effects, "power-off", "power-on")
				}
			}
			if tc.refuse != "" {
				tc.refusal.Method, tc.refusal.Path = http.MethodPost, "/servers/*/actions/"+tc.refuse
				d.cloud.Fail(tc.refusal)
			}
			before := d.host()
			d.moveHard(v1alpha1.ThenBack, tc.may)
			h := d.run("")
			d.expectServer(system)
			d.expectEffects(effects...)
			begins, ends := refused, "; cleanup: done"
			if tc.on != "" {
				ends += "; " + tc.on
			}
			if tc.on == stillRuns {
				begins = "node-1 started from its own disks again, not into the rescue system: "
			}
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, begins) || !strings.HasSuffix(op.Message, ends) {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if h.Status.Power != map[bool]v1alpha1.PowerState{true: v1alpha1.PowerOff, false: v1alpha1.PowerOn}[tc.on == ""] {
				t.Errorf("the host's power is %s", h.Status.Power)
			}
			if len(d.commands) != 0 {
				t.Errorf("ran %q", d.commands)
			}
			if tc.typ == robotType {
				want := []string{"power"}
				if tc.on == "" {
					want = append(want, "power")
				}
				if got := d.robot.Resets(d.server); !slices.Equal(got, want) {
					t.Errorf("resets %q", got)
				}
			} else {
				actions := fmt.Sprintf("/servers/%d/actions/", d.server)
				if soft, hard := d.cloud.Requests(actions+"shutdown"), d.cloud.Requests(actions+"poweroff"); soft != tc.soft || hard != tc.hard {
					t.Errorf("%d shutdowns, %d times the power cut, want %d and %d", soft, hard, tc.soft, tc.hard)
				}
			}
			if h.Status.Hardware != nil || !slices.Equal(v1alpha1.SeenHostKeys(h), v1alpha1.SeenHostKeys(before)) {
				t.Errorf("hardware %+v, host keys %q", h.Status.Hardware, v1alpha1.SeenHostKeys(h))
			}
		})
	}
}

// TestAcquireRescueBackHalfRead: a server started from its disks instead of
// the rescue system, and only the recorded fingerprint tells its system:
// its SSH did not answer when the rescue system was armed. Where it shows
// one host key on the way back, and no connection comes up for the next,
// meshi does not take it for the rescue system: it looks again, and does
// not reset it.
func TestAcquireRescueBackHalfRead(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: typ})
			var back atomic.Bool
			var looks atomic.Int32
			d.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if d.srv.Count("power-on") == 0 || back.Load() && looks.Add(1) == 2 {
					return nil, errors.New("connection refused")
				}
				return d.srv.Dial(ctx, network, addr)
			}
			d.restart()
			d.atWrite = func(cp *rescueAcquisition) error {
				if cp.ResetAt != nil {
					d.srv.Disarm()
				}
				return nil
			}
			// cancelled before a look finds its own system there
			d.stopEffect, d.atEffect = "power-on 1", d.withdraw
			d.request(false)
			h := d.run(v1alpha1.StepBootBack)
			if keys := recordOf(h).Rescue.HostKeys; keys.Running != "" || keys.Rescue != "" {
				t.Fatalf("meshi knows a host key: %+v", keys)
			}
			back.Store(true)
			h = d.run("")
			d.expectServer(installtest.SystemRunning)
			d.expectEffects("arm", "power-off", "disarm", "power-on")
			if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.HasSuffix(op.Message, "; cleanup: done") {
				t.Errorf("ended %s: %s", op.State, op.Message)
			}
			if looks.Load() < 4 {
				t.Errorf("%d connections on the way back: meshi did not look again", looks.Load())
			}
		})
	}
}

// TestAcquireRescueLongErrors: an ISP that answers with very long errors
// fills neither the log nor the operation's message, which still says how
// the cleanup went.
func TestAcquireRescueLongErrors(t *testing.T) {
	s := needSuite(t)
	d := s.rescueHost(t, rescueSetup{typ: robotType})
	long := strings.Repeat("x", 1<<20)
	server := strconv.Itoa(d.server)
	d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/" + server, Status: http.StatusConflict, Code: long, Times: 1})
	d.robot.Fail(fakehetzner.Failure{Method: http.MethodDelete, Path: "/boot/" + server + "/rescue", Status: http.StatusInternalServerError, Code: long, Times: 2})
	lines, longest := 0, 0
	d.log = funcr.New(func(prefix, args string) {
		lines++
		longest = max(longest, len(prefix)+len(args))
	}, funcr.Options{Verbosity: 1})
	d.request(false)
	op := d.run("").Status.LastOperation
	if op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, "shut-down of acquire-rescue failed: ") || !strings.Contains(op.Message, "xxx") || !strings.HasSuffix(op.Message, "; cleanup: done") {
		t.Errorf("ended %s: %s", op.State, op.Message)
	}
	d.expectEffects("arm", "disarm")
	if lines < 3 || longest > 8<<10 {
		t.Errorf("%d lines in the log, the longest of %d bytes", lines, longest)
	}
}

// TestAcquireRescueCancelled: a cancel, or an archive with kubectl, at any
// step brings the server back as it was.
func TestAcquireRescueCancelled(t *testing.T) {
	s := needSuite(t)
	for _, archive := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancelled", true: "archived"}[archive], func(t *testing.T) {
			rescueCases(t, func(t *testing.T, setup rescueSetup) {
				for _, at := range []string{v1alpha1.StepArmRescue, "arm 1", v1alpha1.StepShutDown, "power-off 1", v1alpha1.StepEnterRescue, "power-on 1", v1alpha1.StepCollect, v1alpha1.StepLeaveRescue, v1alpha1.StepBootBack} {
					if at == "power-off 1" && setup.off {
						continue
					}
					t.Run("at "+at, func(t *testing.T) {
						d := s.rescueHost(t, setup)
						stop, want, event, suffix := d.removeRequest, "cancelled: the request was removed while acquire-rescue ran", audit.OperationCancelled, "; cleanup: done"
						if archive {
							stop, want, event = d.archive, "archived: the host was archived while acquire-rescue ran", audit.OperationFailed
						}
						if at == "power-off 1" || at == v1alpha1.StepEnterRescue && !setup.off {
							suffix += "; the server went off, and its own system runs again"
						}
						req := d.request(false)
						if strings.Contains(at, " ") {
							d.stopEffect, d.atEffect = at, stop
						} else {
							d.run(at)
							stop()
						}
						h := d.run("")
						d.expectAsBefore(setup.off)
						d.expectEnd(h, req, v1alpha1.OperationFailed, want+suffix, event, "done")
						switch {
						case at == v1alpha1.StepArmRescue:
							// nothing was armed yet: nothing is touched
							d.expectEffects()
						case at == "arm 1", at == v1alpha1.StepShutDown, at == v1alpha1.StepEnterRescue && setup.off:
							d.expectEffects("arm", "disarm")
						case at == "power-off 1", at == v1alpha1.StepEnterRescue:
							d.expectEffects("arm", "power-off", "disarm", "power-on")
						}
						if archive != (h.Status.Phase == v1alpha1.HostArchived) {
							t.Errorf("phase %s", h.Status.Phase)
						}
					})
				}
			})
		})
	}
}

// TestAcquireRescueArmedBefore: a rescue system somebody else armed is
// left as it is, armed, and nothing is reset.
func TestAcquireRescueArmedBefore(t *testing.T) {
	s := needSuite(t)
	_, other, err := sshkey.Generate("someone", "else")
	if err != nil {
		t.Fatal(err)
	}
	rescueCases(t, func(t *testing.T, setup rescueSetup) {
		for _, at := range []string{v1alpha1.StepCheck, v1alpha1.StepArmRescue} {
			t.Run("before "+at, func(t *testing.T) {
				d := s.rescueHost(t, setup)
				req := d.request(false)
				if at != v1alpha1.StepCheck {
					d.run(at)
				}
				if _, err := d.srv.Arm([]string{string(ssh.MarshalAuthorizedKey(other))}); err != nil {
					t.Fatal(err)
				}
				problems := len(d.srv.Problems())
				h := d.run("")
				d.expectEnd(h, req, v1alpha1.OperationFailed, "arm-rescue of acquire-rescue failed: a rescue system is armed already; meshi leaves it: disarm it at the ISP or wait for whoever armed it; cleanup: done", audit.OperationFailed, "done")
				d.expectEffects("arm")
				if !d.srv.Armed() || len(d.srv.Problems()) != problems {
					t.Errorf("armed: %v, problems %q", d.srv.Armed(), d.srv.Problems())
				}
				if want := map[bool]string{false: installtest.SystemRunning, true: installtest.SystemOff}[setup.off]; d.srv.System() != want {
					t.Errorf("the server runs %s", d.srv.System())
				}
				if len(d.keys()) != 0 {
					t.Errorf("keys at the ISP: %v", d.keys())
				}
			})
		}
	})
}

// TestAcquireRescueRefused: what cannot work ends the operation before
// anything is armed, reset or registered.
func TestAcquireRescueRefused(t *testing.T) {
	s := needSuite(t)
	claim := &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: "clusters", Name: "node-1"}
	const claimed = "the host is claimed by MeshiMachine clusters/node-1: acquire-rescue never runs on a claimed host"
	leftAlone := &v1alpha1.HostHold{Reason: v1alpha1.HoldInUse, By: "user:bob", Note: "runs the old shop"}
	const alone = " alone: it is in use. Release it first"
	for _, tc := range []struct {
		name  string
		typ   v1alpha1.ProviderType
		force bool
		setup rescueSetup
		// change changes the account, the host or the ISP before the
		// operation.
		change  func(*rescueHost)
		message string
	}{
		{name: "claimed", typ: robotType, setup: rescueSetup{host: func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = claim }}, message: claimed},
		{name: "claimed, with force", typ: cloudType, force: true, setup: rescueSetup{host: func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef = claim }}, message: claimed},
		{name: "left alone", typ: robotType, setup: rescueSetup{host: func(h *v1alpha1.MeshiHost) { h.Spec.Hold = leftAlone }}, message: alone},
		{name: "left alone, with force", typ: cloudType, force: true, setup: rescueSetup{host: func(h *v1alpha1.MeshiHost) { h.Spec.Hold = leftAlone }}, message: "bob left "},
		{
			name: "left alone as it starts", typ: robotType, force: true, message: alone,
			change: func(d *rescueHost) {
				d.beforeWrite = func() {
					h := d.host()
					h.Spec.Hold = leftAlone
					if err := d.s.c.Update(context.Background(), h); err != nil {
						d.t.Error(err)
					}
				}
			},
		},
		{
			name: "claimed as it starts", typ: robotType, force: true, message: claimed,
			change: func(d *rescueHost) {
				d.beforeWrite = func() {
					h := d.host()
					h.Spec.ConsumerRef = claim
					if err := d.s.c.Update(context.Background(), h); err != nil {
						d.t.Error(err)
					}
				}
			},
		},
		{
			name: "missing", typ: robotType, message: "account rescue does not list server 2345601",
			setup: rescueSetup{host: func(h *v1alpha1.MeshiHost) {
				h.Status.Phase, h.Status.Conditions[0].Status, h.Status.Conditions[0].Reason = v1alpha1.HostMissing, metav1.ConditionFalse, ReasonNotListed
			}},
		},
		{
			name: "no key", typ: robotType, message: "acquire-rescue needs the account's SSH key",
			setup: rescueSetup{account: func(a *v1alpha1.MeshiAccount) {
				a.Spec.Inspection = &v1alpha1.InspectionSpec{PasswordRef: &v1alpha1.SecretReference{Name: "password"}}
			}},
		},
		{
			name: "the key's secret is gone", typ: robotType, message: "rescue-ssh-2",
			setup: rescueSetup{account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.SSHKeyRef.Name = "rescue-ssh-2" }},
		},
		{
			name: "Hetzner Cloud without the leave to trust the first key", typ: cloudType, message: `turn on "Trust a rescue system's first host key" in the account's settings (spec.acquisition.rescue.trustFirstHostKey)`,
			setup: rescueSetup{account: func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.PasswordToNewHostKey = false }},
		},
		{
			name: "no IPv4 address", typ: robotType, message: "acquire-rescue needs an IPv4 address",
			setup: rescueSetup{host: func(h *v1alpha1.MeshiHost) { h.Status.Addresses = v1alpha1.HostAddresses{IPv6: "2001:db8:10:1::2"} }},
		},
		{
			name: "a server without a rescue system", typ: robotType, message: "BOOT_NOT_AVAILABLE",
			change: func(d *rescueHost) { d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoRescue = true }) },
		},
		{
			name: "a server without reset", typ: robotType, message: "reading the power of server 2345601 failed",
			change: func(d *rescueHost) { d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoReset = true }) },
		},
		{
			name: "a Read token", typ: cloudType, message: "the account's Hetzner Cloud token has Read permission only: a rescue boot needs a Read & Write token",
			change: func(d *rescueHost) { d.readToken() },
		},
		{
			name: "a Read token, the key in the project", typ: cloudType, message: "the account's Hetzner Cloud token has Read permission only: a rescue boot needs a Read & Write token",
			change: func(d *rescueHost) {
				// another host's acquisition registered it
				d.registerKey()
				d.readToken()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.setup.typ = tc.typ
			d := s.rescueHost(t, tc.setup)
			if tc.change != nil {
				tc.change(d)
			}
			keys := len(d.keys())
			req := d.request(tc.force)
			h := d.run("")
			op := h.Status.LastOperation
			if op.ID != req.ID || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, tc.message) {
				t.Errorf("ended %s: %s; want %q", op.State, op.Message, tc.message)
			}
			d.expectEffects()
			if d.srv.Armed() || len(d.keys()) != keys {
				t.Errorf("armed: %v, keys at the ISP: %v", d.srv.Armed(), d.keys())
			}
			d.expectNoSecrets()
		})
	}
}

// changeRobot changes what Robot says of the server.
func (d *rescueHost) changeRobot(change func(*fakehetzner.RobotServer)) {
	d.t.Helper()
	s, ok := d.robot.Server(d.server)
	if !ok {
		d.t.Fatalf("no server %d", d.server)
	}
	change(&s)
	d.robot.AddServer(s)
	if err := d.robot.SetMachine(d.server, d.srv); err != nil {
		d.t.Fatal(err)
	}
}

// readToken gives the account a token of Read permission.
func (d *rescueHost) readToken() {
	d.t.Helper()
	const token = "cloud-read-token-planted-0452"
	d.cloud.SetReadToken(token)
	var sec corev1.Secret
	key := types.NamespacedName{Namespace: d.key.Namespace, Name: "rescue-credentials"}
	if err := d.s.c.Get(context.Background(), key, &sec); err != nil {
		d.t.Fatal(err)
	}
	d.s.updateSecret(d.t, key.Namespace, key.Name, map[string]string{"token": token, "url": string(sec.Data["url"])})
}

// registerKey registers the account's key at the ISP, as an earlier rescue
// boot of another server did.
func (d *rescueHost) registerKey() {
	d.t.Helper()
	acct, err := d.s.getAccount(d.key.Namespace, "rescue")
	if err != nil {
		d.t.Fatal(err)
	}
	a, err := ispclient.New(d.s.c, ispclient.Options{}).Get(context.Background(), acct)
	if err != nil {
		d.t.Fatal(err)
	}
	other := provider.Machine{Provider: string(d.typ), Account: "rescue", ID: strconv.Itoa(fakehetzner.CloudWebNBG)}
	if d.typ == robotType {
		other.ID = strconv.Itoa(fakehetzner.RobotWorker2)
	}
	p, err := newRescueProvider(a)
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := p.EnableRescue(context.Background(), other, provider.RescueOptions{Keys: []provider.PublicKey{{Name: keyName(acct, d.pub.MD5), Data: d.pub.Line}}}); err != nil {
		d.t.Fatal(err)
	}
	if err := p.DisableRescue(context.Background(), other); err != nil {
		d.t.Fatal(err)
	}
}

// TestAcquireRescueISPErrors: the provider's rate limit at the arm, at the
// shutdown, at the start and on the way back has the step wait; a refused
// shutdown has the cleanup disarm the rescue system; a reset nobody answered for
// is not sent again while the server may still come up.
func TestAcquireRescueISPErrors(t *testing.T) {
	s := needSuite(t)
	server, through := strconv.Itoa(fakehetzner.RobotWorker1), []string{"arm", "power-off", "power-on", "reset"}
	limit := func(method, path string) func(*rescueHost) {
		return func(d *rescueHost) {
			d.robot.Fail(fakehetzner.Failure{Method: method, Path: path, Status: http.StatusForbidden, Code: "RATE_LIMIT_EXCEEDED", Times: 1})
		}
	}
	for _, tc := range []struct {
		name string
		// step is where fail is called, before the step runs.
		step string
		fail func(*rescueHost)
		// waits says that the operation waited for the rate limit.
		waits   bool
		message string
		effects []string
	}{
		{"rate limit at the arm", v1alpha1.StepArmRescue, limit(http.MethodPost, "/boot/"+server+"/rescue"), true, "", through},
		{"rate limit at the shutdown", v1alpha1.StepShutDown, limit(http.MethodPost, "/reset/"+server), true, "", through},
		{"rate limit at the start", v1alpha1.StepEnterRescue, limit(http.MethodPost, "/reset/"+server), true, "", through},
		{"rate limit on the way back", v1alpha1.StepBootBack, limit(http.MethodPost, "/reset/"+server), true, "", through},
		{
			"no reset", v1alpha1.StepShutDown,
			func(d *rescueHost) { d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoReset = true }) },
			false, "shut-down of acquire-rescue failed: ", []string{"arm", "disarm"},
		},
		{
			"a server error at the arm", v1alpha1.StepArmRescue,
			func(d *rescueHost) {
				d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/boot/" + server + "/rescue", Status: http.StatusInternalServerError, Times: 1})
			},
			false, "arm-rescue of acquire-rescue failed: ", nil,
		},
		{
			"no answer on the way back", v1alpha1.StepBootBack,
			func(d *rescueHost) {
				d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/" + server, Status: http.StatusBadGateway, Times: 1})
			},
			false, "", through,
		},
		{
			"refused on the way back", v1alpha1.StepBootBack,
			func(d *rescueHost) {
				d.robot.Fail(fakehetzner.Failure{Method: http.MethodPost, Path: "/reset/" + server, Status: http.StatusInternalServerError, Times: 1})
			},
			false, "boot-back of acquire-rescue failed: resetting the server back to its disks failed: ", through,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := s.rescueHost(t, rescueSetup{typ: robotType})
			req := d.request(false)
			d.run(tc.step)
			started := d.clock.Now()
			tc.fail(d)
			h := d.run("")
			d.expectAsBefore(false)
			d.expectEffects(tc.effects...)
			op := h.Status.LastOperation
			if tc.message == "" && op.State != v1alpha1.OperationSucceeded || tc.message != "" && (op.State != v1alpha1.OperationFailed || !strings.HasPrefix(op.Message, tc.message)) {
				t.Errorf("ended %s: %s; want %q", op.State, op.Message, tc.message)
			}
			if waited := d.clock.Now().Sub(started) >= RateLimitDelay; op.ID != req.ID || waited != tc.waits {
				t.Errorf("the operation took %s more", d.clock.Now().Sub(started))
			}
			waits := tc.step + " hit the provider's rate limit; it runs again in 5m0s"
			if tc.step == v1alpha1.StepEnterRescue {
				waits = "it is off: the ISP takes no requests now; meshi starts it as soon as it does"
			}
			if evs := drain(d.events); tc.waits != hasEvent(evs, "Normal "+EventOperationWaiting+" acquire-rescue waits: "+waits) {
				t.Errorf("events %q", evs)
			}
		})
	}
}

// TestAcquireRescuePort: the system on the server's disks answers on a
// port of its own and no host key of it is recorded; the rescue system
// answers on 22 all the same.
func TestAcquireRescuePort(t *testing.T) {
	s := needSuite(t)
	rescueCases(t, func(t *testing.T, setup rescueSetup) {
		setup.account = func(a *v1alpha1.MeshiAccount) { a.Spec.Inspection.Port = 2222 }
		setup.machine = func(o *installtest.Options) { o.RunningPort = 2222 }
		setup.host = func(h *v1alpha1.MeshiHost) { h.Status.Inspection = nil }
		d := s.rescueHost(t, setup)
		d.request(false)
		h := d.run("")
		d.expectAsBefore(setup.off)
		if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || h.Status.Inspection.HostKey != "" {
			t.Errorf("ended %s: %s, inspection %+v", op.State, op.Message, h.Status.Inspection)
		}
	})
}

// TestAcquireRescueKeyOnce: two hosts of one account, acquired at the same
// time, register its key at the ISP once; the next host finds it there.
func TestAcquireRescueKeyOnce(t *testing.T) {
	s := needSuite(t)
	for _, typ := range bothTypes {
		t.Run(string(typ), func(t *testing.T) {
			t.Parallel()
			first := s.rescueHost(t, rescueSetup{typ: typ})
			second := first.sibling()
			var wg sync.WaitGroup
			for _, d := range []*rescueHost{first, second} {
				d.request(false)
				wg.Go(func() { d.run("") })
			}
			wg.Wait()
			for _, d := range []*rescueHost{first, second} {
				d.expectAsBefore(false)
				if op := d.op(); op.State != v1alpha1.OperationSucceeded {
					t.Errorf("%s ended %s: %s", d.key.Name, op.State, op.Message)
				}
			}
			acct, err := s.getAccount(first.key.Namespace, "rescue")
			if err != nil {
				t.Fatal(err)
			}
			if got := first.keys(); len(got) != 1 || got[first.pub.MD5] == "" || len(acct.Status.KeysAtISP) != 1 {
				t.Errorf("keys at the ISP %v, in the status %+v", got, acct.Status.KeysAtISP)
			}

			// another key is another one at the ISP; the first stays
			old := first.pub.MD5
			first.setKey(first.key.Namespace, false)
			first.request(false)
			if h := first.run(""); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
				t.Errorf("with a new key: %+v", h.Status.LastOperation)
			}
			if acct, err = s.getAccount(first.key.Namespace, "rescue"); err != nil {
				t.Fatal(err)
			}
			got := acct.Status.KeysAtISP
			if len(got) != 2 || got[0].FingerprintMD5 != old || got[1].FingerprintMD5 != first.pub.MD5 || len(first.keys()) != 2 {
				t.Errorf("with a new key: keys at the ISP %v, in the status %+v", first.keys(), got)
			}
		})
	}
}

// sibling is another server of the account, with its host.
func (d *rescueHost) sibling() *rescueHost {
	d.t.Helper()
	base := *d.directHost
	base.audit, base.events, base.seen = &audit.MemoryRecorder{}, events.NewFakeRecorder(1000), nil
	base.clock = &testClock{now: d.clock.Now()}
	sib := &rescueHost{directHost: &base, typ: d.typ, robot: d.robot, cloud: d.cloud, pub: d.pub, private: d.private, output: d.output}
	sib.server, sib.address = fakehetzner.RobotWorker2, "192.0.2.12"
	if d.typ == cloudType {
		sib.server, sib.address = fakehetzner.CloudWebNBG, "198.51.100.12"
	}
	sib.addHost(rescueSetup{typ: d.typ})
	// one meshi process has one cache, whose lock the two arms share
	sib.r.Options.Cache = d.r.Options.Cache
	return sib
}
