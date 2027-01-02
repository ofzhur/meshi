// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strings"

	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
	"golang.org/x/crypto/ssh"
)

// What a server runs (Robot.Booted, Cloud.Booted).
const (
	BootedOff    = "off"
	BootedDisks  = "disks"
	BootedRescue = "rescue"
	// Booting is a server with a Machine that answers nothing yet.
	Booting = "booting"
)

// Machine plays a server of the fakes (SetMachine): its power, its resets and
// its rescue system. An installtest.Machine is one that a test can log in to
// over SSH; hack/qemurobot has one that runs a virtual machine. The fakes call
// it while they answer a request.
type Machine interface {
	// System is what it runs, one of installtest's words.
	System() string
	Power() provider.PowerState
	PowerOn()
	PowerOff()
	Reset()
	// Arm arms the rescue system for the next boot, with these lines of
	// authorized_keys, and returns the host keys that it will show.
	Arm(keys []string) ([]ssh.PublicKey, error)
	Armed() bool
	Disarm()
	HostKeys(system string) []ssh.PublicKey
}

// Buttoned is a Machine whose system hears the power button: a short press of it
// (Robot's reset "power") while the machine is on is a request to shut down, and
// the system takes its time, or no notice. A Machine without is off at once.
type Buttoned interface {
	PressButton()
}

// boots is what a server runs and whether its rescue system is armed for
// the next boot. Without a Machine the fakes keep it themselves; with one
// (SetMachine), which a test can log in to over SSH, the Machine says what
// it is, and the fakes pass on what their API is asked for.
type boots struct {
	machine Machine
	// rescue says that the last boot started the rescue system.
	rescue bool
	// ignores says that the system that runs takes no notice of the power
	// button (IgnoreButton).
	ignores bool
}

// booted is what a server runs; on says whether it is switched on.
func (b *boots) booted(on bool) string {
	if b.machine == nil {
		switch {
		case !on:
			return BootedOff
		case b.rescue:
			return BootedRescue
		}
		return BootedDisks
	}
	switch s := b.machine.System(); s {
	case installtest.SystemOff:
		return BootedOff
	case installtest.SystemBooting:
		return Booting
	case installtest.SystemRescue, installtest.SystemImage:
		return BootedRescue
	}
	return BootedDisks
}

// boot boots a server: its rescue system where it is armed, which is for
// one boot, else its disks.
func (b *boots) boot(armed *bool) {
	b.rescue, *armed = *armed, false
}

// HostKeyReport is how Robot reports the host keys of a rescue system it
// arms, for a server with a Machine. The zero value is as Robot does it:
// their types, sizes and MD5 fingerprints.
type HostKeyReport struct {
	// SHA256 reports SHA256 fingerprints.
	SHA256 bool
	// Unreadable reports fingerprints in a form nobody reads.
	Unreadable bool
	// OtherKeys reports fingerprints of keys the rescue system does not
	// have: whoever answers at the server's address is not it.
	OtherKeys bool
}

// robotHostKey is a host key as Robot reports it.
type robotHostKey struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
	Size        int    `json:"size"`
}

// of reports keys, the last first, as Robot's order is not the server's.
func (r HostKeyReport) of(keys []ssh.PublicKey) ([]robotHostKey, error) {
	out := []robotHostKey{}
	for i := len(keys) - 1; i >= 0; i-- {
		key := keys[i]
		hk := robotHostKey{Type: strings.ToUpper(strings.TrimPrefix(key.Type(), "ssh-")), Size: 256}
		if strings.HasPrefix(key.Type(), "ecdsa-") {
			hk.Type = "ECDSA"
		}
		if r.OtherKeys {
			pub, _, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return nil, err
			}
			if key, err = ssh.NewPublicKey(pub); err != nil {
				return nil, err
			}
		}
		hk.Fingerprint = ssh.FingerprintLegacyMD5(key)
		switch {
		case r.Unreadable:
			hk.Fingerprint = fmt.Sprintf("key-%d", i+1)
		case r.SHA256:
			hk.Fingerprint = ssh.FingerprintSHA256(key)
		}
		out = append(out, hk)
	}
	return out, nil
}

