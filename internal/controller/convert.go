// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"

	"github.com/ofzhur/ump/pkg/provider"

	"github.com/ofzhur/meshi/api/v1alpha1"
)

// Condition reasons.
const (
	// MeshiAccount Ready; a provider that could not be built has the
	// reason of its ispclient.Error.
	ReasonProviderReady        = "ProviderReady"
	ReasonAuthenticationFailed = "AuthenticationFailed"
	// MeshiAccount Synced.
	ReasonSynced           = "Synced"
	ReasonPaused           = "Paused"
	ReasonRateLimited      = "RateLimited"
	ReasonListFailed       = "ListFailed"
	ReasonProviderNotReady = "ProviderNotReady"
	ReasonHostUpdateFailed = "HostUpdateFailed"
	ReasonNoInventory      = "NoInventory"
	// MeshiHost Listed.
	ReasonListed    = "Listed"
	ReasonNotListed = "NotListed"
	// MeshiHost Described.
	ReasonDescribed      = "Described"
	ReasonDescribeFailed = "DescribeFailed"
	// MeshiHost Inspected.
	ReasonInspected        = "Inspected"
	ReasonInspectionFailed = "InspectionFailed"
	ReasonHostKeyMismatch  = "HostKeyMismatch"
	// ReasonHostKeyUnknown: the account has only a password, and no
	// host key is recorded for the server to send it to.
	ReasonHostKeyUnknown = "HostKeyUnknown"
	// ReasonLoginRefused: the server refused the key, the password or
	// both, or takes none of the ways the account has.
	ReasonLoginRefused = "LoginRefused"
)

// systemLabelKeys are the labels the sync worker owns on a host.
var systemLabelKeys = []string{
	v1alpha1.LabelAccount, v1alpha1.LabelProvider, v1alpha1.LabelServerID, v1alpha1.LabelKind,
	v1alpha1.LabelLocation, v1alpha1.LabelProduct, v1alpha1.LabelArch,
}

// systemLabels are a host's system labels from its account and the
// listing's machine; arch is the machine's, or the host's hardware's
// where the listing does not say. Empty values are left out.
func systemLabels(acct *v1alpha1.MeshiAccount, m provider.Machine, arch string) map[string]string {
	all := map[string]string{
		v1alpha1.LabelAccount:  v1alpha1.LabelValue(acct.Name),
		v1alpha1.LabelProvider: v1alpha1.LabelValue(string(acct.Spec.Type)),
		v1alpha1.LabelServerID: v1alpha1.LabelValue(m.ID),
		v1alpha1.LabelKind:     v1alpha1.LabelValue(string(m.Kind)),
		v1alpha1.LabelLocation: v1alpha1.LabelValue(m.Location),
		v1alpha1.LabelProduct:  v1alpha1.LabelValue(m.Product),
		v1alpha1.LabelArch:     v1alpha1.LabelValue(arch),
	}
	for k, v := range all {
		if v == "" {
			delete(all, k)
		}
	}
	return all
}

// hostLabels computes a host's labels: current with the system labels
// set (and removed where empty), the account's hostLabels set (never
// over a system label, never invalid ones), and those of applied (the
// keys an earlier sync put from hostLabels) the account no longer has,
// or has with a value that is not valid, removed. It returns the labels
// and the keys now applied from hostLabels, sorted and comma-separated.
func hostLabels(current map[string]string, acct *v1alpha1.MeshiAccount, m provider.Machine, arch, applied string) (map[string]string, string) {
	out := make(map[string]string, len(current)+len(systemLabelKeys)+len(acct.Spec.HostLabels))
	for k, v := range current {
		out[k] = v
	}
	for _, k := range strings.Split(applied, ",") {
		if k == "" || v1alpha1.IsSystemLabel(k) {
			continue
		}
		if v, still := acct.Spec.HostLabels[k]; !still || !validLabel(k, v) {
			delete(out, k)
		}
	}
	var keys []string
	for k, v := range acct.Spec.HostLabels {
		if v1alpha1.IsSystemLabel(k) || !validLabel(k, v) {
			continue
		}
		out[k] = v
		keys = append(keys, k)
	}
	for _, k := range systemLabelKeys {
		delete(out, k)
	}
	for k, v := range systemLabels(acct, m, arch) {
		out[k] = v
	}
	sort.Strings(keys)
	return out, strings.Join(keys, ",")
}

