// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// machineConfig is what this program needs of a machine configuration: who the
// machine is, and with what its cluster proves itself. It is read as Talos 1.15
// writes it, with the settings of Kubernetes in documents of their own.
type machineConfig struct {
	controlPlane bool
	hostname     string
	// providerID is the one that the kubelet gives the node.
	providerID     string
	kubeletVersion string
	// flannel says that Talos installs its own network plug-in.
	flannel bool
	// endpoint is the address of the cluster's control plane.
	endpoint *url.URL
	// machineCA is the authority of Talos's API, as PEM; machineKey its key,
	// which only a control plane has.
	machineCA, machineKey []byte
	// clusterCA and serviceAccountKey are Kubernetes's, and only a control plane
	// has them.
	clusterCA         *tls.Certificate
	serviceAccountKey []byte
	// secrets are all its secrets, by the key that they stand at.
	secrets map[string]string
}

// readConfig reads a machine configuration. Its errors name no value of it.
func readConfig(data []byte) (*machineConfig, error) {
	c := &machineConfig{secrets: map[string]string{}}
	docs := map[string]map[string]any{}
	for d := yaml.NewDecoder(bytes.NewReader(data)); ; {
		var doc map[string]any
		if err := d.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, errors.New("the machine configuration is no YAML")
		}
		kind, _ := doc["kind"].(string)
		docs[kind] = doc
		c.collect(kind, doc)
	}
	main := docs[""]
	c.controlPlane = text(main, "machine", "type") == "controlplane"
	c.hostname = text(docs["HostnameConfig"], "hostname")
	c.providerID = text(docs["KubeletConfig"], "config", "providerID")
	c.flannel = docs["KubeFlannelCNIConfig"] != nil
	_, c.kubeletVersion, _ = strings.Cut(text(docs["KubeletConfig"], "image"), ":")
	var err error
	if c.endpoint, err = url.Parse(text(docs["KubeClusterConfig"], "endpoint")); err != nil || c.endpoint.Hostname() == "" {
		return nil, errors.New("the machine configuration has no address of the control plane (KubeClusterConfig: endpoint)")
	}
	if c.machineCA, err = base64.StdEncoding.DecodeString(text(main, "machine", "ca", "crt")); err != nil || len(c.machineCA) == 0 {
		return nil, errors.New("the machine configuration has no certificate at machine.ca.crt")
	}
	if c.hostname == "" || c.providerID == "" {
		return nil, fmt.Errorf("the machine configuration gives the machine no name (%t) or the node no provider ID (%t)", c.hostname == "", c.providerID == "")
	}
	if !c.controlPlane {
		return c, nil
	}
	if c.machineKey, err = base64.StdEncoding.DecodeString(text(main, "machine", "ca", "key")); err != nil {
		return nil, errors.New("the key at machine.ca.key is not base64")
	}
	ca := docs["KubeAPIServerCAConfig"]
	pair, err := tls.X509KeyPair([]byte(text(ca, "issuingCA", "cert")), []byte(text(ca, "issuingCA", "key")))
	if err != nil {
		return nil, fmt.Errorf("the authority of the cluster (KubeAPIServerCAConfig): %w", err)
	}
	c.clusterCA = &pair
	if c.serviceAccountKey = []byte(text(docs["KubeServiceAccountConfig"], "issuer", "privateKey")); len(c.serviceAccountKey) == 0 {
		return nil, errors.New("the machine configuration has no KubeServiceAccountConfig with a key")
	}
	return c, nil
}

// text is the text at a path of a document, "" without one.
func text(doc map[string]any, path ...string) string {
	for _, key := range path[:len(path)-1] {
		doc, _ = doc[key].(map[string]any)
	}
	s, _ := doc[path[len(path)-1]].(string)
	return s
}

// collect finds the secrets below a place of a machine configuration: what
// stands at a key whose name says so.
func (c *machineConfig) collect(at string, v any) {
	switch v := v.(type) {
	case map[string]any:
		for key, value := range v {
			name := strings.TrimPrefix(at+"."+key, ".")
			if s, ok := value.(string); ok {
				if k := strings.ToLower(key); s != "" && (strings.HasSuffix(k, "key") || strings.HasSuffix(k, "token") || strings.HasSuffix(k, "secret")) {
					c.secrets[name] = s
				}
				continue
			}
			c.collect(name, value)
		}
	case []any:
		for i, value := range v {
			c.collect(fmt.Sprintf("%s[%d]", at, i), value)
		}
	}
}

// endpointPort is the port of the cluster's API.
func (c *machineConfig) endpointPort() string {
	if p := c.endpoint.Port(); p != "" {
		return p
	}
	return "443"
}

// endpointNames is the name that the endpoint has, where it is no address.
func (c *machineConfig) endpointNames() []string {
	if name := c.endpoint.Hostname(); net.ParseIP(name) == nil {
		return []string{name}
	}
	return nil
}
