// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Command authconfig checks the auth.yaml of the ConfigMaps in rendered
// manifests with meshi's own loader (internal/auth/config): the file the
// chart renders from its values must be one meshi takes, read as strictly
// as meshi reads it.
//
//	go run ./hack/authconfig FILE.yaml...
//
// It prints, for each ConfigMap with the key auth.yaml, its publicURL, its
// identity providers and the settings below their floor. It fails when a
// file holds no such ConfigMap, or one that meshi refuses.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/internal/auth/config"
)

// Key is the ConfigMap key meshi's volume mounts as auth.yaml.
const Key = "auth.yaml"

func main() {
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: authconfig FILE.yaml...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	failed := false
	for _, f := range flag.Args() {
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, "authconfig:", err)
			failed = true
			continue
		}
		reports, err := Check(data)
		if err != nil {
			fmt.Fprintf(os.Stderr, "authconfig: %s: %v\n", f, err)
			failed = true
			continue
		}
		for _, r := range reports {
			fmt.Printf("%s: %s\n", f, r)
		}
	}
	if failed {
		os.Exit(1)
	}
}

// Report is what a ConfigMap's auth.yaml configures.
type Report struct {
	// ConfigMap is the ConfigMap's namespace and name.
	ConfigMap string
	// PublicURL is the file's publicURL, canonical.
	PublicURL string
	// Providers are the identity providers' IDs and presets.
	Providers []string
	// Local says that local users are on.
	Local bool
	// Bindings is the number of role bindings.
	Bindings int
	// BelowFloor are the settings weaker than their floor.
	BelowFloor []string
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "ConfigMap %s: publicURL %q", r.ConfigMap, r.PublicURL)
	if len(r.Providers) > 0 {
		fmt.Fprintf(&b, ", providers %s", strings.Join(r.Providers, ", "))
	}
	if r.Local {
		b.WriteString(", local users")
	}
	fmt.Fprintf(&b, ", %d role bindings", r.Bindings)
	if len(r.BelowFloor) > 0 {
		fmt.Fprintf(&b, "; below floor: %s", strings.Join(r.BelowFloor, "; "))
	}
	return b.String()
}

// configMap is the part of a manifest Check reads.
type configMap struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Data map[string]string `json:"data"`
}

// Check parses the auth.yaml of every ConfigMap in a stream of YAML
// documents with config.Parse. It fails on the first file meshi refuses,
// and when no ConfigMap holds auth.yaml.
func Check(manifests []byte) ([]Report, error) {
	r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(manifests)))
	var out []Report
	for {
		doc, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("reading the manifests: %w", err)
		}
		var cm configMap
		if err := yaml.Unmarshal(doc, &cm); err != nil {
			return nil, fmt.Errorf("reading a manifest: %w", err)
		}
		file, ok := cm.Data[Key]
		if cm.Kind != "ConfigMap" || !ok {
			continue
		}
		name := cm.Metadata.Namespace + "/" + cm.Metadata.Name
		c, err := config.Parse([]byte(file))
		if err != nil {
			return nil, fmt.Errorf("ConfigMap %s: meshi refuses its %s:\n%w", name, Key, err)
		}
		rep := Report{
			ConfigMap: name,
			PublicURL: c.File.PublicURL,
			Local:     c.File.Local.Enabled,
			Bindings:  len(c.File.RoleBindings),
		}
		for _, p := range c.Providers {
			rep.Providers = append(rep.Providers, p.ID+" ("+p.Preset+")")
		}
		for _, b := range c.BelowFloor {
			rep.BelowFloor = append(rep.BelowFloor, b.String())
		}
		out = append(out, rep)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no ConfigMap with the key %s", Key)
	}
	return out, nil
}
