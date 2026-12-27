// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/audit"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/sshlogin"
)

// This file carries a terminal from its first message to its last one. Whatever
// happens, exactly one reason ends it (end), and then nothing of it is left: no
// connection to the server, no place in the limit, no goroutine but for those that
// a server can hold in x/crypto (sshlogin.Terminal.Close).

// The bounds of a terminal's memory, against a server that floods and a page that
// does not read. sshlogin.Line bounds what the server sent and nobody has read.
const (
	// maxUndrawn is how much of what the shell shows may be on its way to the
	// page, or there and not drawn: then meshi stops reading.
	maxUndrawn = 512 << 10
	// maxTyped is how much of what is typed or pasted may wait for the server. A
	// page sends no more than that before it learns that some of it went on
	// (typed), and typedStep is how often it learns.
	maxTyped  = 256 << 10
	typedStep = 32 << 10
	// maxTerminalSide is the most columns and rows that a terminal has.
	maxTerminalSide = 1000
)

// pageMessage is a message of the page after its first one.
type pageMessage struct {
	Type string `json:"type"`
	// Cols and Rows are the new size (resize).
	Cols int `json:"cols"`
	Rows int `json:"rows"`
	// Bytes is how many bytes the page has drawn since it said so last (shown).
	Bytes int64 `json:"bytes"`
	// Ticket is a new proof of the second factor (extend).
	Ticket string `json:"ticket"`
}

// terminalOpened tells the page that the shell is there, and again when its end
// moved.
type terminalOpened struct {
	Type string `json:"type"`
	// ID is the terminal's in the audit log.
	ID     string    `json:"id"`
	EndsAt time.Time `json:"endsAt"`
	// IdleSeconds is how long it goes on without a key.
	IdleSeconds int64 `json:"idleSeconds"`
}

// terminalNotExtended says why the end did not move; the terminal goes on.
type terminalNotExtended struct {
	Type    string `json:"type"`
	Factor  string `json:"factor,omitempty"`
	Message string `json:"message"`
}

// terminalTyped says how many bytes more of what the page sent went to the server.
type terminalTyped struct {
	Type  string `json:"type"`
	Bytes int    `json:"bytes"`
}

// terminalPong answers a page that asks whether meshi is still there.
type terminalPong struct {
	Type string `json:"type"`
}

// terminal is one terminal on a host.
type terminal struct {
	s        *Server
	r        *http.Request
	ps       authz.PersonSession
	ws       *websocket.Conn
	ns, name string
	// id names it in the audit log.
	id string
	// free says that there was a place for it in the limit.
	free bool

	// ctx ends with the terminal, or with meshi, and wire when the connection to
	// the page is to be cut: a message is not sent on a context that has ended.
	// talk is wire for the workers: a write that is under way when it ends cuts the
	// connection, and where there is none, that stays for the last message.
	ctx    context.Context
	cancel context.CancelFunc
	wire   context.Context
	cut    context.CancelFunc
	talk   context.Context
	hush   context.CancelFunc
	// first gets the page's first message; asked, which only the reader has, says
	// that it came.
	first chan *terminalOpen
	asked bool
	// workers are the goroutines that carry the terminal, but for the one that
	// reads the page's messages.
	workers sync.WaitGroup

	// login and address are where it logged in and the host's address then, own
	// says that this is meshi's own server; open writes them, before the workers
	// begin.
	login   sshlogin.Shell
	address string
	own     bool
	// maxDuration and idle are the limits that it was opened with.
	maxDuration, idle time.Duration

	mu sync.Mutex
	// ended is why it ended; nil while it has not.
	ended *terminalEnd
	// details are those of its audit event.
	details map[string]string
	// opened is when the shell was there, endsAt the end that the person was
	// told, active when they pressed a key last.
	opened, endsAt, active time.Time
	// capped says that endsAt is the session's end.
	capped bool
	// extending says that a new end is being looked at.
	extending bool
	// pings are the signs of life that the page waits for: one on its way, and one
	// more.
	pings int
	// typed is what waits for the server, and cols and rows the size it has not
	// heard of (0: none).
	typed      []byte
	cols, rows int

	// input wakes the writer to the server, drawn the readers of what it shows,
	// and touched the checker: somebody pressed a key.
	input, drawn, touched chan struct{}
	// out is held while a piece of what the shell shows goes to the page.
	out sync.Mutex
	// undrawn counts what the page has not drawn yet; shown and sent the bytes in
	// each direction.
	undrawn, shown, sent atomic.Int64
}

