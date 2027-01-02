// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
)

// hostKeys are the host keys of one armed rescue system: every arming makes
// new ones, as at the provider.
type hostKeys struct {
	public []ssh.PublicKey
	// files are sshd's: name and content.
	files []bootFile
}

func newHostKeys() (hostKeys, error) {
	var out hostKeys
	_, ed, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return out, err
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return out, err
	}
	for _, k := range []struct {
		name string
		key  crypto.Signer
	}{{"ed25519", ed}, {"ecdsa", ec}} {
		public, err := ssh.NewPublicKey(k.key.Public())
		if err != nil {
			return out, err
		}
		private, err := ssh.MarshalPrivateKey(k.key, "")
		if err != nil {
			return out, err
		}
		out.public = append(out.public, public)
		out.files = append(out.files, bootFile{"etc/ssh/ssh_host_" + k.name + "_key", 0o600, pem.EncodeToMemory(private)},
			bootFile{"etc/ssh/ssh_host_" + k.name + "_key.pub", 0o644, ssh.MarshalAuthorizedKey(public)})
	}
	return out, nil
}

// rescueInitrd writes the initrd of a start into the rescue system: what this
// server alone has, and then the system. The kernel unpacks one after the other.
func (m *machine) rescueInitrd() (string, error) {
	files := append([]bootFile{
		{"root/.ssh/authorized_keys", 0o600, []byte(strings.Join(m.allowed, "\n") + "\n")},
		{"etc/systemd/network/10-provider.network", 0o644, m.networkFile()},
		{"etc/resolv.conf", 0o644, m.resolvers()},
	}, m.own.files...)
	system, err := os.Open(m.c.Rescue.Initrd)
	if err != nil {
		return "", err
	}
	defer system.Close()
	name := m.file("initrd")
	out, err := os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	if _, err = io.Copy(out, io.MultiReader(bytes.NewReader(archive(files)), system)); err != nil {
		out.Close()
		return "", err
	}
	return name, out.Close()
}

func (m *machine) networkFile() []byte {
	n := m.c.Network
	return fmt.Appendf(nil, "[Match]\nMACAddress=%s\n\n[Network]\nAddress=%s/%d\nGateway=%s\n", m.s.MAC, m.s.IPv4, n.Bits, n.Gateway)
}

func (m *machine) resolvers() []byte {
	var out []byte
	for _, a := range m.c.Network.DNS {
		out = fmt.Appendf(out, "nameserver %s\n", a)
	}
	return out
}

// bootFile is a file of the rescue system.
type bootFile struct {
	name    string
	mode    uint32
	content []byte
}

// archive is a cpio archive ("newc", what the kernel unpacks) of files and of
// the directories they are in, which only root may enter: the system's own archive
// comes later, and sets the modes of those that it has as well.
func archive(files []bootFile) []byte {
	var out bytes.Buffer
	inode := 0
	entry := func(name string, mode uint32, content []byte) {
		inode++
		fmt.Fprintf(&out, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x", inode, mode, 0, 0, 1, 0, len(content), 0, 0, 0, 0, len(name)+1, 0)
		out.WriteString(name + "\x00")
		pad(&out, 4)
		out.Write(content)
		pad(&out, 4)
	}
	made := map[string]bool{}
	for _, f := range files {
		for i, c := range f.name {
			if dir := f.name[:i]; c == '/' && !made[dir] {
				made[dir] = true
				entry(dir, 0o040700, nil)
			}
		}
		entry(f.name, 0o100000|f.mode, f.content)
	}
	entry("TRAILER!!!", 0, nil)
	pad(&out, 512)
	return out.Bytes()
}

func pad(b *bytes.Buffer, to int) {
	for b.Len()%to != 0 {
		b.WriteByte(0)
	}
}
