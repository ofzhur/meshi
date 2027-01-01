// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"
)

// The secrets of the machine configuration below that are no keys.
const (
	plantedToken  = "abcdef.planted0machine0"
	plantedSecret = "cGxhbnRlZC1zZWNyZXQtb2YtdGhlLWV0Y2QtZGF0YQ=="
)

// config is a machine configuration in the form of Talos 1.15, with the same
// authority for everything.
func config(t *testing.T, machine string) (file []byte, keyLine string) {
	t.Helper()
	talos, err := installtest.NewTalos(machine)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: talos.CA.Certificate[0]})
	signer, err := issue(&talos.CA, &x509.Certificate{})
	if err != nil {
		t.Fatal(err)
	}
	indent := func(text []byte) string {
		return "        " + strings.ReplaceAll(strings.TrimSpace(string(text)), "\n", "\n        ")
	}
	key := base64.StdEncoding.EncodeToString(signer.key)
	parts := []string{"version: v1alpha1\nmachine:\n    type: " + machine + "\n    token: " + plantedToken + "\n    ca:\n        crt: " + base64.StdEncoding.EncodeToString(cert),
		"apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: first-abc",
		"apiVersion: v1alpha1\nkind: KubeClusterConfig\nclusterName: first\nendpoint: https://203.0.113.11:6443",
		"apiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.38.0\nconfig:\n    providerID: \"meshi://hetzner-robot/2345678\""}
	if machine == "controlplane" {
		parts[0] += "\n        key: " + key
		parts = append(parts, "apiVersion: v1alpha1\nkind: KubeAPIServerCAConfig\nissuingCA:\n    cert: |\n"+indent(signer.cert)+"\n    key: |\n"+indent(signer.key),
			"apiVersion: v1alpha1\nkind: KubeFlannelCNIConfig\nbackend: vxlan",
			"apiVersion: v1alpha1\nkind: KubeServiceAccountConfig\nissuer:\n    privateKey: |\n"+indent(signer.key),
			"apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n    resources:\n        - providers:\n            - secretbox:\n                keys:\n                    - name: key2\n                      secret: "+plantedSecret)
	}
	return []byte(strings.Join(parts, "\n---\n") + "\n"), strings.Split(string(signer.key), "\n")[1]
}

func TestReadConfig(t *testing.T) {
	file, _ := config(t, "controlplane")
	c, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if !c.controlPlane || c.hostname != "first-abc" || c.providerID != "meshi://hetzner-robot/2345678" || c.kubeletVersion != "v1.38.0" || c.endpointPort() != "6443" || c.endpointNames() != nil || c.clusterCA == nil || !c.flannel {
		t.Errorf("a control plane's configuration is read as %+v", c)
	}
	for _, name := range []string{"machine.token", "machine.ca.key", "KubeAPIServerCAConfig.issuingCA.key", "KubeServiceAccountConfig.issuer.privateKey", "KubeEtcdEncryptionConfig.config.resources[0].providers[0].secretbox.keys[0].secret"} {
		if c.secrets[name] == "" {
			t.Errorf("%s is not among its secrets", name)
		}
	}
	file, _ = config(t, "worker")
	if c, err = readConfig(file); err != nil || c.controlPlane || c.clusterCA != nil {
		t.Errorf("a worker's configuration is read as %+v: %v", c, err)
	}
	for _, missing := range []string{"hostname: first-abc", "endpoint: https://203.0.113.11:6443", "providerID: \"meshi://hetzner-robot/2345678\""} {
		if _, err := readConfig(bytes.Replace(file, []byte(missing), nil, 1)); err == nil || strings.Contains(err.Error(), plantedToken) {
			t.Errorf("without %q: %v", missing, err)
		}
	}
}

// Every form that a program would write a secret in is found, and no name is
// given away with its value.
func TestFind(t *testing.T) {
	file, keyLine := config(t, "controlplane")
	c, err := readConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{secrets: &secrets{}}
	for name, value := range c.secrets {
		w.secrets.add(name, value)
	}
	quoted, err := json.Marshal(c.secrets["KubeServiceAccountConfig.issuer.privateKey"])
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		what, text, name string
	}{
		{"nothing", "the host robot-main-2345678 is at the step run-installer", ""},
		{"a certificate", text(map[string]any{"ca": string(c.machineCA)}, "ca"), ""},
		{"a token", `error: cannot parse "` + plantedToken + `"`, "machine.token"},
		{"a token in base64", base64.StdEncoding.EncodeToString([]byte(plantedToken)), "machine.token"},
		{"a line of a key", "line 42: " + keyLine, "machine.ca.key"},
		{"a key as JSON", string(quoted), "KubeServiceAccountConfig.issuer.privateKey"},
		{"a secret of etcd", plantedSecret, "KubeEtcdEncryptionConfig.config.resources[0].providers[0].secretbox.keys[0].secret"},
	} {
		rec := httptest.NewRecorder()
		w.control().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/find", strings.NewReader("first line\n"+test.text+"\n")))
		found := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
		switch {
		case test.name == "" && rec.Code != http.StatusOK:
			t.Errorf("%s: %d %s", test.what, rec.Code, rec.Body)
		case test.name != "" && (rec.Code != http.StatusConflict || !slices.Contains(found, test.name)):
			t.Errorf("%s: %d %s, want %s", test.what, rec.Code, rec.Body, test.name)
		case strings.Contains(rec.Body.String(), plantedToken), strings.Contains(rec.Body.String(), keyLine):
			t.Errorf("%s: the answer repeats the secret", test.what)
		}
	}
}