func newTerminal(s *Server, r *http.Request, ps authz.PersonSession, ws *websocket.Conn, free bool) *terminal {
	t := &terminal{
		s: s, r: r, ps: ps, ws: ws, ns: r.PathValue("namespace"), name: r.PathValue("name"), id: newRequestID(), free: free,
		first: make(chan *terminalOpen, 1), details: map[string]string{},
		input: make(chan struct{}, 1), drawn: make(chan struct{}, 1), touched: make(chan struct{}, 1),
	}
	t.ctx, t.cancel = context.WithCancel(r.Context())
	t.wire, t.cut = context.WithCancel(context.WithoutCancel(r.Context()))
	t.talk, t.hush = context.WithCancel(t.wire)
	return t
}

// end ends the terminal for this reason, unless another one came before.
func (t *terminal) end(e *terminalEnd) {
	t.mu.Lock()
	if t.ended == nil {
		if t.r.Context().Err() != nil {
			// whatever broke, it did so since meshi stops
			e = stopping()
		}
		t.ended = e
	}
	t.mu.Unlock()
	t.cancel()
}

// stopping is also what a terminal hears that the chart's values turned off: they
// replace the pods.
func stopping() *terminalEnd {
	return over(endStopping, "meshi stops here, or restarts for an update or new settings. Try again in a moment.")
}

// spawn runs fn beside the others, unless the terminal has ended.
func (t *terminal) spawn(fn func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended == nil {
		t.workers.Go(fn)
	}
}

// note adds details, in pairs, to the audit event of the terminal.
func (t *terminal) note(pairs ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] != "" {
			t.details[pairs[i]] = pairs[i+1]
		}
	}
}

// run carries the terminal to its end.
func (t *terminal) run() {
	var reader sync.WaitGroup
	reader.Go(t.read)
	defer func() {
		t.cut()
		reader.Wait()
	}()
	stop := context.AfterFunc(t.r.Context(), func() { t.end(stopping()) })
	defer stop()

	if !t.free {
		t.end(notOpened(problemTooMany, "You have %d terminals open. Close one.", maxTerminalsPerSession))
		t.notOpened()
		t.part()
		return
	}
	in, e := t.firstMessage()
	if e != nil {
		t.end(e)
		t.notOpened()
		t.part()
		return
	}
	shell, e := t.open(in)
	if e != nil {
		t.end(e)
		t.notOpened()
		t.part()
		return
	}
	t.carry(shell)
	t.closed()
	t.part()
}

// firstMessage waits for what the page wants.
func (t *terminal) firstMessage() (*terminalOpen, *terminalEnd) {
	late := time.NewTimer(t.s.terminalLimits.first)
	defer late.Stop()
	select {
	case in := <-t.first:
		return in, nil
	case <-late.C:
	case <-t.ctx.Done():
	}
	return nil, notOpened(problemMessage, "The page did not say in %s what to open.", inWords(t.s.terminalLimits.first))
}

// notOpened records why the terminal did not open. A page that went before it asked
// for one is no event.
func (t *terminal) notOpened() {
	t.mu.Lock()
	e, details := t.ended, t.details
	t.mu.Unlock()
	switch {
	case e.denied != nil:
		t.s.recordDenied(t.r, e.denied)
		return
	case e.Problem == "" && len(details) == 0 && (e.Reason == endClosed || e.Reason == endStopping):
		return
	}
	reason := e.Reason
	if e.Problem != "" {
		reason = e.Problem
	}
	t.recordShell(audit.ShellOpened, audit.Failure, reason, details)
}

// closed records the end of a terminal that was open.
func (t *terminal) closed() {
	t.mu.Lock()
	e, opened := t.ended, t.opened
	t.mu.Unlock()
	t.recordShell(audit.ShellClosed, audit.Success, e.Reason, map[string]string{
		"duration":        t.s.now().Sub(opened).Round(time.Second).String(),
		"bytesToServer":   strconv.FormatInt(t.sent.Load(), 10),
		"bytesFromServer": strconv.FormatInt(t.shown.Load(), 10),
	})
}

