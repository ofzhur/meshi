// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/sshkey"
)

// takeoverAccount is the seeded account of servers that ran before meshi
// came, with a key that meshi made for the account. Its acquisition is on;
// meshi logs in to none of its servers until somebody asks for it ("Servers
// that were there before" in docs/concepts.md).
const takeoverAccount = "takeover-demo"

// The servers of takeoverAccount.
const (
	takeoverWeb = 2345711
	takeoverDB  = 2345712
)

// takeoverServers are the servers of takeoverAccount: one that somebody put
// the account's key on, so that an inspection gets in, and one without it,
// which refuses the key.
func takeoverServers() []existingServer {
	return []existingServer{
		{number: takeoverWeb, name: "shop-web-01", product: "AX41-NVMe", dc: "FSN1-DC14", ipv4: "192.0.2.51", ipv6Net: "2001:db8:10:d::",
			user: "root", port: 22, accountKey: true,
			facts: inspecttest.AcquireAMDRyzenNVMe, disks: inspecttest.DisksData},
		{number: takeoverDB, name: "shop-db-01", product: "SB", dc: "HEL1-DC2", ipv4: "192.0.2.52", ipv6Net: "2001:db8:10:e::",
			user: "root", port: 22, password: "Cobalt-orchard-2026",
			facts: inspecttest.AcquireUtilLinux223, disks: inspecttest.DisksOldSystem},
	}
}

// seedTakeover creates takeoverAccount with its Secrets, pointing at its fake
// Robot, and a new key as meshi's API makes one for an account. It answers
// the key's public half.
func seedTakeover(ctx context.Context, c client.Client, robotURL string) (ssh.PublicKey, error) {
	priv, pub, err := sshkey.Generate(namespace, takeoverAccount)
	if err != nil {
		return nil, fmt.Errorf("making the key of account %s: %w", takeoverAccount, err)
	}
	credentials := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: takeoverAccount + "-credentials"},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{"login": RobotLogin, "password": RobotPassword, "url": robotURL},
	}
	key := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: sshkey.SecretName(takeoverAccount),
			Labels: map[string]string{v1alpha1.LabelManagedBy: v1alpha1.ManagedByMeshi, v1alpha1.LabelAccount: v1alpha1.LabelValue(takeoverAccount)},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{v1alpha1.SSHPrivateKey: priv},
	}
	for _, sec := range []*corev1.Secret{credentials, key} {
		if err := c.Create(ctx, sec); err != nil {
			return nil, fmt.Errorf("creating secret %s/%s: %w", namespace, sec.Name, err)
		}
	}
	acct := &v1alpha1.MeshiAccount{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace, Name: takeoverAccount,
			Annotations: map[string]string{v1alpha1.AnnotationSSHKey: sshkey.Annotation(true, pub)},
		},
		Spec: v1alpha1.MeshiAccountSpec{
			Type: v1alpha1.ProviderHetznerRobot, SyncInterval: &metav1.Duration{Duration: syncInterval},
			CredentialsRef: v1alpha1.SecretReference{Name: credentials.Name},
			Description:    "Servers that ran before meshi, one of them with the account's key (dev server)",
			HostLabels:     map[string]string{"pool": "takeover"},
			Inspection:     &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: key.Name}, User: "root", Port: 22},
			Acquisition:    &v1alpha1.AcquisitionSpec{Enabled: true},
		},
	}
	if err := c.Create(ctx, acct); err != nil {
		return nil, fmt.Errorf("creating account %s/%s: %w", namespace, takeoverAccount, err)
	}
	return pub, nil
}

// startTakeover starts the SSH servers of the takeoverServers too; those that
// somebody put the account's key on let it in.
func (s *sshServers) startTakeover(accountKey ssh.PublicKey) error {
	for _, srv := range takeoverServers() {
		sshd, err := s.start(srv, srv.port, srv.facts)
		if err != nil {
			return err
		}
		sshd.SetUser(srv.user)
		sshd.SetPassword(srv.password)
		sshd.SetDisks(srv.disks)
		if srv.accountKey {
			sshd.Authorize(accountKey)
		}
	}
	return nil
}

// printTakeover says in the banner what the takeoverServers are there for.
func (s *sshServers) printTakeover(w io.Writer) {
	fmt.Fprintf(w, `
The servers of %s ran before meshi too, and the account has a key.
meshi logs in to none of them until you ask for it (Inspect on a host's page):

`, takeoverAccount)
	for _, srv := range takeoverServers() {
		if srv.accountKey {
			fmt.Fprintf(w, "  %-13s has the account's key: Inspect gets in\n", srv.name)
			continue
		}
		fmt.Fprintf(w, "  %-13s refuses the account's key; %s, port %d, password %s\n", srv.name, srv.user, srv.port, srv.password)
		fmt.Fprintf(w, "                host key %s\n", s.hostKey(srv, srv.port))
	}
}
