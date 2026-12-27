// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/internal/auth/config"
)

const chartDir = "../../charts/meshi"

// helmBinary is HELM, the repository's bin/helm or helm on PATH.
func helmBinary(t *testing.T) string {
	t.Helper()
	if h := os.Getenv("HELM"); h != "" {
		return h
	}
	if h, err := filepath.Abs("../../bin/helm"); err == nil {
		if _, err := os.Stat(h); err == nil {
			return h
		}
	}
	h, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("no helm: set HELM, or run make chart-check once (it installs bin/helm)")
	}
	return h
}

func helm(t *testing.T, bin string, args ...string) string {
	t.Helper()
	out, err := exec.Command(bin, args...).Output()
	if err != nil {
		var stderr string
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("helm %s: %v\n%s", strings.Join(args, " "), err, stderr)
	}
	return string(out)
}

// floorLines are the settings NOTES.txt lists below their floor.
func floorLines(notes string) []string {
	_, rest, ok := strings.Cut(notes, "WARNING: settings weaker than their floor")
	if !ok {
		return nil
	}
	var out []string
	for _, line := range strings.Split(rest, "\n") {
		if strings.HasPrefix(line, "  api.auth.") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

// chartSetting is the value under api.auth that NOTES names for a
// setting of auth.yaml below its floor.
func chartSetting(b config.BelowFloor) string {
	if strings.HasPrefix(b.Setting, "users.") || strings.HasPrefix(b.Setting, "sessions.") || strings.HasPrefix(b.Setting, "terminal.") {
		return "api.auth." + b.String()
	}
	return "api.auth.local." + b.String()
}

// TestChartValueSets renders the chart with each value set of
// charts/meshi/ci: a set with api.auth.publicURL, or with an
// api.auth.signIn for people, renders an auth.yaml meshi takes, whose
// settings below their floor are those NOTES.txt lists (none for the
// identity providers' set, nor for two-factor, which a new release has); a
// set without them renders no auth.yaml, as before authentication.
func TestChartValueSets(t *testing.T) {
	bin := helmBinary(t)
	sets, err := filepath.Glob(filepath.Join(chartDir, "ci", "*-values.yaml"))
	if err != nil || len(sets) == 0 {
		t.Fatalf("no value sets in %s/ci: %v", chartDir, err)
	}
	for _, set := range sets {
		name := strings.TrimSuffix(filepath.Base(set), "-values.yaml")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(set)
			if err != nil {
				t.Fatal(err)
			}
			var values struct {
				API struct {
					Auth struct {
						PublicURL string `json:"publicURL"`
						SignIn    string `json:"signIn"`
					} `json:"auth"`
				} `json:"api"`
			}
			if err := yaml.Unmarshal(raw, &values); err != nil {
				t.Fatal(err)
			}
			args := []string{chartDir, "-n", "meshi-system", "-f", set}
			manifests := helm(t, bin, append([]string{"template", "meshi"}, args...)...)
			install := helm(t, bin, append([]string{"install", "meshi", "--dry-run=client"}, args...)...)
			_, notes, _ := strings.Cut(install, "\nNOTES:\n")
			listed := floorLines(notes)

			reports, err := Check([]byte(manifests))
			auth := values.API.Auth
			if auth.PublicURL == "" && auth.SignIn == "" {
				if err == nil || !strings.Contains(err.Error(), "no ConfigMap") {
					t.Errorf("without publicURL: %v, want no auth.yaml (reports %v)", err, reports)
				}
				if len(listed) > 0 {
					t.Errorf("without publicURL, NOTES lists settings below their floor: %v", listed)
				}
				return
			}
			if err != nil {
				t.Fatalf("meshi refuses the auth.yaml of %s: %v", name, err)
			}
			if len(reports) != 1 {
				t.Fatalf("%d auth.yaml rendered, want 1", len(reports))
			}
			c, err := config.Parse([]byte(authYAML(t, manifests)))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, b := range c.BelowFloor {
				got = append(got, chartSetting(b))
			}
			slices.Sort(got)
			slices.Sort(listed)
			if !slices.Equal(got, listed) {
				t.Errorf("below their floor:\n  meshi warns of %q\n  NOTES lists    %q", got, listed)
			}
			if (name == "auth-oidc" || auth.SignIn == "two-factor") && len(got) > 0 {
				t.Errorf("the set warns of %q, want no warning", got)
			}
		})
	}
}

// authYAML is the auth.yaml of the one ConfigMap that holds it.
func authYAML(t *testing.T, manifests string) string {
	t.Helper()
	for _, doc := range strings.Split(manifests, "\n---\n") {
		var cm configMap
		if err := yaml.Unmarshal([]byte(doc), &cm); err != nil {
			continue
		}
		if file, ok := cm.Data[Key]; ok && cm.Kind == "ConfigMap" {
			return file
		}
	}
	t.Fatal("no auth.yaml")
	return ""
}