// part tells the page why the terminal ended, and hangs up.
func (t *terminal) part() {
	t.mu.Lock()
	e := t.ended
	t.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.wire, t.s.terminalLimits.parting)
	defer cancel()
	if t.send(ctx, e) != nil {
		_ = t.ws.CloseNow()
		return
	}
	// The library waits longer than that for the page to hang up too; the end of
	// the reader's context cuts the connection.
	cut := time.AfterFunc(t.s.terminalLimits.parting, t.cut)
	defer cut.Stop()
	_ = t.ws.Close(websocket.StatusNormalClosure, e.Reason)
}

// send sends a message to the page.
func (t *terminal) send(ctx context.Context, message any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(message); err != nil {
		return err
	}
	return t.ws.Write(ctx, websocket.MessageText, bytes.TrimSpace(buf.Bytes()))
}

// carry starts the terminal and holds it until it ended: it watches the two limits
// of time itself. What it leaves is the connection to the page.
func (t *terminal) carry(shell *sshlogin.Terminal) {
	s, limits := t.s, t.s.terminalLimits
	now := s.now()
	settings := s.site.Load().config.File.Terminal
	t.maxDuration, t.idle = settings.MaxDuration.Duration, settings.IdleTimeout.Duration
	t.mu.Lock()
	t.opened, t.active = now, now
	t.setEnd(now)
	opened := terminalOpened{Type: "opened", ID: t.id, EndsAt: t.endsAt, IdleSeconds: int64(t.idle / time.Second)}
	t.details["endsAt"] = t.endsAt.Format(time.RFC3339)
	details := t.details
	t.mu.Unlock()
	t.recordShell(audit.ShellOpened, audit.Success, "", details)

	if t.send(t.wire, opened) != nil {
		t.end(over(endClosed, ""))
	}
	var output sync.WaitGroup
	output.Add(2)
	t.spawnOr(func() { defer output.Done(); t.show(shell.Output) }, output.Done)
	t.spawnOr(func() { defer output.Done(); t.show(shell.Errors) }, output.Done)
	t.spawn(func() { t.write(shell) })
	t.spawn(func() { t.wait(shell, &output) })
	t.spawn(func() { t.askServer(shell) })
	t.spawn(t.askPage)
	t.spawn(t.check)

	clock := time.NewTicker(limits.clock)
	defer clock.Stop()
	for t.ctx.Err() == nil {
		select {
		case <-t.ctx.Done():
		case <-clock.C:
			t.look()
		}
	}

	t.end(stopping()) // where nobody has said so yet: no worker begins any more
	shell.Close()
	// A page that does not read holds the worker that writes to it: then the
	// connection is cut.
	hush := time.AfterFunc(limits.parting, t.hush)
	defer hush.Stop()
	done := make(chan struct{})
	go func() { t.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limits.parting + limits.parting/3):
		// Only the server can hold one longer (sshlogin.Terminal.Close). It holds
		// neither the end of the terminal nor its place: what is left behind there
		// changes nothing any more.
		s.opts.Log.Info("the server of a terminal that ended keeps a part of its connection in meshi's memory until meshi restarts",
			"host", t.ns+"/"+t.name, "id", t.id)
	}
}

// spawnOr is spawn, and runs instead where the terminal has ended.
func (t *terminal) spawnOr(fn, instead func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ended == nil {
		t.workers.Go(fn)
		return
	}
	instead()
}

// setEnd sets the end to maxDuration from now, or to the session's where that is
// sooner; the caller holds mu.
func (t *terminal) setEnd(now time.Time) {
	t.endsAt, t.capped = now.Add(t.maxDuration), false
	if end := t.ps.EndsAt(); end.Before(t.endsAt) {
		t.endsAt, t.capped = end, true
	}
	t.endsAt = t.endsAt.UTC().Truncate(time.Second)
}

