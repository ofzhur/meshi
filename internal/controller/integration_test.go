// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
	"github.com/ofzhur/meshi/internal/ispclient"
	"github.com/ofzhur/meshi/internal/secrets"
)

// cond checks a condition's status and reason.
func cond(conds []metav1.Condition, typ string, status metav1.ConditionStatus, reason string) error {
	c := meta.FindStatusCondition(conds, typ)
	switch {
	case c == nil:
		return fmt.Errorf("no %s condition", typ)
	case c.Status != status || (reason != "" && c.Reason != reason):
		return fmt.Errorf("%s is %s/%s (%s), want %s/%s", typ, c.Status, c.Reason, c.Message, status, reason)
	}
	return nil
}

func robotHost(id int) string { return v1alpha1.HostName("robot-main", strconv.Itoa(id)) }
func cloudHost(id int) string { return v1alpha1.HostName("cloud-main", strconv.Itoa(id)) }

func TestRobotAccountSync(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	// (the API server refuses hostLabels under meshi's domain;
	// TestHostLabels covers the sync worker's own check)
	robot := s.robotAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) {
		a.Spec.HostLabels = map[string]string{"team": "platform"}
	})

	acct := s.waitAccount(t, ns, "robot-main", "synced", func(a *v1alpha1.MeshiAccount) error {
		if err := cond(a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionTrue, ReasonProviderReady); err != nil {
			return err
		}
		if err := cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced); err != nil {
			return err
		}
		if a.Status.Hosts != 10 {
			return fmt.Errorf("hosts %d", a.Status.Hosts)
		}
		return nil
	})
	for _, c := range []string{"inventory", "describe", "hardware", "power"} {
		if !slices.Contains(acct.Status.Capabilities, c) {
			t.Errorf("capabilities %v lack %s", acct.Status.Capabilities, c)
		}
	}
	if acct.Status.LastSyncTime == nil || acct.Status.LastSyncError != "" || acct.Status.ObservedGeneration != acct.Generation {
		t.Errorf("account status %+v", acct.Status)
	}

	hosts := s.waitSettled(t, ns, "robot-main", 10)
	for _, h := range hosts {
		if h.Status.Phase != v1alpha1.HostAvailable {
			t.Errorf("host %s is %s", h.Name, h.Status.Phase)
		}
		if err := cond(h.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionTrue, ReasonListed); err != nil {
			t.Errorf("host %s: %v", h.Name, err)
		}
		if err := cond(h.Status.Conditions, v1alpha1.ConditionDescribed, metav1.ConditionTrue, ReasonDescribed); err != nil {
			t.Errorf("host %s: %v", h.Name, err)
		}
		op := h.Status.LastOperation
		if op == nil || op.Action != v1alpha1.ActionRefresh || op.State != v1alpha1.OperationSucceeded || op.RequestedBy != RequestedBy ||
			op.StartedAt == nil || op.FinishedAt == nil || op.RequestedAt == nil {
			t.Errorf("host %s: last operation %+v", h.Name, op)
		}
		owner := metav1.GetControllerOf(&h)
		if owner == nil || owner.Kind != "MeshiAccount" || owner.Name != "robot-main" || owner.UID != acct.UID {
			t.Errorf("host %s: controller %+v", h.Name, owner)
		}
	}

	w := s.waitHost(t, ns, robotHost(fakehetzner.RobotWorker1), "arch label", func(h *v1alpha1.MeshiHost) error {
		if h.Labels[v1alpha1.LabelArch] != "amd64" {
			return fmt.Errorf("labels %v", h.Labels)
		}
		return nil
	})
	wantLabels := map[string]string{
		v1alpha1.LabelAccount: "robot-main", v1alpha1.LabelProvider: "hetzner-robot", v1alpha1.LabelServerID: "2345601",
		v1alpha1.LabelKind: "bare-metal", v1alpha1.LabelLocation: "fsn1-dc14", v1alpha1.LabelProduct: "AX41-NVMe",
		v1alpha1.LabelArch: "amd64", "team": "platform",
	}
	for k, v := range wantLabels {
		if w.Labels[k] != v {
			t.Errorf("label %s = %q, want %q (labels %v)", k, w.Labels[k], v, w.Labels)
		}
	}
	st := w.Status
	if w.Spec.AccountRef.Name != "robot-main" || w.Spec.ServerID != "2345601" {
		t.Errorf("spec %+v", w.Spec)
	}
	if st.Provider.Type != "hetzner-robot" || st.Provider.ServerName != "fsn-worker-01" || st.Provider.Product != "AX41-NVMe" ||
		st.Provider.Location != "fsn1-dc14" || st.Provider.Status != "running" || st.Provider.Kind != "bare-metal" {
		t.Errorf("provider info %+v", st.Provider)
	}
	if st.Addresses.IPv4 != "192.0.2.11" || !strings.HasPrefix(st.Addresses.IPv6, "2001:db8:10:1::") {
		t.Errorf("addresses %+v", st.Addresses)
	}
	if st.Power != v1alpha1.PowerOn || st.FirstSeen == nil || st.LastSeen == nil || st.DetailsUpdated == nil {
		t.Errorf("status %+v", st)
	}
	if len(st.Details) == 0 || st.Details[0].Name != "Contract" || len(st.Details[0].Fields) == 0 {
		t.Errorf("details %+v", st.Details)
	}
	hw := st.Hardware
	if hw == nil || hw.Source != v1alpha1.HardwareSourceCatalog || hw.CPU.Model != "AMD Ryzen 5 3600" || hw.CPU.Cores != 6 ||
		hw.Memory == nil || hw.Memory.Value() != 64<<30 || len(hw.Disks) != 2 || hw.Disks[0].Type != "nvme" || hw.Arch != "amd64" {
		t.Errorf("hardware %+v", hw)
	}

	if h, _ := s.getHost(ns, robotHost(fakehetzner.RobotBuild)); h.Status.Power != v1alpha1.PowerOff || h.Status.Provider.Status != "off" {
		t.Errorf("switched-off server: power %s, status %s", h.Status.Power, h.Status.Provider.Status)
	}
	arm := s.waitHost(t, ns, robotHost(fakehetzner.RobotArm), "arm64", func(h *v1alpha1.MeshiHost) error {
		if h.Labels[v1alpha1.LabelArch] != "arm64" || h.Status.Hardware == nil || h.Status.Hardware.Arch != "arm64" {
			return fmt.Errorf("labels %v, hardware %+v", h.Labels, h.Status.Hardware)
		}
		return nil
	})
	if arm.Status.Hardware.CPU.Cores != 80 {
		t.Errorf("RX170 hardware %+v", arm.Status.Hardware)
	}
	auction, _ := s.getHost(ns, robotHost(fakehetzner.RobotAuction))
	if auction.Status.Hardware != nil || auction.Status.Phase != v1alpha1.HostAvailable ||
		!strings.Contains(auction.Status.LastOperation.Message, "does not say") {
		t.Errorf("auction server: hardware %+v, phase %s, operation %+v", auction.Status.Hardware, auction.Status.Phase, auction.Status.LastOperation)
	}
	s.waitEvent(t, ns, "robot-main", "HostsDiscovered")
	s.waitEvent(t, ns, robotHost(fakehetzner.RobotWorker1), EventOperationSucceeded)

	// a server that is gone is Missing, never deleted
	robot.RemoveServer(fakehetzner.RobotWorker2)
	acct = s.syncAndWait(t, ns, "robot-main")
	if acct.Status.Hosts != 9 {
		t.Errorf("hosts after the removal: %d", acct.Status.Hosts)
	}
	gone := s.waitHost(t, ns, robotHost(fakehetzner.RobotWorker2), "missing", func(h *v1alpha1.MeshiHost) error {
		if err := cond(h.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionFalse, ReasonNotListed); err != nil {
			return err
		}
		if h.Status.Phase != v1alpha1.HostMissing {
			return fmt.Errorf("phase %s", h.Status.Phase)
		}
		return nil
	})
	if gone.DeletionTimestamp != nil {
		t.Error("the missing host is being deleted")
	}
	s.waitEvent(t, ns, robotHost(fakehetzner.RobotWorker2), ReasonNotListed)

	// it comes back
	servers, _ := fakehetzner.DefaultRobot()
	robot.AddServer(servers[1])
	s.syncAndWait(t, ns, "robot-main")
	s.waitHost(t, ns, robotHost(fakehetzner.RobotWorker2), "listed again", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostAvailable {
			return fmt.Errorf("phase %s", h.Status.Phase)
		}
		return cond(h.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionTrue, ReasonListed)
	})

	// a server without a name in Robot has no server name: the name it
	// had is cleared, and ump's stand-in, its number, is not kept
	db := servers[2]
	if db.Number != fakehetzner.RobotDB {
		t.Fatalf("server %d is not the database server", db.Number)
	}
	db.Name = ""
	robot.AddServer(db)
	s.syncAndWait(t, ns, "robot-main")
	s.waitHost(t, ns, robotHost(fakehetzner.RobotDB), "no server name", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Provider.ServerName != "" || h.Status.Provider.Product != "AX102" {
			return fmt.Errorf("provider %+v", h.Status.Provider)
		}
		return cond(h.Status.Conditions, v1alpha1.ConditionListed, metav1.ConditionTrue, ReasonListed)
	})

	// a Missing host stored with its number as its name, as meshi kept
	// it before, loses that name at the next sync too
	robot.RemoveServer(fakehetzner.RobotWorker2)
	old := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: robotHost(fakehetzner.RobotWorker2)}}
	numberName := fmt.Sprintf(`{"status":{"provider":{"serverName":"%d"}}}`, fakehetzner.RobotWorker2)
	if err := s.c.Status().Patch(context.Background(), old, client.RawPatch(types.MergePatchType, []byte(numberName))); err != nil {
		t.Fatalf("storing the number as the name: %v", err)
	}
	s.syncAndWait(t, ns, "robot-main")
	s.waitHost(t, ns, robotHost(fakehetzner.RobotWorker2), "missing, no number as its name", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostMissing || h.Status.Provider.ServerName != "" {
			return fmt.Errorf("phase %s, provider %+v", h.Status.Phase, h.Status.Provider)
		}
		return nil
	})

	// a price and a date set by hand stay through syncs; Robot states no
	// price of its own
	s.yoursSurvivesSync(t, ns, "robot-main", robotHost(fakehetzner.RobotCI), false)

	// host labels follow the account's hostLabels; operators' labels stay
	h, _ := s.getHost(ns, robotHost(fakehetzner.RobotCI))
	h.Labels["rack"] = "r12"
	if err := s.c.Update(context.Background(), h); err != nil {
		t.Fatalf("labeling a host: %v", err)
	}
	acct, _ = s.getAccount(ns, "robot-main")
	acct.Spec.HostLabels = map[string]string{"pool": "general"}
	if err := s.c.Update(context.Background(), acct); err != nil {
		t.Fatalf("updating the account: %v", err)
	}
	s.waitHost(t, ns, robotHost(fakehetzner.RobotCI), "new host labels", func(h *v1alpha1.MeshiHost) error {
		if _, ok := h.Labels["team"]; ok || h.Labels["pool"] != "general" || h.Labels["rack"] != "r12" || h.Labels[v1alpha1.LabelAccount] != "robot-main" {
			return fmt.Errorf("labels %v", h.Labels)
		}
		return nil
	})
}

