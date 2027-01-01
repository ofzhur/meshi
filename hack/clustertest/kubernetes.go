// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// controlPlane is what stands for the Kubernetes of a control plane server: a
// kube-apiserver with its etcd. No controller runs and no kubelet does, so a
// Node is what this program writes into it.
type controlPlane struct {
	dir    string
	procs  []*exec.Cmd
	client kubernetes.Interface
}

// startControlPlane starts the API of the cluster at a server's address, with
// the certificates of its machine configuration. binaries is the directory with
// kube-apiserver and etcd.
func startControlPlane(ctx context.Context, binaries string, c *machineConfig, address string) (cp *controlPlane, err error) {
	dir, err := os.MkdirTemp("", "control-plane-")
	if err != nil {
		return nil, err
	}
	cp = &controlPlane{dir: dir}
	defer func() {
		if err != nil {
			cp.stop()
		}
	}()
	serving, err := issue(c.clusterCA, &x509.Certificate{
		Subject: pkix.Name{CommonName: "kube-apiserver"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP(address), net.IPv4(127, 0, 0, 1)}, DNSNames: append([]string{"localhost"}, c.endpointNames()...),
	})
	if err != nil {
		return nil, err
	}
	admin, err := issue(c.clusterCA, &x509.Certificate{
		Subject: pkix.Name{CommonName: "clustertest", Organization: []string{"system:masters"}}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return nil, err
	}
	file := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		err = errors.Join(err, os.WriteFile(path, data, 0o600))
		return path
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.clusterCA.Certificate[0]})
	caFile, certFile, keyFile, accounts := file("ca.crt", ca), file("tls.crt", serving.cert), file("tls.key", serving.key), file("service-accounts.key", c.serviceAccountKey)
	if err != nil {
		return nil, err
	}
	client, peer, err := twoPorts()
	if err != nil {
		return nil, err
	}
	etcd := "http://127.0.0.1:" + client
	if err := cp.start(ctx, filepath.Join(binaries, "etcd"), "--data-dir="+filepath.Join(dir, "etcd"), "--unsafe-no-fsync",
		"--listen-client-urls="+etcd, "--advertise-client-urls="+etcd, "--listen-peer-urls=http://127.0.0.1:"+peer); err != nil {
		return nil, err
	}
	if err := cp.start(ctx, filepath.Join(binaries, "kube-apiserver"), "--etcd-servers="+etcd,
		"--bind-address="+address, "--secure-port="+c.endpointPort(), "--tls-cert-file="+certFile, "--tls-private-key-file="+keyFile,
		"--client-ca-file="+caFile, "--authorization-mode=Node,RBAC", "--allow-privileged", "--disable-admission-plugins=ServiceAccount",
		"--service-account-issuer=https://kubernetes.default.svc", "--service-account-key-file="+accounts, "--service-account-signing-key-file="+accounts,
		"--service-cluster-ip-range=10.96.0.0/12", "--endpoint-reconciler-type=none"); err != nil {
		return nil, err
	}
	cp.client, err = kubernetes.NewForConfig(&rest.Config{
		Host: "https://" + net.JoinHostPort(address, c.endpointPort()), Timeout: 10 * time.Second,
		TLSClientConfig: rest.TLSClientConfig{CAData: ca, CertData: admin.cert, KeyData: admin.key},
	})
	if err != nil {
		return nil, err
	}
	for last := time.Now().Add(time.Minute); ; {
		if _, err = cp.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
			return cp, nil
		}
		if time.Now().After(last) || ctx.Err() != nil {
			said, _ := os.ReadFile(filepath.Join(dir, "kube-apiserver.log"))
			return nil, fmt.Errorf("the API at %s does not come up: %w: %s", address, err, said[max(0, len(said)-2000):])
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// start starts one of the two programs; its log stays in the directory.
func (cp *controlPlane) start(ctx context.Context, program string, args ...string) error {
	log, err := os.Create(filepath.Join(cp.dir, filepath.Base(program)+".log"))
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return err
	}
	cp.procs = append(cp.procs, cmd)
	return nil
}

// stop ends it, as a server does that is switched off.
func (cp *controlPlane) stop() {
	for _, p := range cp.procs {
		_ = p.Process.Kill()
		_ = p.Wait()
	}
	_ = os.RemoveAll(cp.dir)
}

// register writes the node of a server, as its kubelet does: with the name and
// the provider ID of its machine configuration. The network plug-in is there at
// once, so it is Ready.
func (cp *controlPlane) register(ctx context.Context, c *machineConfig, address string) error {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: c.hostname, Labels: map[string]string{corev1.LabelHostname: c.hostname, corev1.LabelOSStable: "linux", corev1.LabelArchStable: "amd64"}},
		Spec:       corev1.NodeSpec{ProviderID: c.providerID},
	}
	if c.controlPlane {
		node.Labels["node-role.kubernetes.io/control-plane"] = ""
		node.Spec.Taints = []corev1.Taint{{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}}
	}
	made, err := cp.client.CoreV1().Nodes().Create(ctx, node, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	made.Status = corev1.NodeStatus{
		Conditions: []corev1.NodeCondition{
			{Type: corev1.NodeReady, Status: corev1.ConditionTrue, Reason: "KubeletReady", LastTransitionTime: metav1.Now(), LastHeartbeatTime: metav1.Now()},
			{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasNoDiskPressure", LastTransitionTime: metav1.Now()},
			{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientMemory", LastTransitionTime: metav1.Now()},
			{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse, Reason: "KubeletHasSufficientPID", LastTransitionTime: metav1.Now()},
		},
		Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: address}, {Type: corev1.NodeHostName, Address: c.hostname}},
		NodeInfo:  corev1.NodeSystemInfo{KubeletVersion: c.kubeletVersion, OSImage: "Talos", OperatingSystem: "linux", Architecture: "amd64"},
	}
	_, err = cp.client.CoreV1().Nodes().UpdateStatus(ctx, made, metav1.UpdateOptions{})
	return err
}

// twoPorts are two free ports of this machine.
func twoPorts() (a, b string, err error) {
	var ports [2]string
	for i := range ports {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return "", "", err
		}
		defer func() { _ = ln.Close() }()
		if _, ports[i], err = net.SplitHostPort(ln.Addr().String()); err != nil {
			return "", "", err
		}
	}
	return ports[0], ports[1], nil
}

// pair is a certificate with its key, as PEM.
type pair struct{ cert, key []byte }

// issue makes a key, and its certificate by an authority.
func issue(ca *tls.Certificate, template *x509.Certificate) (*pair, error) {
	parent, err := x509.ParseCertificate(ca.Certificate[0])
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	if template.SerialNumber, err = rand.Int(rand.Reader, big.NewInt(1<<62)); err != nil {
		return nil, err
	}
	template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	template.KeyUsage = x509.KeyUsageDigitalSignature
	der, err := x509.CreateCertificate(rand.Reader, template, parent, key.Public(), ca.PrivateKey)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	var out pair
	out.cert = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	out.key = bytes.TrimSpace(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE" + " KEY", Bytes: keyDER}))
	return &out, nil
}
