// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command clustertest plays everything that a management cluster with meshi
// has around it, for hack/cluster-test.sh: two ISPs with servers, ump's
// storage, and the clusters that come up on the servers.
//
//   - The ISPs are internal/fakehetzner, a Robot account and a Cloud project,
//     each on a port of its own.
//   - Each server is ump's installtest.Machine behind a real address of this
//     machine (--interface), on ports 22 and 50000, as it would answer: it
//     refuses connections while it starts, and is silent while it is off. With
//     Talos on it, port 50000 speaks TLS with a certificate of the cluster whose
//     machine configuration it was installed with, and no more.
//   - Nothing bootstraps Kubernetes there. In its place a real kube-apiserver
//     with its etcd (--kubernetes) runs at a control plane's address while Talos
//     does, with the cluster's own certificates, and has a Node for every
//     installed server of the cluster, with the name and the provider ID of its
//     machine configuration.
//
// It runs in a container that the nodes of a kind cluster reach, as it adds
// addresses and takes them away. Its port --control answers the script:
//
//	GET  /servers        what each server runs, and what was done to it (JSON)
//	POST /secrets?name=  the body is one more secret to look for
//	POST /find           409 with the names of the secrets that the body has,
//	                     else 200; it never repeats one
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	var o options
	flag.StringVar(&o.robot, "robot", ":8081", "where the fake Hetzner Robot listens")
	flag.StringVar(&o.cloud, "cloud", ":8082", "where the fake Hetzner Cloud listens")
	flag.StringVar(&o.storage, "storage", ":8083", "where the fake of ump's storage listens")
	flag.StringVar(&o.control, "control", ":8084", "where the script's questions are answered")
	flag.StringVar(&o.iface, "interface", "lo", "the interface that gets the servers' addresses; empty: they are there already")
	flag.StringVar(&o.kubernetes, "kubernetes", "", "the directory with kube-apiserver and etcd; empty: no cluster has an API")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, o); err != nil {
		fmt.Fprintln(os.Stderr, "clustertest:", err)
		os.Exit(1)
	}
}

type options struct {
	robot, cloud, storage, control string
	iface, kubernetes              string
}

func run(ctx context.Context, o options) error {
	known := &secrets{}
	w, err := newWorld(known, o)
	if err != nil {
		return err
	}
	defer func() { _ = w.close() }()
	failed := make(chan error, 4)
	for _, s := range []struct {
		name, address string
		handler       http.Handler
	}{{"the fake Robot", o.robot, w.robot}, {"the fake Cloud", o.cloud, w.cloud}, {"ump's storage", o.storage, w.storage}, {"the script's questions", o.control, w.control()}} {
		srv := &http.Server{Addr: s.address, Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
		defer func() { _ = srv.Close() }()
		go func() {
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				failed <- fmt.Errorf("%s: %w", s.name, err)
			}
		}()
	}
	say("ready")
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case <-time.After(50 * time.Millisecond):
			if err := w.settle(ctx); err != nil {
				return err
			}
		}
	}
}

// say writes a line of what happens, for the log of a run that fails.
func say(format string, args ...any) {
	fmt.Printf("%s %s\n", time.Now().UTC().Format("15:04:05"), fmt.Sprintf(format, args...))
}