// yoursSurvivesSync sets a price and a date on a host by hand, has its
// account sync again, and checks that the sync left both as they were,
// kept the provider's price in status.price (wantISP: the provider states
// one) and did not move firstSeen: meshi never writes spec.price or
// spec.since.
func (s *testSuite) yoursSurvivesSync(t *testing.T, ns, account, host string, wantISP bool) {
	t.Helper()
	before, err := s.getHost(ns, host)
	if err != nil {
		t.Fatal(err)
	}
	patch := `{"spec":{"price":{"amount":"49.00","currency":"EUR","period":"month"},"since":"2024-03-01"}}`
	obj := &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: host}}
	if err := s.c.Patch(context.Background(), obj, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatalf("setting a price on %s: %v", host, err)
	}
	s.syncAndWait(t, ns, account)
	after, err := s.getHost(ns, host)
	if err != nil {
		t.Fatal(err)
	}
	if p := after.Spec.Price; p == nil || *p != (v1alpha1.PriceSpec{Amount: "49.00", Currency: "EUR", Period: "month"}) || after.Spec.Since != "2024-03-01" {
		t.Errorf("%s after a sync: price %+v, since %q", host, after.Spec.Price, after.Spec.Since)
	}
	if (after.Status.Price != nil) != wantISP || (wantISP && *after.Status.Price != *before.Status.Price) {
		t.Errorf("%s after a sync: status.price %+v, before %+v", host, after.Status.Price, before.Status.Price)
	}
	if before.Status.FirstSeen == nil || after.Status.FirstSeen == nil || !after.Status.FirstSeen.Equal(before.Status.FirstSeen) {
		t.Errorf("%s after a sync: firstSeen %v, before %v", host, after.Status.FirstSeen, before.Status.FirstSeen)
	}
	if got, source := v1alpha1.EffectivePrice(after); source != v1alpha1.SourceManual || got.Amount != "49.00" {
		t.Errorf("%s: effective price %+v from %q", host, got, source)
	}
}

