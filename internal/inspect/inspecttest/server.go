// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package inspecttest serves recorded outputs of the inspection script
// over SSH, for tests and the dev server: Server is an in-process SSH
// server that lets one key in and answers every command with the
// recording it was given.
package inspecttest

import (
	"crypto/ed25519"
	"crypto/rand"
	_ "embed" // the recordings
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Recorded outputs of the inspection script (internal/inspect.Script).
var (
	// AMDRyzenNVMe: AMD Ryzen 5 3600 (6 cores, 12 threads), 64 GiB, two
	// 512 GB NVMe SSDs, one NIC; Debian 12.
	//
	//go:embed recordings/amd-ryzen-nvme.txt
	AMDRyzenNVMe string
	// IntelSATAHDD: Intel Xeon E3-1275 v6 (4 cores, 8 threads), 64 GiB
	// (MemTotal: no lsmem), a 480 GB SATA SSD and a 4 TB HDD, two NICs;
	// an old Ubuntu without lscpu -J.
	//
	//go:embed recordings/intel-sata-hdd.txt
	IntelSATAHDD string
	// AmpereArm64: Ampere Altra Q80-30 (80 cores), 128 GiB, two 960 GB
	// NVMe SSDs, two NICs; Ubuntu 24.04 on arm64.
	//
	//go:embed recordings/ampere-arm64.txt
	AmpereArm64 string
)

// Server is an SSH server on 127.0.0.1 that lets ClientSigner's key in
// and answers every exec request with its output.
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
	hostKey    string
	output     string
	exitStatus uint32
	commands   []string
	stdins     []string
	wg         sync.WaitGroup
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
		Host: host, Addr: ln.Addr().String(), ln: ln, output: output,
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
	cfg := s.config(signer)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg, s.hostSigner, s.hostKey = cfg, signer, ssh.FingerprintSHA256(signer.PublicKey())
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
	cfg := s.config(hostSigner)
	cfg.AddHostKey(certSigner)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	return nil
}

// config is the server's configuration with a host key: it lets
// ClientSigner's key in.
func (s *Server) config(hostKey ssh.Signer) *ssh.ServerConfig {
	allowed := s.ClientSigner.PublicKey().Marshal()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) == string(allowed) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unknown key")
		},
	}
	cfg.AddHostKey(hostKey)
	return cfg
}

// HostKeyFingerprint is the SHA256 fingerprint of the server's host key.
func (s *Server) HostKeyFingerprint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostKey
}

// SetOutput changes what the server answers and the exit status it
// reports.
func (s *Server) SetOutput(output string, exitStatus uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.output, s.exitStatus = output, exitStatus
}

// Commands returns the commands of the exec requests served.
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
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, chReqs)
	}
}

func (s *Server) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer ch.Close()
	for req := range reqs {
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
		_ = req.Reply(true, nil)
		stdin, _ := io.ReadAll(ch)
		s.mu.Lock()
		s.commands = append(s.commands, exec.Command)
		s.stdins = append(s.stdins, string(stdin))
		output, status := s.output, s.exitStatus
		s.mu.Unlock()
		_, _ = io.WriteString(ch, output)
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}
