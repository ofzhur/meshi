// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/pkg/install/installtest"

	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/osprofile/osprofiletest"
	"github.com/ofzhur/meshi/internal/playserver"
)

// The credentials of the two accounts. The script finds them in no log.
const (
	robotLogin    = "#ws+clustertest"
	robotPassword = "planted-Robot-Password-4711"
	cloudToken    = "planted-Cloud-Token-0815"
)

// world is what this program plays.
type world struct {
	options

	secrets *secrets
	robot   *fakehetzner.Robot
	cloud   *fakehetzner.Cloud
	storage *osprofiletest.Storage
	servers []*server

	mu sync.Mutex
	// authorities are the keys of the clusters' machine authorities, by their
	// certificates: a worker's machine configuration has no key.
	authorities map[string][]byte
	// planes are the control planes that run, by the address of their server.
	planes map[string]*controlPlane
	// changing says that a control plane starts or a node is registered.
	changing bool
	failed   error
}

// newWorld starts the servers, with an old system on each of them.
func newWorld(known *secrets, o options) (*world, error) {
	w := &world{options: o, secrets: known, storage: osprofiletest.New(), authorities: map[string][]byte{}, planes: map[string]*controlPlane{}}
	known.add("the password of the Robot account", robotPassword)
	known.add("the token of the Cloud project", cloudToken)
	var dedicated []fakehetzner.RobotServer
	for i := range 4 {
		dedicated = append(dedicated, fakehetzner.RobotServer{
			Number: 2345678 + i, Name: fmt.Sprintf("rack-%02d", i+1), Product: "AX41-NVMe", DC: "FSN1-DC14",
			IPv4: fmt.Sprintf("203.0.113.%d", 11+i), IPv6Net: fmt.Sprintf("2001:db8:20:%d::", i+1),
		})
	}
	var virtual []fakehetzner.CloudServer
	for i := range 3 {
		virtual = append(virtual, fakehetzner.CloudServer{
			ID: 42345678 + int64(i), Name: fmt.Sprintf("cloud-%02d", i+1), Type: "cpx31", Location: "nbg1", Image: "debian-12",
			IPv4: fmt.Sprintf("203.0.113.%d", 21+i), IPv6Net: fmt.Sprintf("2001:db8:21:%d::/64", i+1),
			Created: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC),
		})
	}
	w.robot = fakehetzner.NewRobot(robotLogin, robotPassword, dedicated, []fakehetzner.RobotProduct{})
	w.cloud = fakehetzner.NewCloud(cloudToken, virtual)
	for _, d := range dedicated {
		s, err := w.start("robot", d.Name, strconv.Itoa(d.Number), playserver.Server{Address: d.IPv4, Facts: inspecttest.AcquireAMDRyzenNVMe, Disks: inspecttest.DisksOldSystem})
		if err == nil {
			err = w.robot.SetMachine(d.Number, s.m)
		}
		if err != nil {
			return nil, errors.Join(err, w.close())
		}
	}
	for _, v := range virtual {
		s, err := w.start("cloud", v.Name, strconv.FormatInt(v.ID, 10), playserver.Server{Address: v.IPv4, Facts: inspecttest.AcquireCloudDisk, Rescue: inspecttest.AcquireCloudRescue, Disks: inspecttest.DisksOldSystem})
		if err == nil {
			err = w.cloud.SetMachine(v.ID, s.m)
		}
		if err != nil {
			return nil, errors.Join(err, w.close())
		}
	}
	return w, nil
}

// start starts one server.
func (w *world) start(account, name, id string, plays playserver.Server) (*server, error) {
	m, err := plays.Start()
	if err != nil {
		return nil, fmt.Errorf("the server %s: %w", name, err)
	}
	s := &server{account: account, name: name, id: id, address: plays.Address, m: m, iface: w.iface, open: map[int]net.Listener{}}
	w.servers = append(w.servers, s)
	m.Configure(func(o *installtest.Options) {
		o.Effect = func(effect string) {
			say("%s (%s): %s", name, id, effect)
			if effect == "install" {
				w.installed(s)
			}
		}
	})
	return s, nil
}