func TestRobotPowerOperations(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	name := robotHost(fakehetzner.RobotApp)

	req := s.requestOperation(t, ns, name, v1alpha1.ActionPowerOff, false)
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.RequestedBy != "admin" || op.StartedAt == nil || op.FinishedAt == nil {
		t.Fatalf("power-off: %+v", op)
	}
	if h.Status.Power != v1alpha1.PowerOff {
		t.Errorf("power after power-off: %s", h.Status.Power)
	}
	if srv, _ := robot.Server(fakehetzner.RobotApp); srv.Power != "shut off" {
		t.Errorf("the fake's server is %q", srv.Power)
	}

	req = s.requestOperation(t, ns, name, v1alpha1.ActionPowerOn, false)
	h = s.waitOperation(t, ns, name, req)
	if h.Status.LastOperation.State != v1alpha1.OperationSucceeded || h.Status.Power != v1alpha1.PowerOn {
		t.Errorf("power-on: %+v, power %s", h.Status.LastOperation, h.Status.Power)
	}

	req = s.requestOperation(t, ns, name, v1alpha1.ActionReset, false)
	h = s.waitOperation(t, ns, name, req)
	if h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("reset: %+v", h.Status.LastOperation)
	}
	if resets := robot.Resets(fakehetzner.RobotApp); len(resets) == 0 || resets[len(resets)-1] != "hw" {
		t.Errorf("resets sent: %v", resets)
	}
	s.waitEvent(t, ns, name, EventOperationStarted)

	// the history has the three operations, who asked and how they went,
	// and not meshi's own refresh
	var ops []string
	for _, e := range h.Status.History {
		if e.Type == v1alpha1.HistoryOperation {
			ops = append(ops, e.Action+" "+e.State+" "+e.By)
		}
	}
	if want := []string{"power-off Succeeded admin", "power-on Succeeded admin", "reset Succeeded admin"}; !slices.Equal(ops, want) {
		t.Errorf("operations in the history %q, want %q", ops, want)
	}
	if h.Status.History[0].Type != v1alpha1.HistoryDiscovered {
		t.Errorf("history %+v", h.Status.History)
	}
}