// look ends the terminal at one of its limits of time.
func (t *terminal) look() {
	now := t.s.now()
	t.mu.Lock()
	idle, late, capped := now.Sub(t.active) >= t.idle, !now.Before(t.endsAt), t.capped
	t.mu.Unlock()
	switch {
	case late && capped:
		t.end(over(endSessionEnded, "Your session ended. Sign in again."))
	case late:
		t.end(over(endTimeLimit, "The time limit of "+inWords(t.maxDuration)+" is over."))
	case idle:
		t.end(over(endIdle, "No key for "+inWords(t.idle)+"."))
	}
}

// read takes the messages of the page until the connection ends, and nothing from
// them once the terminal has ended.
func (t *terminal) read() {
	for {
		kind, data, err := t.ws.Read(t.wire)
		if err != nil {
			t.end(over(endClosed, ""))
			return
		}
		if t.ctx.Err() != nil {
			continue
		}
		if kind == websocket.MessageBinary {
			t.takeTyped(data)
			continue
		}
		t.take(data)
	}
}

// broke ends a terminal whose page does not keep to the messages.
func (t *terminal) broke() {
	const message = "The page sent something that meshi does not know. Reload it."
	t.mu.Lock()
	open := !t.opened.IsZero()
	t.mu.Unlock()
	if open {
		t.end(over(endClosed, message))
		return
	}
	t.end(notOpened(problemMessage, message))
}

// take takes a text message.
func (t *terminal) take(data []byte) {
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &kind) != nil {
		t.broke()
		return
	}
	if kind.Type == "open" {
		var in terminalOpen
		if t.asked || strictUnmarshal(data, &in) != nil || !validSize(in.Cols, in.Rows) {
			t.broke()
			return
		}
		t.asked = true
		t.first <- &in
		return
	}
	var in pageMessage
	if strictUnmarshal(data, &in) != nil {
		t.broke()
		return
	}
	switch in.Type {
	case "resize":
		if !validSize(in.Cols, in.Rows) {
			t.broke()
			return
		}
		t.mu.Lock()
		t.cols, t.rows = in.Cols, in.Rows
		t.mu.Unlock()
		wake(t.input)
	case "shown":
		if in.Bytes < 0 || in.Bytes > t.undrawn.Load() {
			t.broke()
			return
		}
		t.undrawn.Add(-in.Bytes)
		wake(t.drawn)
	case "active":
		t.mu.Lock()
		t.active = t.s.now()
		t.mu.Unlock()
		wake(t.touched)
	case "extend":
		t.extend(in.Ticket)
	case "ping":
		t.pong()
	default:
		t.broke()
	}
}

func validSize(cols, rows int) bool {
	return cols > 0 && cols <= maxTerminalSide && rows > 0 && rows <= maxTerminalSide
}

