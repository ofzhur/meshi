// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package ispclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
)

// TestCheck: Options.Check is asked before a call, and before every request of
// one that has several. Once it fails, nothing reaches the ISP any more, also
// in the middle of a call.
func TestCheck(t *testing.T) {
	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")
	srv := httptest.NewServer(robot)
	defer srv.Close()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "main-credentials"},
		Data:       map[string][]byte{"login": []byte("#ws+meshitest"), "password": []byte("robot-password"), "url": []byte(srv.URL)},
	}
	over := errors.New("this one is over")
	for _, own := range []*http.Client{nil, {}, srv.Client()} {
		allowed := 1000
		cache := New(fake.NewClientBuilder().WithScheme(scheme(t)).WithObjects(secret).Build(), Options{HTTPClient: own, Check: func() error {
			if allowed == 0 {
				return over
			}
			allowed--
			return nil
		}})
		a, err := cache.Get(context.Background(), account(v1alpha1.ProviderHetznerRobot, "main-credentials"))
		if err != nil {
			t.Fatal(err)
		}
		reboot := func() error {
			return a.Do(context.Background(), func(ctx context.Context) error {
				return a.Provider.(provider.Power).Reboot(ctx, provider.Machine{ID: strconv.Itoa(fakehetzner.RobotWorker1)}, provider.RebootSoft)
			})
		}
		robot.ResetRequests()
		if err := reboot(); err != nil {
			t.Fatal(err)
		}
		requests := robot.TotalRequests()
		if asked := 1000 - allowed; requests < 2 || asked != requests+1 {
			t.Errorf("Check was asked %d times for a call of %d requests", asked, requests)
		}
		before := len(robot.Resets(fakehetzner.RobotWorker1))
		for allowed = range requests { // the last one is the reboot itself
			left := allowed
			robot.ResetRequests()
			if err := reboot(); err == nil || !strings.Contains(err.Error(), over.Error()) {
				t.Errorf("a call after %d questions: %v", left, err)
			}
			if got := robot.TotalRequests(); got != max(0, left-1) {
				t.Errorf("%d requests went out after %d questions", got, left)
			}
			allowed = 0
		}
		if got := len(robot.Resets(fakehetzner.RobotWorker1)); got != before {
			t.Errorf("%d reboots went out that must not", got-before)
		}
	}
}