func TestClaimedHostRefusesPowerActions(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	name := robotHost(fakehetzner.RobotDB)

	h, _ := s.getHost(ns, name)
	h.Spec.ConsumerRef = &corev1.ObjectReference{Kind: "MeshiMachine", Namespace: ns, Name: "cluster-a-md-0-x7k2p"}
	if err := s.c.Update(context.Background(), h); err != nil {
		t.Fatalf("claiming the host: %v", err)
	}
	s.waitHost(t, ns, name, "claimed", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Phase != v1alpha1.HostClaimed || h.Status.ObservedGeneration != h.Generation {
			return fmt.Errorf("phase %s, observed %d of %d", h.Status.Phase, h.Status.ObservedGeneration, h.Generation)
		}
		return nil
	})

	req := s.requestOperation(t, ns, name, v1alpha1.ActionPowerOffHard, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "claimed") || op.StartedAt != nil {
		t.Errorf("power-off-hard without force: %+v", op)
	}
	if srv, _ := robot.Server(fakehetzner.RobotDB); srv.Power != "running" {
		t.Errorf("the refused action switched the server %q", srv.Power)
	}
	s.waitEvent(t, ns, name, EventOperationFailed)

	// a refresh is no power action
	req = s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("refresh of a claimed host: %+v", h.Status.LastOperation)
	}

	req = s.requestOperation(t, ns, name, v1alpha1.ActionPowerOffHard, true)
	h = s.waitOperation(t, ns, name, req)
	if h.Status.LastOperation.State != v1alpha1.OperationSucceeded || h.Status.Power != v1alpha1.PowerOff {
		t.Errorf("power-off-hard with force: %+v, power %s", h.Status.LastOperation, h.Status.Power)
	}
	if srv, _ := robot.Server(fakehetzner.RobotDB); srv.Power != "shut off" {
		t.Errorf("the fake's server is %q", srv.Power)
	}
	if h.Status.Phase != v1alpha1.HostClaimed {
		t.Errorf("phase %s", h.Status.Phase)
	}
}

func TestBadOperationRequests(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	name := robotHost(fakehetzner.RobotCI)

	s.annotateOperation(t, ns, name, "power off please")
	s.waitHost(t, ns, name, "garbage refused", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "cannot be run") {
			return fmt.Errorf("last operation %+v", op)
		}
		if h.Annotations[v1alpha1.AnnotationOperation] != "" {
			return fmt.Errorf("the request is still there")
		}
		return nil
	})

	s.annotateOperation(t, ns, name, `{"id":"bad-1","action":"format-disks","requestedBy":"admin","requestedAt":"2026-03-14T09:26:53Z"}`)
	s.waitHost(t, ns, name, "unknown action refused", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.ID != "bad-1" || op.Action != "format-disks" || op.State != v1alpha1.OperationFailed ||
			!strings.Contains(op.Message, "unknown action") || op.RequestedBy != "admin" {
			return fmt.Errorf("last operation %+v", op)
		}
		if h.Annotations[v1alpha1.AnnotationOperation] != "" {
			return fmt.Errorf("the request is still there")
		}
		return nil
	})

	// inspecting needs the account's inspection settings
	req := s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "no inspection settings") {
		t.Errorf("inspect without settings: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonInspectionFailed); err != nil {
		t.Error(err)
	}

	// a finished request that is put back is not run again
	before := h.Status.LastOperation.FinishedAt
	s.annotateOperation(t, ns, name, req.String())
	h = s.waitHost(t, ns, name, "old request dropped", func(h *v1alpha1.MeshiHost) error {
		if h.Annotations[v1alpha1.AnnotationOperation] != "" {
			return fmt.Errorf("the request is still there")
		}
		return nil
	})
	if !h.Status.LastOperation.FinishedAt.Equal(before) {
		t.Errorf("the finished request ran again: %+v", h.Status.LastOperation)
	}
}