// wake wakes who waits on c, now or when they come to it.
func wake(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// takeTyped takes what was typed or pasted. Before the shell is there nothing is
// typed; the page knows when.
func (t *terminal) takeTyped(data []byte) {
	t.mu.Lock()
	opened, full := !t.opened.IsZero(), len(t.typed)+len(data) > maxTyped
	if opened && !full {
		t.typed = append(t.typed, data...)
	}
	t.mu.Unlock()
	switch {
	case !opened:
	case full:
		t.end(over(endClosed, "The page sent more at once than meshi takes, and the server did not take it."))
	default:
		wake(t.input)
	}
}

// write writes what is typed to the server, and tells it the size.
func (t *terminal) write(shell *sshlogin.Terminal) {
	unsaid := 0
	for {
		select {
		case <-t.input:
		case <-t.ctx.Done():
			return
		}
		for {
			t.mu.Lock()
			piece := t.typed[:min(len(t.typed), typedStep)]
			cols, rows := t.cols, t.rows
			t.cols, t.rows = 0, 0
			t.mu.Unlock()
			if cols > 0 && shell.Resize(cols, rows) != nil {
				return
			}
			if len(piece) == 0 {
				break
			}
			n, err := shell.Input.Write(piece)
			t.sent.Add(int64(n))
			t.mu.Lock()
			if t.typed = t.typed[n:]; len(t.typed) == 0 {
				t.typed = nil
			}
			t.mu.Unlock()
			if err != nil {
				// the one who waits for the shell says why
				return
			}
			if unsaid += n; unsaid >= typedStep {
				if t.send(t.talk, terminalTyped{Type: "typed", Bytes: unsaid}) != nil {
					return
				}
				unsaid = 0
			}
		}
	}
}

// show sends what the shell shows to the page, as fast as the page draws it.
func (t *terminal) show(from interface{ Read([]byte) (int, error) }) {
	buf := make([]byte, terminalPiece)
	for {
		n, err := from.Read(buf)
		if n > 0 && !t.showPiece(buf[:n]) {
			return
		}
		if err != nil {
			return
		}
	}
}

func (t *terminal) showPiece(piece []byte) bool {
	t.out.Lock()
	defer t.out.Unlock()
	for t.undrawn.Load()+int64(len(piece)) > maxUndrawn {
		select {
		case <-t.drawn:
		case <-t.ctx.Done():
			return false
		}
	}
	t.undrawn.Add(int64(len(piece)))
	if t.ws.Write(t.talk, websocket.MessageBinary, piece) != nil {
		return false
	}
	t.shown.Add(int64(len(piece)))
	return true
}

// wait waits for the shell's end, and then for the last of what it showed.
func (t *terminal) wait(shell *sshlogin.Terminal, output *sync.WaitGroup) {
	exited := shell.Wait()
	done := make(chan struct{})
	t.spawn(func() { output.Wait(); close(done) })
	late := time.NewTimer(t.s.terminalLimits.drain)
	defer late.Stop()
	select {
	case <-done:
	case <-late.C:
	case <-t.ctx.Done():
	}
	if !exited {
		t.end(over(endServerGone, "The server does not answer any more."))
		return
	}
	t.end(over(endExited, "The shell ended."))
}

// askServer asks the server for signs of life.
func (t *terminal) askServer(shell *sshlogin.Terminal) {
	tick := time.NewTicker(t.s.terminalLimits.alive)
	defer tick.Stop()
	var answer chan error
	misses := 0
	for {
		select {
		case <-t.ctx.Done():
			return
		case err := <-answer:
			if err != nil {
				// the connection ended, and the one who waits for the shell says so
				return
			}
			answer, misses = nil, 0
		case <-tick.C:
			switch {
			case answer == nil:
				c := make(chan error, 1)
				answer = c
				t.spawn(func() { c <- shell.Alive() })
			case shell.Full():
				misses = 0 // no answer can come before the page draws more
			default:
				if misses++; misses == terminalMisses {
					t.end(over(endServerGone, "The server does not answer any more."))
					return
				}
			}
		}
	}
}

// askPage asks the page for signs of life; they also keep a proxy between it and
// meshi from cutting a connection on which nothing goes.
func (t *terminal) askPage() {
	every := t.s.terminalLimits.alive
	tick := time.NewTicker(every)
	defer tick.Stop()
	for misses := 0; misses < terminalMisses; {
		select {
		case <-t.ctx.Done():
			return
		case <-tick.C:
		}
		ctx, cancel := context.WithTimeout(t.talk, every)
		err := t.ws.Ping(ctx)
		cancel()
		if misses++; err == nil {
			misses = 0
		}
	}
	t.end(over(endClosed, ""))
}

// check looks again and again whether the terminal may go on: every few seconds in
// the cache, and once a minute past it, since a replica that lost its way to the
// API server would never learn of a change. It also notes that the session is in
// use: when the person pressed a key, and all the time where a terminal may be
// idle for longer than its session.
func (t *terminal) check() {
	look := time.NewTicker(t.s.terminalLimits.look)
	defer look.Stop()
	live := time.NewTicker(t.s.terminalLimits.live)
	defer live.Stop()
	keep := t.idle > t.ps.IdleTimeout()
	t.touch() // opening it was a person's doing
	for failures := 0; ; {
		past := false
		select {
		case <-t.ctx.Done():
			return
		case <-t.touched:
			t.touch()
			continue
		case <-look.C:
		case <-live.C:
			past = true
		}
		e, err := t.allowed(past)
		switch {
		case t.ctx.Err() != nil:
			return
		case e != nil:
			t.end(e)
			return
		case err == nil && past:
			failures = 0
		case past:
			if failures++; failures == terminalFailures {
				t.end(t.uncertain("a session", err))
				return
			}
		}
		if e := t.hostChanged(); e != nil {
			t.end(e)
			return
		}
		if err == nil && keep {
			t.touch()
		}
	}
}

// touch notes that the session is in use. That it could not is for the log: a
// session that nobody noted ends sooner, and its terminals with it.
func (t *terminal) touch() {
	ctx, cancel := context.WithTimeout(t.ctx, t.s.terminalLimits.write)
	defer cancel()
	if err := t.ps.Touch(ctx); err != nil && t.ctx.Err() == nil {
		if ok, skipped := t.s.unavailableLog.Allow(t.s.now()); ok {
			t.s.opts.Log.Error(err, "cannot note that a session is in use", "id", t.id, "skipped", skipped)
		}
	}
}

// hostChanged says why a terminal on the host cannot go on as it was opened: an
// operation in steps has the server now, or the host is not the one, or has not the
// login, that the person looked at. A host that cannot be read ends nothing: the
// check of the session does, before long.
func (t *terminal) hostChanged() *terminalEnd {
	ctx, cancel := context.WithTimeout(t.ctx, t.s.terminalLimits.read)
	defer cancel()
	h, acct, err := t.s.hostNow(ctx, t.ns, t.name, false)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return over(endHostChanged, "This host was deleted from meshi.")
		}
		return nil
	}
	now := sshlogin.ShellOf(h, acct)
	switch {
	case v1alpha1.StepsActive(h):
		op := h.Status.LastOperation
		return over(endHostChanged, operationWords(op.Action)+" began on this server, asked for by "+v1alpha1.PersonText(op.RequestedBy)+".")
	case h.Spec.Archive != nil:
		return over(endHostChanged, "This host was archived.")
	case now.Whose != t.login.Whose && t.login.Whose == sshlogin.WhoseRescue:
		return over(endHostChanged, "This server left the rescue system.")
	case h.Status.Addresses.IPv4 != t.address || now.Address != t.login.Address:
		return over(endHostChanged, "This host has another address now.")
	case now.HostKey == "":
		return over(endHostChanged, "meshi was told to forget the host key of this server.")
	case now != t.login:
		return over(endHostChanged, "The login of this host changed.")
	}
	return nil
}

