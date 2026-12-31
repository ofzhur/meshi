// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/testenv"
)

// kubeconfig writes a file that leads to a test's API server.
func kubeconfig(t *testing.T, cfg *rest.Config) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(clientcmdapi.Config{
		Clusters:       map[string]*clientcmdapi.Cluster{"test": {Server: cfg.Host, CertificateAuthorityData: cfg.CAData}},
		AuthInfos:      map[string]*clientcmdapi.AuthInfo{"test": {ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData}},
		Contexts:       map[string]*clientcmdapi.Context{"test": {Cluster: "test", AuthInfo: "test"}},
		CurrentContext: "test",
	}, file); err != nil {
		t.Fatal(err)
	}
	return file
}

// createClusterAPI gives an API server the kinds Cluster and Machine of Cluster API.
func createClusterAPI(t *testing.T, c client.Client) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "clusters", "testdata", "*.yaml.gz"))
	if err != nil || len(files) != 2 {
		t.Fatalf("the CRDs of Cluster API: %q, %v", files, err)
	}
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		unzipped, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(unzipped)
		if err != nil {
			t.Fatal(err)
		}
		crd := &unstructured.Unstructured{}
		if err := yaml.Unmarshal(text, crd); err != nil {
			t.Fatal(err)
		}
		if err := c.Create(t.Context(), crd); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProgramWithClusters runs the program with --cluster-namespaces against an API server
// without Cluster API: it serves, says once what it waits for, and looks after the
// MeshiClusters of the listed namespace soon after the kinds are there, without a restart.
func TestProgramWithClusters(t *testing.T) {
	testenv.KubernetesOnly(t, "a meshi with a database has no clusters")
	cfg, c := startEnv(t)
	for _, ns := range []string{"clusters", "elsewhere"} {
		createNamespace(t, c, ns)
	}
	dir := t.TempDir()
	p := startProgram(t, dir, []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH")}, "--kubeconfig="+kubeconfig(t, cfg), "--auth-mode=none", "--cluster-namespaces=clusters")
	const waits, starts = "the controllers for clusters wait for kinds that are not there", "the controllers for clusters start"
	waitFor(t, "a meshi without Cluster API", 2*time.Minute, func() error {
		select {
		case <-p.done:
			t.Fatalf("meshi has ended with the code %d", p.cmd.ProcessState.ExitCode())
		default:
		}
		if code, body, err := get(p.api+"/api/v1/info", ""); err != nil || code != http.StatusOK {
			return fmt.Errorf("info: %d %s %w", code, body, err)
		}
		if !strings.Contains(p.log.String(), waits) {
			return errors.New("the log does not say that it waits")
		}
		return nil
	})

	listed := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "clusters", Name: "first"}}
	other := &v1alpha1.MeshiCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "elsewhere", Name: "first"}}
	for _, mc := range []*v1alpha1.MeshiCluster{listed, other} {
		if err := c.Create(t.Context(), mc); err != nil {
			t.Fatal(err)
		}
	}
	createClusterAPI(t, c)
	waitFor(t, "the MeshiCluster of the listed namespace", 3*time.Minute, func() error {
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(listed), listed); err != nil {
			return err
		}
		if ready := meta.FindStatusCondition(listed.Status.Conditions, v1alpha1.ConditionReady); ready == nil || ready.Reason != v1alpha1.ReasonWaitingForCluster {
			return fmt.Errorf("its status is %+v", listed.Status)
		}
		return nil
	})
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(other), other); err != nil || len(other.Status.Conditions) > 0 {
		t.Errorf("the MeshiCluster of another namespace: %+v, %v", other.Status, err)
	}
	if n := strings.Count(p.log.String(), waits); n != 1 {
		t.Errorf("the log says %d times that meshi waits", n)
	}
	if n := strings.Count(p.log.String(), starts); n != 1 {
		t.Errorf("the log says %d times that the controllers start", n)
	}
	p.stop()
}