func TestCloudAccountSyncAndPower(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	cloud := s.cloudAccount(t, ns, "cloud-main", nil, nil)

	s.waitAccount(t, ns, "cloud-main", "synced", func(a *v1alpha1.MeshiAccount) error {
		if a.Status.Hosts != 8 {
			return fmt.Errorf("hosts %d", a.Status.Hosts)
		}
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced)
	})
	s.waitSettled(t, ns, "cloud-main", 8)

	web, _ := s.getHost(ns, cloudHost(fakehetzner.CloudWebFSN))
	st := web.Status
	if st.Provider.Type != "hetzner-cloud" || st.Provider.Kind != "cloud" || st.Provider.Product != "cx22" || st.Provider.Location != "fsn1" ||
		st.Provider.ServerName != "web-fsn-1" || st.Provider.Labels["role"] != "web" || st.Provider.Arch != "amd64" {
		t.Errorf("provider info %+v", st.Provider)
	}
	if st.Addresses.IPv4 != "198.51.100.11" || st.Power != v1alpha1.PowerOn || st.Phase != v1alpha1.HostAvailable {
		t.Errorf("status %+v", st)
	}
	if st.Price == nil || st.Price.Currency != "EUR" || st.Price.Period != "month" || !strings.Contains(st.Price.Amount, ".") {
		t.Errorf("price %+v", st.Price)
	}
	if hw := st.Hardware; hw == nil || hw.Source != v1alpha1.HardwareSourceAPI || hw.CPU.Cores != 2 || hw.CPU.Type != "shared" ||
		hw.Memory == nil || hw.Memory.Value() != 4<<30 || len(hw.Disks) != 1 {
		t.Errorf("hardware %+v", hw)
	}
	if web.Labels[v1alpha1.LabelKind] != "cloud" || web.Labels[v1alpha1.LabelLocation] != "fsn1" || web.Labels[v1alpha1.LabelArch] != "amd64" {
		t.Errorf("labels %v", web.Labels)
	}
	if h, _ := s.getHost(ns, cloudHost(fakehetzner.CloudArm)); h.Labels[v1alpha1.LabelArch] != "arm64" || h.Status.Hardware.Arch != "arm64" {
		t.Errorf("arm server: labels %v, hardware %+v", h.Labels, h.Status.Hardware)
	}
	if h, _ := s.getHost(ns, cloudHost(fakehetzner.CloudStaging)); h.Status.Power != v1alpha1.PowerOff {
		t.Errorf("staging power %s", h.Status.Power)
	}

	name := cloudHost(fakehetzner.CloudWebFSN)
	req := s.requestOperation(t, ns, name, v1alpha1.ActionPowerOff, false)
	h := s.waitOperation(t, ns, name, req)
	if h.Status.LastOperation.State != v1alpha1.OperationSucceeded || h.Status.Power != v1alpha1.PowerOff || h.Status.Provider.Status != "off" {
		t.Fatalf("power-off: %+v, power %s, status %s", h.Status.LastOperation, h.Status.Power, h.Status.Provider.Status)
	}
	if srv, _ := cloud.Server(fakehetzner.CloudWebFSN); srv.Status != "off" {
		t.Errorf("the fake's server is %q", srv.Status)
	}
	req = s.requestOperation(t, ns, name, v1alpha1.ActionPowerOn, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.Power != v1alpha1.PowerOn {
		t.Errorf("power-on: %+v, power %s", h.Status.LastOperation, h.Status.Power)
	}
	req = s.requestOperation(t, ns, name, v1alpha1.ActionReboot, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.LastOperation.State != v1alpha1.OperationSucceeded {
		t.Errorf("reboot: %+v", h.Status.LastOperation)
	}

	// a price and a date set by hand stay through syncs, next to the
	// ISP's price
	s.yoursSurvivesSync(t, ns, "cloud-main", cloudHost(fakehetzner.CloudStaging), true)

	// a failing provider action fails the operation with the provider's error
	cloud.FailNextAction(fakehetzner.CloudWebFSN, "action_failed", "the server is locked by a running action")
	req = s.requestOperation(t, ns, name, v1alpha1.ActionReboot, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "locked") {
		t.Errorf("failed reboot: %+v", op)
	}
}

func TestAccountCredentialProblems(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)

	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")
	srv := newServer(t, robot)
	s.secret(t, ns, "wrong-credentials", map[string]string{"login": "#ws+meshitest", "password": "not-the-password", "url": srv})
	s.account(t, ns, "robot-wrong", "hetzner-robot", "wrong-credentials", nil)
	s.waitAccount(t, ns, "robot-wrong", "authentication failed", func(a *v1alpha1.MeshiAccount) error {
		if err := cond(a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionFalse, ReasonAuthenticationFailed); err != nil {
			return err
		}
		if err := cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonAuthenticationFailed); err != nil {
			return err
		}
		ready := meta.FindStatusCondition(a.Status.Conditions, v1alpha1.ConditionReady)
		if !strings.Contains(ready.Message, "wrong-credentials") || a.Status.LastSyncError == "" {
			return fmt.Errorf("ready message %q, last error %q", ready.Message, a.Status.LastSyncError)
		}
		return nil
	})
	if hosts, _ := s.hosts(ns, "robot-wrong"); len(hosts) != 0 {
		t.Errorf("%d hosts of an account with wrong credentials", len(hosts))
	}

	// the right password, and a sync asked for: the provider is rebuilt
	s.updateSecret(t, ns, "wrong-credentials", map[string]string{"login": "#ws+meshitest", "password": "robot-password", "url": srv})
	s.syncAndWait(t, ns, "robot-wrong")
	s.waitAccount(t, ns, "robot-wrong", "ready", func(a *v1alpha1.MeshiAccount) error {
		if err := cond(a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionTrue, ReasonProviderReady); err != nil {
			return err
		}
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionTrue, ReasonSynced)
	})

	s.account(t, ns, "robot-nosecret", "hetzner-robot", "does-not-exist", nil)
	s.waitAccount(t, ns, "robot-nosecret", "secret not found", func(a *v1alpha1.MeshiAccount) error {
		if err := cond(a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionFalse, "SecretNotFound"); err != nil {
			return err
		}
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonProviderNotReady)
	})

	s.secret(t, ns, "half-credentials", map[string]string{"login": "#ws+meshitest"})
	s.account(t, ns, "robot-half", "hetzner-robot", "half-credentials", nil)
	s.waitAccount(t, ns, "robot-half", "invalid secret", func(a *v1alpha1.MeshiAccount) error {
		if err := cond(a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionFalse, "InvalidSecret"); err != nil {
			return err
		}
		if c := meta.FindStatusCondition(a.Status.Conditions, v1alpha1.ConditionReady); !strings.Contains(c.Message, "missing password") {
			return fmt.Errorf("message %q", c.Message)
		}
		return nil
	})
	s.waitEvent(t, ns, "robot-half", "InvalidSecret")
}