// installed has a server be a machine of the cluster whose configuration the
// installer writes: Talos on it has the cluster's certificate from its first
// start on.
func (w *world) installed(s *server) {
	c, err := s.installed()
	if err != nil {
		w.fail(fmt.Errorf("%s: %w", s.name, err))
		return
	}
	for name, value := range c.secrets {
		w.secrets.add(c.hostname+": "+name, value)
	}
	w.mu.Lock()
	if c.controlPlane {
		w.authorities[string(c.machineCA)] = c.machineKey
	}
	key := w.authorities[string(c.machineCA)]
	w.mu.Unlock()
	talos := &installtest.Talos{Machine: map[bool]string{true: "controlplane", false: "worker"}[c.controlPlane], Answer: installtest.TalosSilent}
	if key != nil {
		if talos.CA, err = tls.X509KeyPair(c.machineCA, key); err != nil {
			w.fail(fmt.Errorf("%s: the authority at machine.ca: %w", s.name, err))
			return
		}
		talos.Answer = installtest.TalosConfirmed
	}
	s.m.Configure(func(o *installtest.Options) { o.Talos = talos })
	s.mu.Lock()
	s.config, s.registered = c, false
	s.mu.Unlock()
	say("%s gets the machine configuration of %s for %s, with the provider ID %s", s.name, talos.Machine, c.hostname, c.providerID)
}

// fail ends the program with the first thing that went wrong.
func (w *world) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed == nil {
		w.failed = err
	}
}

// settle has the network and the clusters show what runs on the servers.
func (w *world) settle(ctx context.Context) error {
	for _, s := range w.servers {
		if err := s.settle(ctx); err != nil {
			return err
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.failed != nil {
		return w.failed
	}
	for _, s := range w.servers {
		if cp := w.planes[s.address]; cp != nil && !s.runsTalos() {
			cp.stop()
			delete(w.planes, s.address)
			say("the API of the cluster at %s is gone with its server %s", s.address, s.name)
		}
	}
	if w.kubernetes == "" || w.changing {
		return nil
	}
	for _, s := range w.servers {
		if s.runsTalos() && w.planes[s.address] == nil && s.configuration().controlPlane {
			w.changing = true
			go w.startPlane(ctx, s)
			return nil
		}
	}
	for _, s := range w.servers {
		if cp := w.planeOf(s); cp != nil {
			w.changing = true
			go w.register(ctx, cp, s)
			return nil
		}
	}
	return nil
}

// startPlane starts the API of a control plane's cluster.
func (w *world) startPlane(ctx context.Context, s *server) {
	cp, err := startControlPlane(ctx, w.kubernetes, s.configuration(), s.address)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changing = false
	switch {
	case err != nil && s.runsTalos():
		if w.failed == nil {
			w.failed = fmt.Errorf("the control plane on %s: %w", s.name, err)
		}
	case err == nil:
		// (settle stops it where the server went meanwhile)
		w.planes[s.address] = cp
		say("the API of the cluster at %s runs", s.address)
	}
}

// planeOf is the control plane that a server with Talos on it has to register
// at; nil where there is nothing to do. The caller holds the lock.
func (w *world) planeOf(s *server) *controlPlane {
	c := s.configuration()
	if c == nil || !s.runsTalos() || s.isRegistered() {
		return nil
	}
	for _, other := range w.servers {
		if cp := w.planes[other.address]; cp != nil && string(other.configuration().machineCA) == string(c.machineCA) {
			return cp
		}
	}
	return nil
}

// register has the node of a server join its cluster.
func (w *world) register(ctx context.Context, cp *controlPlane, s *server) {
	err := cp.register(ctx, s.configuration(), s.address)
	if err != nil {
		say("the node of %s is not registered yet: %v", s.name, err)
		time.Sleep(time.Second)
	} else {
		say("the node of %s is registered", s.name)
	}
	s.mu.Lock()
	s.registered = err == nil
	s.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changing = false
}

func (w *world) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, cp := range w.planes {
		cp.stop()
	}
	var errs []error
	for _, s := range w.servers {
		errs = append(errs, s.m.Close())
	}
	return errors.Join(errs...)
}

// control answers the script's questions.
func (w *world) control() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /servers", func(rw http.ResponseWriter, _ *http.Request) {
		views := []view{}
		for _, s := range w.servers {
			views = append(views, s.view())
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(views)
	})
	mux.HandleFunc("POST /secrets", func(rw http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if name := r.URL.Query().Get("name"); err != nil || name == "" || len(strings.TrimSpace(string(body))) < enough {
			http.Error(rw, "a secret needs a name, and at least "+strconv.Itoa(enough)+" characters", http.StatusBadRequest)
		} else {
			w.secrets.add(name, string(body))
		}
	})
	mux.HandleFunc("POST /find", func(rw http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		if found := w.secrets.find(body); len(found) > 0 {
			http.Error(rw, strings.Join(found, "\n"), http.StatusConflict)
			return
		}
		_, _ = fmt.Fprintf(rw, "none of %d secrets in %d bytes\n", w.secrets.count(), len(body))
	})
	return mux
}