// extend moves the end to maxDuration from now, for a new proof of the second
// factor. A refusal ends nothing.
func (t *terminal) extend(ticket string) {
	t.mu.Lock()
	busy := t.opened.IsZero() || t.extending
	if !busy {
		t.extending = true
	}
	t.mu.Unlock()
	if busy {
		return
	}
	t.spawn(func() {
		answer := t.newEnd(ticket)
		t.mu.Lock()
		t.extending = false
		t.mu.Unlock()
		_ = t.send(t.talk, answer)
	})
}

// pong answers a sign of life that the page asks for. A browser shows its page
// nothing of the WebSocket's own ones (askPage), so without this a page would take
// a connection that broke without a word for a shell that says nothing. It counts
// as no use of the terminal. While one answer waits for the page to read, one more
// goes for all that are asked for meanwhile.
func (t *terminal) pong() {
	t.mu.Lock()
	first := !t.opened.IsZero() && t.pings == 0
	if !t.opened.IsZero() {
		t.pings = min(t.pings+1, 2)
	}
	t.mu.Unlock()
	if !first {
		return
	}
	t.spawn(func() {
		for left := 1; left > 0; {
			_ = t.send(t.talk, terminalPong{Type: "pong"})
			t.mu.Lock()
			t.pings--
			left = t.pings
			t.mu.Unlock()
		}
	})
}

// newEnd is the answer to extend.
func (t *terminal) newEnd(ticket string) any {
	ctx, cancel := context.WithTimeout(t.ctx, t.s.terminalLimits.read)
	defer cancel()
	if _, err := t.ps.CheckFactor(ctx, ticket); err != nil {
		e := t.factorRefused(err)
		return terminalNotExtended{Type: "not-extended", Factor: e.Factor, Message: e.Message}
	}
	now := t.s.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.setEnd(now)
	return terminalOpened{Type: "opened", ID: t.id, EndsAt: t.endsAt, IdleSeconds: int64(t.idle / time.Second)}
}