func TestRateLimitedSync(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := fakehetzner.NewDefaultRobot("#ws+meshitest", "robot-password")
	robot.RateLimit("/server", 0)
	srv := newServer(t, robot)
	s.secret(t, ns, "robot-main-credentials", map[string]string{"login": "#ws+meshitest", "password": "robot-password", "url": srv})
	s.account(t, ns, "robot-main", "hetzner-robot", "robot-main-credentials", nil)
	s.waitAccount(t, ns, "robot-main", "rate limited", func(a *v1alpha1.MeshiAccount) error {
		if err := cond(a.Status.Conditions, v1alpha1.ConditionReady, metav1.ConditionTrue, ReasonProviderReady); err != nil {
			return err
		}
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonRateLimited)
	})

	robot.ClearFailures()
	s.syncAndWait(t, ns, "robot-main")
	s.waitSettled(t, ns, "robot-main", 10)

	// a rate-limited operation waits instead of failing
	robot.RateLimit("/server/*", 0)
	name := robotHost(fakehetzner.RobotCI)
	req := s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	s.waitHost(t, ns, name, "refresh waits", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.ID != req.ID || op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "rate limit") {
			return fmt.Errorf("last operation %+v", op)
		}
		if h.Annotations[v1alpha1.AnnotationOperation] == "" {
			return fmt.Errorf("the waiting request was removed")
		}
		return nil
	})
}

func TestPausedAccount(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := s.robotAccount(t, ns, "robot-main", func(a *v1alpha1.MeshiAccount) { a.Spec.Paused = true })
	s.waitAccount(t, ns, "robot-main", "paused", func(a *v1alpha1.MeshiAccount) error {
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonPaused)
	})
	if robot.TotalRequests() != 0 {
		t.Errorf("a paused account made %d requests", robot.TotalRequests())
	}
	if hosts, _ := s.hosts(ns, "robot-main"); len(hosts) != 0 {
		t.Errorf("%d hosts of a paused account", len(hosts))
	}

	setPaused := func(paused bool) {
		t.Helper()
		acct, err := s.getAccount(ns, "robot-main")
		if err != nil {
			t.Fatal(err)
		}
		acct.Spec.Paused = paused
		if err := s.c.Update(context.Background(), acct); err != nil {
			t.Fatalf("pausing %v: %v", paused, err)
		}
	}
	setPaused(false)
	s.waitSettled(t, ns, "robot-main", 10)

	setPaused(true)
	s.waitAccount(t, ns, "robot-main", "paused again", func(a *v1alpha1.MeshiAccount) error {
		return cond(a.Status.Conditions, v1alpha1.ConditionSynced, metav1.ConditionFalse, ReasonPaused)
	})
	name := robotHost(fakehetzner.RobotWorker1)
	req := s.requestOperation(t, ns, name, v1alpha1.ActionPowerOff, false)
	s.waitHost(t, ns, name, "operation waits", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.ID != req.ID || op.State != v1alpha1.OperationPending || !strings.Contains(op.Message, "paused") {
			return fmt.Errorf("last operation %+v", op)
		}
		return nil
	})
	if srv, _ := robot.Server(fakehetzner.RobotWorker1); srv.Power != "running" {
		t.Errorf("the operation ran on a paused account: %q", srv.Power)
	}
	s.waitEvent(t, ns, name, EventOperationWaiting)

	setPaused(false)
	h := s.waitOperation(t, ns, name, req)
	if h.Status.LastOperation.State != v1alpha1.OperationSucceeded || h.Status.Power != v1alpha1.PowerOff {
		t.Errorf("after resuming: %+v, power %s", h.Status.LastOperation, h.Status.Power)
	}
}

