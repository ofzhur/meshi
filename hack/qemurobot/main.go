// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command qemurobot is a fake Hetzner Robot account whose servers are virtual
// machines of QEMU on this computer: its API really switches them on and off,
// resets them, and starts them into a stand-in for the provider's rescue
// system. hack/cluster-qemu.sh runs it; nothing else does.
//
//	qemurobot config.json
//
// The file says what there is (config below). The program serves two
// addresses: Robot's API (internal/fakehetzner), which asks for the login and the
// password of the file, and the hands of a person in the datacenter, without a
// password, so it belongs on the loopback interface:
//
//	GET    /                 the servers: what each of them runs, and its disks
//	POST   /N/off            pulls the plug of the server N
//	POST   /N/on             presses the power button of one that is off
//	POST   /N/disks          puts a disk in, which the body describes as the file does
//	DELETE /N/disks/SERIAL   takes it out; the next start goes by both
//	GET    /N/screen         a picture of its screen (PNG)
//
// A server that is started runs its rescue system once where that is armed, and
// otherwise what is on its disks, as at the provider. It starts again when its
// system restarts, and stays off when its system switches it off.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ofzhur/meshi/internal/fakehetzner"
)

type config struct {
	// Listen is the address of Robot's API, Hands that of the person in the
	// datacenter.
	Listen string `json:"listen"`
	Hands  string `json:"hands"`
	// Login and Password are those of Robot's web service.
	Login    string `json:"login"`
	Password string `json:"password"`
	// Dir takes the consoles (console-N.log) and the files of the starts.
	Dir string `json:"dir"`
	// QEMU is the program, qemu-system-x86_64 when empty. Firmware and
	// Variables are the files of a machine that starts with UEFI.
	QEMU      string `json:"qemu"`
	Firmware  string `json:"firmware"`
	Variables string `json:"variables"`
	// Rescue is the stand-in for the provider's rescue system.
	Rescue rescueConfig `json:"rescue"`
	// Network is where the servers are.
	Network networkConfig  `json:"network"`
	Servers []serverConfig `json:"servers"`
}

// rescueConfig is a system that runs from memory: a kernel, and an initrd with
// all of it. qemurobot puts the keys and the network of the server beside it.
type rescueConfig struct {
	Kernel string `json:"kernel"`
	Initrd string `json:"initrd"`
	Append string `json:"append"`
}

type networkConfig struct {
	Gateway netip.Addr   `json:"gateway"`
	Bits    int          `json:"bits"`
	DNS     []netip.Addr `json:"dns"`
}

type serverConfig struct {
	Number  int        `json:"number"`
	Name    string     `json:"name"`
	Product string     `json:"product"`
	DC      string     `json:"dc"`
	IPv4    netip.Addr `json:"ipv4"`
	MAC     string     `json:"mac"`
	// Tap is the network device of this computer that is the server's cable.
	Tap      string       `json:"tap"`
	UEFI     bool         `json:"uefi"`
	MemoryMB int          `json:"memoryMB"`
	CPUs     int          `json:"cpus"`
	Disks    []diskConfig `json:"disks"`
}

// diskConfig is a disk of a server: a raw file of this computer. What is
// discarded, or written over with zeros, takes no room in it, unless the disk
// lies.
type diskConfig struct {
	File   string `json:"file"`
	Serial string `json:"serial"`
	// Bus is virtio or sata.
	Bus string `json:"bus"`
	// Discard is what becomes of a discard: empty where the disk does it,
	// none where it knows none, as hard disks do, and lies where it says that
	// it did and keeps everything.
	Discard string `json:"discard"`
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: qemurobot config.json")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		log.Fatal("qemurobot: ", err)
	}
}

func run(file string) error {
	c, err := readConfig(file)
	if err != nil {
		return err
	}
	robot, machines, err := fleet(c)
	if err != nil {
		return err
	}
	defer func() {
		for _, m := range machines {
			m.PowerOff()
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := make(chan error, 2)
	for _, s := range []*http.Server{{Addr: c.Listen, Handler: logged(robot)}, {Addr: c.Hands, Handler: hands(machines)}} {
		s.ReadHeaderTimeout = 10 * time.Second
		defer s.Close()
		go func() { failed <- s.ListenAndServe() }()
	}
	log.Printf("%d servers, all of them off; Robot's API at http://%s", len(machines), c.Listen)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		return nil
	}
}

func readConfig(file string) (config, error) {
	c := config{QEMU: "qemu-system-x86_64"}
	b, err := os.ReadFile(file)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", file, err)
	}
	if len(c.Servers) == 0 || c.Login == "" || c.Password == "" {
		return c, errors.New(file + ": the login, the password and the servers are needed")
	}
	return c, nil
}

// fleet makes the account and its machines, by server number.
func fleet(c config) (*fakehetzner.Robot, map[int]*machine, error) {
	robot := fakehetzner.NewRobot(c.Login, c.Password, nil, nil)
	machines := map[int]*machine{}
	for _, s := range c.Servers {
		if machines[s.Number] != nil {
			return nil, nil, fmt.Errorf("two servers have the number %d", s.Number)
		}
		m, err := newMachine(c, s)
		if err != nil {
			return nil, nil, fmt.Errorf("server %d: %w", s.Number, err)
		}
		robot.AddServer(fakehetzner.RobotServer{Number: s.Number, Name: s.Name, Product: s.Product, DC: s.DC, IPv4: s.IPv4.String()})
		if err := robot.SetMachine(s.Number, m); err != nil {
			return nil, nil, err
		}
		machines[s.Number] = m
	}
	return robot, machines, nil
}

// logged writes a line for what is asked of Robot beyond reading.
func logged(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		if r.Method != http.MethodGet {
			log.Printf("Robot: %s %s %s", r.Method, r.URL.Path, r.PostForm.Get("type"))
		}
	})
}

// hands serves the person in the datacenter.
func hands(machines map[int]*machine) http.Handler {
	mux := http.NewServeMux()
	of := func(do func(w http.ResponseWriter, r *http.Request, m *machine) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			n, _ := strconv.Atoi(r.PathValue("n"))
			m := machines[n]
			if m == nil {
				http.Error(w, "no such server", http.StatusNotFound)
				return
			}
			if err := do(w, r, m); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		}
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		out := map[int]state{}
		for n, m := range machines {
			out[n] = m.state()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /{n}/off", of(func(_ http.ResponseWriter, _ *http.Request, m *machine) error {
		m.PowerOff()
		return nil
	}))
	mux.HandleFunc("POST /{n}/on", of(func(_ http.ResponseWriter, _ *http.Request, m *machine) error {
		m.PowerOn()
		return nil
	}))
	mux.HandleFunc("POST /{n}/disks", of(func(_ http.ResponseWriter, r *http.Request, m *machine) error {
		var d diskConfig
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
			return err
		}
		return m.addDisk(d)
	}))
	mux.HandleFunc("DELETE /{n}/disks/{serial}", of(func(_ http.ResponseWriter, r *http.Request, m *machine) error {
		return m.takeDisk(r.PathValue("serial"))
	}))
	mux.HandleFunc("GET /{n}/screen", of(func(w http.ResponseWriter, _ *http.Request, m *machine) error {
		picture, err := m.screen()
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "image/png")
		_, err = w.Write(picture)
		return err
	}))
	return mux
}
