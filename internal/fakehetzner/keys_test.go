// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"context"
	"testing"

	"github.com/ofzhur/ump/pkg/provider"
)

// TestKeys puts keys to the fakes and takes them away as a person does, and
// ump finds and registers them: the same key is found by its fingerprint,
// whatever its name.
func TestKeys(t *testing.T) {
	robot, cloud := NewRobot("u", "p", nil, nil), NewCloud("tok", nil)
	for _, isp := range []struct {
		name     string
		put      func(name, line string) error
		remove   func(fingerprint string) bool
		keys     func() map[string]string
		provider provider.Provider
		oneName  bool // a second key with the same name is refused
	}{
		{"robot", robot.PutKey, robot.RemoveKey, robot.Keys, robotProvider(t, robot, "u", "p"), false},
		{"cloud", cloud.PutKey, cloud.RemoveKey, cloud.Keys, cloudProvider(t, cloud, "tok"), true},
	} {
		t.Run(isp.name, func(t *testing.T) {
			first, second := testKey(t), testKey(t)
			if err := isp.put("ops laptop", first.Data); err != nil {
				t.Fatal(err)
			}
			if err := isp.put("other", first.Data); err == nil {
				t.Error("the same key is there twice")
			}
			if err := isp.put("broken", "ssh-ed25519 nothing"); err == nil {
				t.Error("a line that is no key was taken")
			}
			if err := isp.put("ops laptop", second.Data); (err != nil) != isp.oneName {
				t.Errorf("a second key with one name: %v", err)
			}
			isp.remove(second.Fingerprint)
			if got := isp.keys(); len(got) != 1 || got[first.Fingerprint] != "ops laptop" {
				t.Errorf("keys %v", got)
			}

			registrar := isp.provider.(provider.KeyRegistrar)
			for _, tt := range []struct {
				key  provider.PublicKey
				want provider.RegisteredKey
			}{
				{first, provider.RegisteredKey{Name: "ops laptop", Fingerprint: first.Fingerprint}},
				{second, provider.RegisteredKey{Name: second.Name, Fingerprint: second.Fingerprint, Created: true}},
				{second, provider.RegisteredKey{Name: second.Name, Fingerprint: second.Fingerprint}},
			} {
				if got, err := registrar.RegisterKey(context.Background(), tt.key); err != nil || got != tt.want {
					t.Errorf("RegisterKey: %+v, %v, want %+v", got, err, tt.want)
				}
			}
			if !isp.remove(first.Fingerprint) || isp.remove(first.Fingerprint) || len(isp.keys()) != 1 {
				t.Errorf("after one was removed: %v", isp.keys())
			}
		})
	}
}
