// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package inspecttest serves recorded outputs of the inspection script
// over SSH, for tests and the dev server: Server is an in-process SSH
// server that lets one key in, and a password when it is given one (by
// password login and by keyboard-interactive), and answers every command
// with the recording it was given, but for a look at its disks, which has
// recordings of its own (disks.go), and the question how old its system is
// (age.go). SetShell has it give terminals too (shell.go), and SetHostile do what
// no SSH server does (hostile.go).
package inspecttest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	_ "embed" // the recordings
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Recorded outputs of the inspection script (internal/inspect.Script),
// run by an inspection (sh -s), logged in as root.
var (
	// AMDRyzenNVMe: AMD Ryzen 5 3600 (6 cores, 12 threads), 64 GiB, two
	// 512 GB NVMe SSDs, one NIC; Debian 12, BIOS boot, the system's DMI
	// fields left as placeholders.
	//
	//go:embed recordings/amd-ryzen-nvme.txt
	AMDRyzenNVMe string
	// IntelSATAHDD: Intel Xeon E3-1275 v6 (4 cores, 8 threads), 64 GiB
	// (MemTotal: no lsmem), a 480 GB SATA SSD and a 4 TB HDD, two NICs;
	// an old Ubuntu without lscpu -J, BIOS boot.
	//
	//go:embed recordings/intel-sata-hdd.txt
	IntelSATAHDD string
	// AmpereArm64: Ampere Altra Q80-30 (80 cores), 128 GiB, two 960 GB
	// NVMe SSDs, two NICs; Ubuntu 24.04 on arm64, UEFI boot.
	//
	//go:embed recordings/ampere-arm64.txt
	AmpereArm64 string
)

// Recorded outputs of the script's acquisition mode (sh -s -- acquire):
// an inspection's sections, then the BMC and the disks' health.
var (
	// AcquireAMDRyzenNVMe: AMDRyzenNVMe's server as root: an IPMI
	// controller with its own MAC and IPv4 address, both NVMe SSDs ok.
	//
	//go:embed recordings/amd-ryzen-nvme-acquire.txt
	AcquireAMDRyzenNVMe string
	// AcquireFailingDisks: Intel Core i7-6700 (4 cores, 8 threads), 64
	// GiB, as root: an NVMe SSD with a critical warning (reliability), a
	// SATA SSD that smartctl finds FAILED, a SATA HDD in standby; no
	// IPMI controller; UEFI boot.
	//
	//go:embed recordings/failing-disks-acquire.txt
	AcquireFailingDisks string
	// AcquireCloudVM: a Hetzner Cloud server with 2 vCPUs and 4 GiB, as
	// root: no answer from lsmem (MemTotal, about 93% of 4 GiB), no
	// IPMI controller, no smartctl.
	//
	//go:embed recordings/cloud-vm-acquire.txt
	AcquireCloudVM string
	// AcquireUtilLinux223: Intel Xeon E3-1270 v3 (4 cores, 8 threads),
	// 32 GiB, two SATA HDDs, as root on CentOS 7 (util-linux 2.23: no
	// lscpu -J, no lsmem, no lsblk -J, so no disks are read); an IPMI
	// controller without an IPv4 address.
	//
	//go:embed recordings/util-linux-2.23-acquire.txt
	AcquireUtilLinux223 string
	// AcquireNonRoot: IntelSATAHDD's server logged in as an unprivileged
	// user: no DMI serials or UUID, the BMC and health sections skipped.
	//
	//go:embed recordings/non-root-acquire.txt
	AcquireNonRoot string
)

// The login methods a Server offers (RFC 4252, RFC 4256).
const (
	MethodPublicKey           = "publickey"
	MethodPassword            = "password"
	MethodKeyboardInteractive = "keyboard-interactive"
)

// Attempt is a login attempt a Server saw: its method, and whether it
// let the client in.
type Attempt struct {
	Method   string
	Accepted bool
}