// powerFromStatus is a host's power from its listing's status: running
// is on, off is off, anything else unknown.
func powerFromStatus(status string) v1alpha1.PowerState {
	switch status {
	case "running":
		return v1alpha1.PowerOn
	case "off":
		return v1alpha1.PowerOff
	}
	return v1alpha1.PowerUnknown
}

// powerReadSince says whether a power operation of the host is running,
// or went through since a listing that started at listedAt (to the
// second, as status times are kept): its reading of the power is then
// newer than the listing's. One recorded as Running for longer than an
// operation may run is a record a meshi that stopped mid-operation left,
// and counts as none.
func powerReadSince(h *v1alpha1.MeshiHost, listedAt time.Time) bool {
	op := h.Status.LastOperation
	if op == nil || !v1alpha1.IsPowerAction(op.Action) {
		return false
	}
	switch op.State {
	case v1alpha1.OperationRunning:
		return op.StartedAt != nil && listedAt.Before(op.StartedAt.Add(OperationTimeout))
	case v1alpha1.OperationSucceeded:
		return op.FinishedAt != nil && !op.FinishedAt.Time.Before(listedAt.Truncate(time.Second))
	}
	return false
}

// priceFrom converts ump's price; the amount has at least two decimals.
func priceFrom(p *provider.Price) *v1alpha1.Price {
	if p == nil {
		return nil
	}
	return &v1alpha1.Price{Amount: v1alpha1.FormatAmount(p.Amount), Currency: p.Currency, Period: p.Period}
}

// hardwareFromProvider converts ump's hardware facts: memory 1024-based,
// disks 1000-based, as ump reports them.
func hardwareFromProvider(hw *provider.Hardware, now time.Time) *v1alpha1.HostHardware {
	source := v1alpha1.HardwareSourceAPI
	if hw.Source == provider.HardwareFromCatalog {
		source = v1alpha1.HardwareSourceCatalog
	}
	at := metav1.NewTime(now)
	out := &v1alpha1.HostHardware{
		Source:      source,
		Arch:        hw.Arch,
		CPU:         v1alpha1.HostCPU{Model: hw.CPU.Model, Cores: int32(hw.CPU.Cores), Threads: int32(hw.CPU.Threads), Type: hw.CPU.Type},
		Description: append([]string(nil), hw.Description...),
		CollectedAt: &at,
	}
	if hw.Memory > 0 {
		out.Memory = resource.NewQuantity(int64(hw.Memory), resource.BinarySI)
	}
	for _, d := range hw.Disks {
		out.Disks = append(out.Disks, v1alpha1.HostDisk{Size: *resource.NewQuantity(int64(d.Size), resource.DecimalSI), Type: d.Type})
	}
	return out
}

// sourceRank orders the hardware sources by precedence.
func sourceRank(source string) int {
	switch source {
	case v1alpha1.HardwareSourceSSH:
		return 3
	case v1alpha1.HardwareSourceAPI:
		return 2
	case v1alpha1.HardwareSourceCatalog:
		return 1
	}
	return 0
}

// mergeHardware is the hardware a host keeps when a refresh read next:
// next, unless what it has comes from a source of higher precedence.
func mergeHardware(current, next *v1alpha1.HostHardware) *v1alpha1.HostHardware {
	if current != nil && sourceRank(current.Source) > sourceRank(next.Source) {
		return current
	}
	return next
}

// renderValue renders one of ump's detail values as text.
func renderValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "yes"
		}
		return "no"
	case provider.Bytes:
		return x.String()
	case []string:
		return strings.Join(x, ", ")
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case fmt.Stringer:
		return x.String()
	}
	return fmt.Sprint(v)
}

// renderSections converts ump's describe sections.
func renderSections(sections []provider.Section) []v1alpha1.DetailSection {
	out := make([]v1alpha1.DetailSection, 0, len(sections))
	for _, s := range sections {
		ds := v1alpha1.DetailSection{Name: s.Name}
		for _, it := range s.Items {
			ds.Fields = append(ds.Fields, v1alpha1.DetailField{Key: it.Key, Label: it.DisplayLabel(), Value: renderValue(it.Value)})
		}
		out = append(out, ds)
	}
	return out
}

// isRateLimited says whether a provider refused a request for its rate
// limit: HTTP 429, or Robot's RATE_LIMIT_EXCEEDED (with HTTP 403).
func isRateLimited(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) &&
		(apiErr.Status == http.StatusTooManyRequests || strings.EqualFold(apiErr.Code, "RATE_LIMIT_EXCEEDED"))
}

// isAuthFailure says whether a provider refused the credentials.
func isAuthFailure(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized
}