// SetMachine gives a server a Machine, which plays it from then on: the
// server's resets, its power and the arming of its rescue system go to
// the Machine, and what the API says of them comes from it, as do the
// host keys of the rescue system. The fake calls the Machine while it
// answers a request: the Machine's Effect must not call the fake.
func (r *Robot) SetMachine(number int, m Machine) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[number]
	if !ok {
		return fmt.Errorf("fake robot: no server %d", number)
	}
	s.boots = boots{machine: m}
	return nil
}

// Booted is what a server runs: BootedOff, BootedDisks or BootedRescue;
// Booting for a Machine on its way. "" for a server that is not there.
func (r *Robot) Booted(number int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[number]
	if !ok {
		return ""
	}
	return s.boots.booted(s.on())
}

// IgnoreButton says whether the system of a server ignores a short press of its
// power button from now on, as one does without a service that listens to it:
// the ISP takes the press, and the server runs on. A server that is off starts
// all the same. SetMachine takes it back.
func (r *Robot) IgnoreButton(number int, ignores bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[number]
	if !ok {
		return fmt.Errorf("fake robot: no server %d", number)
	}
	s.boots.ignores = ignores
	return nil
}

// ReportHostKeys says how Robot reports the host keys of the rescue
// systems it arms from now on.
func (r *Robot) ReportHostKeys(report HostKeyReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hostKeys = report
}

// Keys returns the names of the SSH keys registered at the account, by
// MD5 fingerprint.
func (r *Robot) Keys() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.keys))
	for _, k := range r.keys {
		out[k.Fingerprint] = k.Name
	}
	return out
}

// on says whether the server is switched on.
func (s *robotServer) on() bool {
	if m := s.boots.machine; m != nil {
		return m.Power() == provider.PowerOn
	}
	return s.Power == "running"
}

// armed says whether the rescue system is armed for the next boot.
func (s *robotServer) armed() bool {
	if m := s.boots.machine; m != nil {
		return m.Armed()
	}
	return s.rescue.active
}

// operatingStatus is the server's power as Robot writes it.
func (s *robotServer) operatingStatus() string {
	if s.on() {
		return "running"
	}
	return "shut off"
}

// told is what Robot tells of it.
func (s *robotServer) told() string {
	if s.NoStatus {
		return "not supported"
	}
	return s.operatingStatus()
}

// setPower switches the server on, which boots it, or off.
func (s *robotServer) setPower(on bool) {
	was := s.on()
	m := s.boots.machine
	switch {
	case m != nil && on:
		m.PowerOn()
	case m != nil:
		m.PowerOff()
	case on && !was:
		s.boots.boot(&s.rescue.active)
	}
	s.Power = map[bool]string{true: "running", false: "shut off"}[on]
}

// press presses the power button for a moment: a server that is off starts, and
// the system of one that is on shuts it down, unless it ignores the button.
func (s *robotServer) press() {
	button, own := s.boots.machine.(Buttoned)
	switch {
	case !s.on():
		s.setPower(true)
	case s.boots.ignores:
	case own:
		button.PressButton()
	default:
		s.setPower(false)
	}
}

// restart resets a server that is on; one that is off stays off, as
// Robot's sw and hw resets leave it.
func (s *robotServer) restart() {
	switch {
	case !s.on():
	case s.boots.machine != nil:
		s.boots.machine.Reset()
	default:
		s.boots.boot(&s.rescue.active)
	}
}

// arm arms the rescue system with registered keys.
func (r *Robot) arm(s *robotServer, fingerprints []string) error {
	s.rescue = robotRescue{active: true, keys: fingerprints, hostKeys: []robotHostKey{
		{Fingerprint: fmt.Sprintf("SHA256:fake%d", s.Number), Type: "ED25519", Size: 256},
	}}
	if s.boots.machine == nil {
		return nil
	}
	lines := make([]string, 0, len(fingerprints))
	for _, fp := range fingerprints {
		lines = append(lines, r.keyByFingerprint(fp).Data)
	}
	if _, err := s.boots.machine.Arm(lines); err != nil {
		return err
	}
	// (the Machine's Effect may have armed it once more, which makes new keys)
	var err error
	s.rescue.hostKeys, err = r.hostKeys.of(s.boots.machine.HostKeys(installtest.SystemRescue))
	return err
}