// Server is an SSH server on 127.0.0.1 that lets ClientSigner's key in,
// and its password when it has one (SetPassword), and answers every exec
// request with its output, or, for a look at its disks, a recorded look
// (SetDisks).
type Server struct {
	// Host and Port are where it listens; Addr is both.
	Host string
	Port int
	Addr string
	// ClientSigner is the key the server lets in.
	ClientSigner ssh.Signer
	// ClientKeyPEM is ClientSigner's private key in OpenSSH's PEM form,
	// as an inspection Secret holds it under ssh-privatekey.
	ClientKeyPEM []byte

	ln         net.Listener
	mu         sync.Mutex
	cfg        *ssh.ServerConfig
	hostSigner ssh.Signer
	certSigner ssh.Signer
	hostKey    string
	// keys are the keys the server lets in besides ClientSigner's
	// (Authorize), in their wire form.
	keys     [][]byte
	password string
	// user is the only one the server lets in; "": every one.
	user string
	// secondFactor is a second keyboard-interactive prompt after the
	// password, which no answer satisfies; "": none.
	secondFactor string
	// methods are the login methods offered; nil: every one the server
	// has a credential for.
	methods    []string
	attempts   []Attempt
	output     string
	stderr     string
	exitStatus uint32
	commands   []string
	stdins     []string
	wg         sync.WaitGroup

	// exitSignal, exitMessage: the exit-signal that ends every command
	// instead of its exit status; "": none.
	exitSignal, exitMessage string

	// disks is the recorded look the server answers with, look how it
	// treats one, looks the scripts of those it had.
	disks string
	look  Look
	looks []string

	// age is what the server answers when it is asked how old its system is (nil:
	// UsedForLong), ages how often it was, and log has the logins that it let in.
	age  *Age
	ages int
	log  SSHLog

	// shell is how the server treats who asks for a terminal, shells has those
	// that it started, and requests every request of a session but for a command.
	shell    *Shell
	shells   []ShellSeen
	requests []string

	// hostile is what the server does that no SSH server does.
	hostile Hostile
}