// setCondition sets a condition at now (the transition time changes only
// with the status) and says whether anything changed.
func setCondition(conds *[]metav1.Condition, typ string, status metav1.ConditionStatus, reason, message string, generation int64, now time.Time) bool {
	return meta.SetStatusCondition(conds, metav1.Condition{
		Type: typ, Status: status, Reason: reason, Message: truncate(message, 32768),
		ObservedGeneration: generation, LastTransitionTime: metav1.NewTime(now),
	})
}

// oneLine is text of a server as meshi's messages hold it: control
// characters and line breaks become spaces. People print the messages in a
// terminal, where a server could otherwise write lines that look like
// meshi's own, or send escape sequences. The facts stay as the server
// gave them: inspect looks for the account's password in those.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s)
}

// truncate cuts s to at most n bytes without splitting a character, and
// ends what it cut with "...".
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return cutBytes(s, n-3) + "..."
}

// newOperationID returns a new random operation ID.
func newOperationID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// operationRequest is a request the controllers ask for themselves.
func operationRequest(action string, now time.Time) v1alpha1.OperationRequest {
	return v1alpha1.OperationRequest{ID: newOperationID(), Action: action, RequestedBy: RequestedBy, RequestedAt: now.UTC()}
}

// lastInspectionFailure is when the last inspection of a host failed;
// zero when it did not.
func lastInspectionFailure(h *v1alpha1.MeshiHost) time.Time {
	if op := h.Status.LastOperation; op != nil && op.Action == v1alpha1.ActionInspect && op.State == v1alpha1.OperationFailed && op.FinishedAt != nil {
		return op.FinishedAt.Time
	}
	if c := meta.FindStatusCondition(h.Status.Conditions, v1alpha1.ConditionInspected); c != nil && c.Status == metav1.ConditionFalse {
		return c.LastTransitionTime.Time
	}
	return time.Time{}
}

// inspectionDue says whether the sync worker asks for an automatic
// inspection of a host: it is listed, on, has an IPv4 address and its
// details were read, no inspection read its hardware yet, it has no
// operation requested or under way (v1alpha1.OperationActive: a cleanup
// too), it is not claimed (a cluster's machine need not take meshi's
// key), held (somebody left the server alone) nor archived, its server was
// not there before (leftToPerson: a person looks first), it does not wait
// for its acquisition (which logs in and reads the hardware itself), its
// system has SSH as far as meshi knows, and its last inspection did not fail
// within InspectionRetry.
func inspectionDue(h *v1alpha1.MeshiHost, now time.Time) bool {
	switch {
	case h.Status.Power != v1alpha1.PowerOn, h.Status.Addresses.IPv4 == "", h.Status.DetailsUpdated == nil,
		h.Spec.ConsumerRef != nil, v1alpha1.IsHeld(h), isArchived(h), leftToPerson(h), v1alpha1.AwaitsAcquisition(h), v1alpha1.OperationActive(h),
		v1alpha1.RunsWithoutSSH(h),
		h.Status.Hardware != nil && h.Status.Hardware.Source == v1alpha1.HardwareSourceSSH,
		meta.IsStatusConditionFalse(h.Status.Conditions, v1alpha1.ConditionListed):
		return false
	}
	failed := lastInspectionFailure(h)
	return failed.IsZero() || now.Sub(failed) >= InspectionRetry
}

// hardwareSummary says what an inspection found, in a line.
func hardwareSummary(hw *v1alpha1.HostHardware) string {
	var parts []string
	if hw.CPU.Model != "" {
		parts = append(parts, hw.CPU.Model)
	}
	if hw.CPU.Cores > 0 {
		parts = append(parts, fmt.Sprintf("%d cores", hw.CPU.Cores))
	}
	if hw.Memory != nil {
		parts = append(parts, provider.Bytes(hw.Memory.Value()).String()+" RAM")
	}
	if len(hw.Disks) == 1 {
		parts = append(parts, "1 disk")
	} else {
		parts = append(parts, fmt.Sprintf("%d disks", len(hw.Disks)))
	}
	return strings.Join(parts, ", ")
}

// recordEvent records a Kubernetes event, its note cut to what the
// events API takes (1 kB).
func recordEvent(rec events.EventRecorder, regarding, related runtime.Object, typ, reason, action, note string, args ...any) {
	if rec == nil {
		return
	}
	rec.Eventf(regarding, related, typ, reason, action, "%s", truncate(fmt.Sprintf(note, args...), 1000))
}