// disarm disarms the rescue system.
func (s *robotServer) disarm() {
	s.rescue = robotRescue{}
	if m := s.boots.machine; m != nil {
		m.Disarm()
	}
}

// SetMachine gives a server a Machine, as Robot.SetMachine does.
func (c *Cloud) SetMachine(id int64, m Machine) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.servers[id]; !ok {
		return fmt.Errorf("fake cloud: no server %d", id)
	}
	c.boots[id] = &boots{machine: m}
	return nil
}

// IgnoreButton says whether the system of a server ignores the action shutdown
// from now on, as Robot.IgnoreButton says it.
func (c *Cloud) IgnoreButton(id int64, ignores bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.servers[id]
	if !ok {
		return fmt.Errorf("fake cloud: no server %d", id)
	}
	c.bootsOf(s).ignores = ignores
	return nil
}

// Booted is what a server runs, as Robot.Booted says it.
func (c *Cloud) Booted(id int64) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep()
	s, ok := c.servers[id]
	if !ok {
		return ""
	}
	c.settle(s)
	return c.bootsOf(s).booted(s.Status != "off")
}

// RescuePasswords returns the root passwords the API gave out for rescue
// systems, oldest first: Hetzner Cloud makes one even for a rescue system
// armed with keys. A test looks for them where none may be.
func (c *Cloud) RescuePasswords() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.passwords...)
}

// Keys returns the names of the project's SSH keys, by MD5 fingerprint.
func (c *Cloud) Keys() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]string, len(c.keys))
	for _, k := range c.keys {
		out[k.Fingerprint] = k.Name
	}
	return out
}

// PublicKeys returns the project's SSH keys.
func (c *Cloud) PublicKeys() []ssh.PublicKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []ssh.PublicKey
	for _, k := range c.keys {
		if key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.PublicKey)); err == nil {
			out = append(out, key)
		}
	}
	return out
}

// bootsOf is what the project keeps of a server's boots.
func (c *Cloud) bootsOf(s *CloudServer) *boots {
	b := c.boots[s.ID]
	if b == nil {
		b = &boots{}
		c.boots[s.ID] = b
	}
	return b
}

// settle takes a server's power and arm from its Machine, unless an
// action that changes the power runs.
func (c *Cloud) settle(s *CloudServer) {
	m := c.bootsOf(s).machine
	if m == nil {
		return
	}
	s.RescueEnabled = m.Armed()
	if s.Status == "running" || s.Status == "off" {
		s.Status = map[bool]string{true: "running", false: "off"}[m.Power() == provider.PowerOn]
	}
}

// setPower switches a server on, which boots it unless it was on, or
// off.
func (c *Cloud) setPower(s *CloudServer, on, was bool) {
	b := c.bootsOf(s)
	switch {
	case b.machine != nil && on:
		b.machine.PowerOn()
	case b.machine != nil:
		b.machine.PowerOff()
	case on && !was:
		b.boot(&s.RescueEnabled)
	}
	s.Status = map[bool]string{true: "running", false: "off"}[on]
}

// restart resets a server; one that is off is switched on.
func (c *Cloud) restart(s *CloudServer) {
	b := c.bootsOf(s)
	if b.machine != nil {
		b.machine.Reset()
	} else {
		b.boot(&s.RescueEnabled)
	}
	s.Status = "running"
}

// setRescue arms a server's rescue system with keys of the project, or
// disarms it.
func (c *Cloud) setRescue(s *CloudServer, on bool, keys []int64) {
	s.RescueEnabled = on
	m := c.bootsOf(s).machine
	switch {
	case m == nil:
	case !on:
		m.Disarm()
	default:
		var lines []string
		for _, k := range c.keys {
			for _, id := range keys {
				if k.ID == id {
					lines = append(lines, k.PublicKey)
				}
			}
		}
		// the project's keys were read when they were registered
		_, _ = m.Arm(lines)
	}
}