// Start starts a server that answers with output.
func Start(output string) (*Server, error) {
	_, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generating the client key: %w", err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientKey)
	if err != nil {
		return nil, fmt.Errorf("making the client signer: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(clientKey, "meshi inspection test key")
	if err != nil {
		return nil, fmt.Errorf("encoding the client key: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening: %w", err)
	}
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	s := &Server{
		ClientSigner: clientSigner, ClientKeyPEM: pem.EncodeToMemory(block),
		Host: host, Addr: ln.Addr().String(), ln: ln, output: output, disks: DisksOldSystem,
	}
	s.Port, _ = strconv.Atoi(port)
	if err := s.RotateHostKey(); err != nil {
		ln.Close()
		return nil, err
	}
	s.wg.Add(1)
	go s.serve()
	return s, nil
}

// RotateHostKey gives the server a new host key, as a reinstallation
// does; new connections see it.
func (s *Server) RotateHostKey() error {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generating a host key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return fmt.Errorf("making the host key signer: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostSigner, s.certSigner, s.hostKey = signer, nil, ssh.FingerprintSHA256(signer.PublicKey())
	s.cfg = s.config()
	return nil
}

// PresentCertificate makes the server offer, besides its host key, a
// certificate of that key signed by a CA of its own, as sshd does with
// HostCertificate; clients that prefer certificates get it. Every call
// issues a new certificate (another serial, another validity) of the
// same key, as a renewal does.
func (s *Server) PresentCertificate() error {
	_, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fmt.Errorf("generating a CA key: %w", err)
	}
	ca, err := ssh.NewSignerFromKey(caKey)
	if err != nil {
		return fmt.Errorf("making the CA signer: %w", err)
	}
	s.mu.Lock()
	hostSigner := s.hostSigner
	s.mu.Unlock()
	serial := make([]byte, 8)
	if _, err := rand.Read(serial); err != nil {
		return err
	}
	now := time.Now()
	cert := &ssh.Certificate{
		Key: hostSigner.PublicKey(), Serial: binary.BigEndian.Uint64(serial), CertType: ssh.HostCert,
		KeyId: "inspecttest", ValidPrincipals: []string{s.Host},
		ValidAfter: uint64(now.Add(-time.Minute).Unix()), ValidBefore: uint64(now.Add(time.Hour).Unix()),
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		return fmt.Errorf("signing the host certificate: %w", err)
	}
	certSigner, err := ssh.NewCertSigner(cert, hostSigner)
	if err != nil {
		return fmt.Errorf("making the host certificate signer: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.certSigner = certSigner
	s.cfg = s.config()
	return nil
}

// SetPassword makes the server let password in as well, by password
// login and by keyboard-interactive (one prompt, "Password: "); "" lets
// no password in. New connections see it.
func (s *Server) SetPassword(password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.password = password
	s.cfg = s.config()
}

// SetUser makes the server let only user in, whatever the login brings;
// "" lets every one in. New connections see it.
func (s *Server) SetUser(user string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.user = user
	s.cfg = s.config()
}

// Authorize lets key in as well as ClientSigner's: a key meshi made for
// an account, say. New connections see it.
func (s *Server) Authorize(key ssh.PublicKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, key.Marshal())
	s.cfg = s.config()
}

// SetMethods makes the server offer only these login methods
// (MethodPublicKey, MethodPassword, MethodKeyboardInteractive), of those
// it has a credential for; none: every one. New connections see it.
func (s *Server) SetMethods(methods ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.methods = append([]string(nil), methods...)
	if len(methods) == 0 {
		s.methods = nil
	}
	s.cfg = s.config()
}

// SetSecondFactor makes the server's keyboard-interactive login ask a
// second question after a right password, which no answer satisfies (a
// second factor meshi cannot give); "" asks none. New connections see
// it.
func (s *Server) SetSecondFactor(prompt string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.secondFactor = prompt
	s.cfg = s.config()
}

// Attempts returns the login attempts the server saw, in order.
func (s *Server) Attempts() []Attempt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Attempt(nil), s.attempts...)
}

// offers says whether the server offers a login method; s.mu is held.
func (s *Server) offers(method string) bool {
	return s.methods == nil || slices.Contains(s.methods, method)
}

// attempt records a login attempt.
func (s *Server) attempt(method string, accepted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts = append(s.attempts, Attempt{Method: method, Accepted: accepted})
}

// config is the server's configuration with its host keys and login
// methods: ClientSigner's key and those Authorize added, and the
// password when there is one, of the user when there is one; s.mu is held.
func (s *Server) config() *ssh.ServerConfig {
	allowed := append([][]byte{s.ClientSigner.PublicKey().Marshal()}, s.keys...)
	password, second := s.password, s.secondFactor
	user := s.user
	known := func(c ssh.ConnMetadata) bool { return user == "" || c.User() == user }
	refused := errors.New("refused")
	cfg := &ssh.ServerConfig{}
	if s.shell != nil {
		cfg.PreAuthConnCallback = s.shell.Login
	}
	if s.offers(MethodPublicKey) {
		cfg.PublicKeyCallback = func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			ok := known(c) && slices.ContainsFunc(allowed, func(k []byte) bool { return string(k) == string(key.Marshal()) })
			s.attempt(MethodPublicKey, ok)
			if !ok {
				return nil, refused
			}
			return &ssh.Permissions{}, nil
		}
	}
	if password != "" && s.offers(MethodPassword) {
		cfg.PasswordCallback = func(c ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
			ok := known(c) && subtle.ConstantTimeCompare(given, []byte(password)) == 1
			s.attempt(MethodPassword, ok)
			if !ok {
				return nil, refused
			}
			return &ssh.Permissions{}, nil
		}
	}
	if password != "" && s.offers(MethodKeyboardInteractive) {
		cfg.KeyboardInteractiveCallback = func(c ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			answers, err := challenge("", "", []string{"Password: "}, []bool{false})
			ok := err == nil && known(c) && len(answers) == 1 && subtle.ConstantTimeCompare([]byte(answers[0]), []byte(password)) == 1
			if ok && second != "" {
				// recorded first: the client may hang up at the question
				s.attempt(MethodKeyboardInteractive, false)
				_, _ = challenge("", "", []string{second}, []bool{true})
				return nil, refused
			}
			s.attempt(MethodKeyboardInteractive, ok)
			if !ok {
				return nil, refused
			}
			return &ssh.Permissions{}, nil
		}
	}
	if cfg.PublicKeyCallback == nil && cfg.PasswordCallback == nil && cfg.KeyboardInteractiveCallback == nil {
		// a server that lets nobody in
		cfg.PublicKeyCallback = func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, refused }
	}
	cfg.AddHostKey(s.hostSigner)
	if s.certSigner != nil {
		cfg.AddHostKey(s.certSigner)
	}
	return cfg
}