func TestInspection(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	sshd, err := inspecttest.Start(inspecttest.AMDRyzenNVMe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sshd.Close() })
	s.secret(t, ns, "inspection-key", map[string]string{v1alpha1.SSHPrivateKey: string(sshd.ClientKeyPEM)})

	// one cloud server whose address is the test's SSH server
	servers := []fakehetzner.CloudServer{{
		ID: 52000001, Name: "inspect-me", Type: "cpx31", Location: "nbg1", IPv4: sshd.Host, IPv6Net: "2001:db8:c2:1::/64", Image: "ubuntu-24.04",
	}}
	s.cloudAccount(t, ns, "cloud-main", servers, func(a *v1alpha1.MeshiAccount) {
		a.Spec.Inspection = &v1alpha1.InspectionSpec{
			SSHKeyRef: &v1alpha1.SecretReference{Name: "inspection-key"}, User: "root", Port: int32(sshd.Port), Auto: true,
		}
	})
	s.waitSettled(t, ns, "cloud-main", 1)
	name := cloudHost(52000001)

	// the sync after the refresh asks for an inspection by itself
	s.syncAndWait(t, ns, "cloud-main")
	h := s.waitHost(t, ns, name, "inspected", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.Action != v1alpha1.ActionInspect || !isFinal(op.State) {
			return fmt.Errorf("last operation %+v", op)
		}
		return nil
	})
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationSucceeded || op.RequestedBy != RequestedBy {
		t.Fatalf("inspection: %+v", op)
	}
	hw := h.Status.Hardware
	if hw == nil || hw.Source != v1alpha1.HardwareSourceSSH || hw.CPU.Model != "AMD Ryzen 5 3600 6-Core Processor" || hw.CPU.Cores != 6 ||
		hw.CPU.Threads != 12 || len(hw.Disks) != 2 || hw.Disks[0].Name != "nvme0n1" || len(hw.NICs) == 0 || hw.CollectedAt == nil {
		t.Errorf("hardware %+v", hw)
	}
	// the DMI facts, the firmware and the disks' WWN and firmware
	// revision; an inspection checks no BMC and no disk's health
	wantDMI := &v1alpha1.HostDMI{
		SystemUUID:  "a1b2c3d4-0000-1000-8000-d05099000001",
		BoardVendor: "ASRockRack", BoardProduct: "X470D4U", BoardSerial: "M80-C1000100001",
		BIOSVendor: "American Megatrends Inc.", BIOSVersion: "P4.30", BIOSDate: "09/27/2021",
	}
	newFacts := func(hw *v1alpha1.HostHardware) error {
		switch {
		case hw == nil:
			return errors.New("no hardware")
		case !reflect.DeepEqual(hw.DMI, wantDMI):
			return fmt.Errorf("dmi %+v", hw.DMI)
		case hw.Firmware != v1alpha1.FirmwareBIOS, hw.BMC != nil:
			return fmt.Errorf("firmware %q, bmc %+v", hw.Firmware, hw.BMC)
		case len(hw.Disks) != 2 || hw.Disks[0].WWN != "eui.002538b111b00001" || hw.Disks[0].FirmwareRevision != "GXA7801Q" || hw.Disks[0].Health != "":
			return fmt.Errorf("disks %+v", hw.Disks)
		}
		return nil
	}
	if err := newFacts(hw); err != nil {
		t.Error(err)
	}
	if in := h.Status.Inspection; in == nil || in.HostKey != sshd.HostKeyFingerprint() || in.LastInspected == nil || in.LastError != "" {
		t.Errorf("inspection %+v", in)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionTrue, ReasonInspected); err != nil {
		t.Error(err)
	}

	// a refresh keeps the inspection's hardware, the new facts with it
	req := s.requestOperation(t, ns, name, v1alpha1.ActionRefresh, false)
	if h = s.waitOperation(t, ns, name, req); h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH {
		t.Errorf("hardware after a refresh: %+v", h.Status.Hardware)
	}
	if err := newFacts(h.Status.Hardware); err != nil {
		t.Errorf("after a refresh: %v", err)
	}
	// no further automatic inspection once one went through
	s.syncAndWait(t, ns, "cloud-main")
	if h, _ = s.getHost(ns, name); h.Annotations[v1alpha1.AnnotationOperation] != "" {
		t.Errorf("another inspection was asked for: %s", h.Annotations[v1alpha1.AnnotationOperation])
	}

	// a server that answers with another host key is refused
	known := sshd.HostKeyFingerprint()
	if err := sshd.RotateHostKey(); err != nil {
		t.Fatal(err)
	}
	commands := len(sshd.Commands())
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "host key") {
		t.Errorf("inspection with another host key: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ReasonHostKeyMismatch); err != nil {
		t.Error(err)
	}
	if in := h.Status.Inspection; in.HostKey != known || in.LastError == "" {
		t.Errorf("inspection %+v", in)
	}
	if h.Status.Hardware.Source != v1alpha1.HardwareSourceSSH {
		t.Errorf("hardware lost: %+v", h.Status.Hardware)
	}
	if len(sshd.Commands()) != commands {
		t.Error("a command ran on the server with the wrong host key")
	}

	// a key Secret that meshi writes for itself is refused before any login
	var sec corev1.Secret
	if err := s.c.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: "inspection-key"}, &sec); err != nil {
		t.Fatal(err)
	}
	sec.Labels = map[string]string{secrets.LabelSystemSecret: secrets.SystemSecretValue}
	if err := s.c.Update(context.Background(), &sec); err != nil {
		t.Fatal(err)
	}
	req = s.requestOperation(t, ns, name, v1alpha1.ActionInspect, false)
	h = s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "system-secret") {
		t.Errorf("inspection with a system Secret: %+v", op)
	}
	if err := cond(h.Status.Conditions, v1alpha1.ConditionInspected, metav1.ConditionFalse, ispclient.ReasonSecretNotAllowed); err != nil {
		t.Error(err)
	}
	if len(sshd.Commands()) != commands {
		t.Error("a command ran on the server with a system Secret's key")
	}
}