// HostKeyFingerprint is the SHA256 fingerprint of the server's host key.
func (s *Server) HostKeyFingerprint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostKey
}

// HostKeyLine is the server's host key as a line of known_hosts has it, without the
// address.
func (s *Server) HostKeyLine() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.hostSigner.PublicKey())))
}

// SetOutput changes what the server answers and the exit status it
// reports.
func (s *Server) SetOutput(output string, exitStatus uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.output, s.exitStatus = output, exitStatus
}

// SetStderr makes the server write text on the standard error of every
// command, before its output; "": nothing.
func (s *Server) SetStderr(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stderr = text
}

// SetExitSignal makes the server end every command with an exit-signal
// (RFC 4254, section 6.10) of that name and error message, instead of
// its exit status; "" reports the exit status again.
func (s *Server) SetExitSignal(signal, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exitSignal, s.exitMessage = signal, message
}

// Commands returns the commands of the exec requests served, without the
// looks at the disks (Looks) and the questions how old the system is (Ages).
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

// Stdins returns what the clients sent on the standard input of each
// command.
func (s *Server) Stdins() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.stdins...)
}

// Close stops the server.
func (s *Server) Close() error {
	err := s.ln.Close()
	s.wg.Wait()
	return err
}

func (s *Server) serve() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		cfg := s.cfg
		s.mu.Unlock()
		go s.handle(conn, cfg)
	}
}

func (s *Server) handle(conn net.Conn, cfg *ssh.ServerConfig) {
	defer conn.Close()
	sconn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sconn.Close()
	s.log.Meshi(time.Now())
	if !s.answersNothing() {
		go ssh.DiscardRequests(reqs)
	}
	sessions := 0
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		if sessions++; sessions > 1 && s.refusesLook() {
			_ = nc.Reject(ssh.Prohibited, "one session on a connection")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, chReqs, sconn)
	}
}

func (s *Server) session(ch ssh.Channel, reqs <-chan *ssh.Request, conn ssh.Conn) {
	defer ch.Close()
	hangUp := func() { conn.Close() }
	var seen ShellSeen
	for req := range reqs {
		if was, ended := s.terminal(ch, req, reqs, conn, &seen); ended {
			return
		} else if was {
			continue
		}
		if req.Type != "exec" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		var exec struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &exec); err != nil {
			_ = req.Reply(false, nil)
			continue
		}
		s.mu.Lock()
		hostile := s.hostile
		s.mu.Unlock()
		if hostile.Asked != nil {
			hostile.Asked(exec.Command, ch, conn)
		}
		_ = req.Reply(true, nil)
		stdin, _ := io.ReadAll(ch)
		if hostile.Started != nil {
			hostile.Started(exec.Command, ch, conn)
		}
		if exec.Command == LookCommand {
			s.answerLook(ch, reqs, string(stdin), hangUp)
			return
		}
		if exec.Command == AgeCommand {
			s.answerAge(ch)
			return
		}
		s.mu.Lock()
		s.commands = append(s.commands, exec.Command)
		s.stdins = append(s.stdins, string(stdin))
		output, stderr, status := s.output, s.stderr, s.exitStatus
		signal, message := s.exitSignal, s.exitMessage
		s.mu.Unlock()
		if stderr != "" {
			_, _ = io.WriteString(ch.Stderr(), stderr)
		}
		_, _ = io.WriteString(ch, output)
		if signal != "" {
			_, _ = ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
				Signal     string
				CoreDumped bool
				Error      string
				Lang       string
			}{signal, false, message, ""}))
			return
		}
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}