// TestInterruptedOperations: a reboot or reset that was Running when
// meshi stopped is not sent again (the provider may have received it);
// an operation whose request was removed before it finished is closed.
func TestInterruptedOperations(t *testing.T) {
	s := needSuite(t)
	ns := s.namespace(t)
	robot := s.robotAccount(t, ns, "robot-main", nil)
	s.waitSettled(t, ns, "robot-main", 10)
	ctx := context.Background()
	setLastOperation := func(name string, op v1alpha1.OperationStatus, power v1alpha1.PowerState) {
		t.Helper()
		h, err := s.getHost(ns, name)
		if err != nil {
			t.Fatal(err)
		}
		h.Status.LastOperation = &op
		if power != "" {
			h.Status.Power = power
		}
		if err := s.c.Status().Update(ctx, h); err != nil {
			t.Fatalf("writing the last operation of %s: %v", name, err)
		}
	}

	// a reset that was Running when meshi stopped: its request is still
	// there, the new leader finds it
	name := robotHost(fakehetzner.RobotApp)
	started := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	req := v1alpha1.OperationRequest{ID: "interrupted-reset", Action: v1alpha1.ActionReset, RequestedBy: "admin", RequestedAt: started.Time}
	setLastOperation(name, v1alpha1.OperationStatus{ID: req.ID, Action: req.Action, State: v1alpha1.OperationRunning, RequestedBy: "admin", StartedAt: &started}, "")
	resets := len(robot.Resets(fakehetzner.RobotApp))
	s.annotateOperation(t, ns, name, req.String())
	h := s.waitOperation(t, ns, name, req)
	if op := h.Status.LastOperation; op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "interrupted") ||
		op.StartedAt == nil || !op.StartedAt.Equal(&started) || op.FinishedAt == nil {
		t.Errorf("interrupted reset: %+v", op)
	}
	if got := robot.Resets(fakehetzner.RobotApp); len(got) != resets {
		t.Errorf("the interrupted reset was sent again: %v", got)
	}

	// a power-off that was Running when meshi stopped, whose request
	// was removed before meshi came back: closed, and the listing's
	// power is taken again
	name = robotHost(fakehetzner.RobotWorker1)
	started = metav1.NewTime(time.Now().Add(-OperationTimeout - time.Minute).Truncate(time.Second))
	setLastOperation(name, v1alpha1.OperationStatus{ID: "gone-power-off", Action: v1alpha1.ActionPowerOff, State: v1alpha1.OperationRunning, StartedAt: &started}, v1alpha1.PowerOff)
	h, _ = s.getHost(ns, name)
	h.Spec.Description = "rack 12" // any change of the host reconciles it
	if err := s.c.Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	s.waitHost(t, ns, name, "stale operation closed", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.ID != "gone-power-off" || op.State != v1alpha1.OperationFailed || op.FinishedAt == nil || !strings.Contains(op.Message, "removed") {
			return fmt.Errorf("last operation %+v", op)
		}
		return nil
	})
	s.syncAndWait(t, ns, "robot-main")
	s.waitHost(t, ns, name, "power from the listing", func(h *v1alpha1.MeshiHost) error {
		if h.Status.Power != v1alpha1.PowerOn {
			return fmt.Errorf("power %s", h.Status.Power)
		}
		return nil
	})

	// a request that waited (Pending) and was removed is closed too
	name = robotHost(fakehetzner.RobotCI)
	setLastOperation(name, v1alpha1.OperationStatus{ID: "gone-pending", Action: v1alpha1.ActionReboot, State: v1alpha1.OperationPending, Message: "waits"}, "")
	h, _ = s.getHost(ns, name)
	h.Spec.Maintenance = true
	if err := s.c.Update(ctx, h); err != nil {
		t.Fatal(err)
	}
	s.waitHost(t, ns, name, "pending operation closed", func(h *v1alpha1.MeshiHost) error {
		op := h.Status.LastOperation
		if op == nil || op.ID != "gone-pending" || op.State != v1alpha1.OperationFailed || !strings.Contains(op.Message, "removed") {
			return fmt.Errorf("last operation %+v", op)
		}
		return nil
	})
	if got := robot.Resets(fakehetzner.RobotCI); len(got) != 0 {
		t.Errorf("resets sent: %v", got)
	}
}
