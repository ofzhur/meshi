// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package apiserver

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/auth/authz"
	"github.com/ofzhur/meshi/internal/inprocess"
)

// HostList is the answer of GET /api/v1/hosts.
type HostList struct {
	Items []Host `json:"items"`
	Total int    `json:"total"`
}

// hostPatch is the body of PATCH /api/v1/hosts/{namespace}/{name}.
type hostPatch struct {
	Maintenance Optional[bool]       `json:"maintenance"`
	Description Optional[string]     `json:"description"`
	Labels      map[string]*string   `json:"labels"`
	Price       Optional[priceInput] `json:"price"`
	Since       Optional[string]     `json:"since"`
}

// priceInput is a price set through the API, spec.price with the amount
// as a number.
type priceInput struct {
	Amount   *float64 `json:"amount"`
	Currency string   `json:"currency"`
	Period   string   `json:"period"`
}

// fieldManager names the API's writes to hosts in their managedFields,
// as controllers.FieldManager does for the sign-in objects.
const fieldManager = "meshi"

// maxAmount is the first amount a price may not have: the CRD takes nine
// digits before the point.
const maxAmount = 1e9

var (
	// amountPattern and currencyPattern are spec.price's patterns in the
	// CRD.
	amountPattern   = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})([.][0-9]{1,6})?$`)
	currencyPattern = regexp.MustCompile(`^[A-Z]{3}$`)
)

// checkPrice checks a price set through the API against what the CRD
// takes, and returns it as spec.price keeps it: the amount with at least
// two decimals, as the provider's prices have.
func checkPrice(p *problems, in priceInput) *v1alpha1.PriceSpec {
	out := &v1alpha1.PriceSpec{Currency: in.Currency, Period: in.Period}
	switch a := in.Amount; {
	case a == nil:
		p.add("price.amount", "is required")
	case *a < 0:
		p.add("price.amount", "must not be negative, not %v", *a)
	case *a >= maxAmount:
		p.add("price.amount", "must be less than 1000000000, not %v", *a)
	default:
		amount := *a
		if amount == 0 {
			amount = 0 // not -0
		}
		out.Amount = v1alpha1.FormatAmount(amount)
		if !amountPattern.MatchString(out.Amount) {
			p.add("price.amount", "must have at most 6 decimals, not %s", out.Amount)
		}
	}
	switch {
	case in.Currency == "":
		p.add("price.currency", "is required")
	case !currencyPattern.MatchString(in.Currency):
		p.add("price.currency", "must be three capital letters (EUR, USD), not %q", in.Currency)
	}
	if in.Period != "month" && in.Period != "hour" {
		p.add("price.period", "must be month or hour, not %q", in.Period)
	}
	return out
}

// checkSince checks a date set through the API: YYYY-MM-DD, as the CRD's
// format date takes it, and not after today. Today is the date in the
// first time zone of the day (UTC+14), so that a person's today is never
// refused.
func checkSince(p *problems, v string, now time.Time) {
	if _, err := time.Parse(v1alpha1.DateLayout, v); err != nil || len(v) != len(v1alpha1.DateLayout) {
		p.add("since", "must be a date, YYYY-MM-DD, not %q", v)
		return
	}
	if today := now.UTC().Add(14 * time.Hour).Format(v1alpha1.DateLayout); v > today {
		p.add("since", "must not be after today, not %s", v)
	}
}

// actionRequest is the body of POST .../actions.
type actionRequest struct {
	Action string `json:"action"`
	Force  bool   `json:"force"`
	// Params are the action's parameters (set-rdns: ip and name; accept
	// and hold: note); v1alpha1.CheckParams says what each action takes.
	Params map[string]string `json:"params"`
	// Confirm is the host's name, typed by the person who asks, for an
	// action that needs it (ActionInfo.Confirm: acquire-rescue); the others
	// ignore it.
	Confirm string `json:"confirm"`
	// MachineConfig is Talos's machine configuration, for an install of it.
	// It holds a cluster's secrets: it goes into its Secret and nowhere else,
	// so a request is never printed or logged.
	MachineConfig string `json:"machineConfig"`
}

// OperationAnswer is the answer of POST .../actions.
type OperationAnswer struct {
	Operation Operation `json:"operation"`
}

func hostRef(ns, name string) string { return "meshihost " + ns + "/" + name }

// principalOf is the name of the request's principal ("user:alice",
// "token:admin"), for requestedBy and log lines.
func principalOf(r *http.Request) string {
	p, _ := authz.FromContext(r.Context())
	return principalName(p)
}

func (s *Server) getHost(ctx context.Context, ns, name string) (*v1alpha1.MeshiHost, error) {
	var h v1alpha1.MeshiHost
	if err := s.opts.Client.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &h); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotFound("%s not found", hostRef(ns, name))
		}
		return nil, fmt.Errorf("reading %s: %w", hostRef(ns, name), err)
	}
	return &h, nil
}

// freshHost reads a host past the cache, after a conflict.
func (s *Server) freshHost(ctx context.Context, ns, name string) (*v1alpha1.MeshiHost, error) {
	var h v1alpha1.MeshiHost
	if err := s.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &h); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errNotFound("%s not found", hostRef(ns, name))
		}
		return nil, fmt.Errorf("reading %s: %w", hostRef(ns, name), err)
	}
	return &h, nil
}

// hostFilter is the query of GET /api/v1/hosts, past namespace and
// selector (which the list itself applies).
type hostFilter struct {
	account   string
	phases    []string
	providers []string
	locations []string
	powers    []string
	acquired  []string
	disks     []string
	rescue    []string
	q         string
}

// commaList splits a comma-separated query value; nil for none.
func commaList(v string) []string {
	var out []string
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// rescueMoveFailed is the filter rescue of the hosts whose last move to the
// rescue system did not go through (Host.MoveFailed), beside the states of
// v1alpha1.InRescueStates.
const rescueMoveFailed = "MoveFailed"

// rescueWords are the values of the filter rescue that a host has.
func rescueWords(h *Host) []string {
	var out []string
	if h.Rescue != nil {
		out = append(out, h.Rescue.State)
	}
	if h.MoveFailed != "" {
		out = append(out, rescueMoveFailed)
	}
	return out
}

// match says whether a host matches the filter. Archived hosts match
// only a phase filter that names Archived: the hosts list is of the
// inventory that counts, and the archive asks for them.
func (f *hostFilter) match(h *Host) bool {
	if f.account != "" && h.Account != f.account {
		return false
	}
	if len(f.phases) == 0 && h.Phase == string(v1alpha1.HostArchived) {
		return false
	}
	if len(f.phases) > 0 && !slices.Contains(f.phases, h.Phase) {
		return false
	}
	if len(f.providers) > 0 && !slices.Contains(f.providers, h.Provider) {
		return false
	}
	if len(f.locations) > 0 && !slices.Contains(f.locations, h.Location) {
		return false
	}
	if len(f.powers) > 0 && !slices.Contains(f.powers, h.Power) {
		return false
	}
	if len(f.acquired) > 0 && !slices.Contains(f.acquired, h.Acquisition.State) {
		return false
	}
	if len(f.disks) > 0 && !slices.ContainsFunc(disksWords(h), func(w string) bool { return slices.Contains(f.disks, w) }) {
		return false
	}
	if len(f.rescue) > 0 && !slices.ContainsFunc(rescueWords(h), func(w string) bool { return slices.Contains(f.rescue, w) }) {
		return false
	}
	if f.q != "" {
		fields := []string{h.Name, h.ServerName, h.ServerID, h.IPv4, h.IPv6, h.Product, h.Location, h.Description}
		if h.Hardware != nil {
			fields = append(fields, h.Hardware.CPU.Model)
		}
		found := false
		for _, v := range fields {
			if strings.Contains(strings.ToLower(v), f.q) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Title is what the UI names a host by: the server's name, or the
// object's name where the server's name is empty.
func (h *Host) Title() string {
	return cmp.Or(h.ServerName, h.Name)
}

// compareHosts orders hosts as the UI lists them: by namespace, then by
// title, ignoring case, then by the object's name.
func compareHosts(a, b *Host) int {
	return cmp.Or(
		strings.Compare(a.Namespace, b.Namespace),
		strings.Compare(strings.ToLower(a.Title()), strings.ToLower(b.Title())),
		strings.Compare(a.Name, b.Name),
	)
}

// handleListHosts answers the hosts of the namespaces where the
// principal holds inventory.read, filtered by the query.
func (s *Server) handleListHosts(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var opts []client.ListOption
	if sel := strings.TrimSpace(q.Get("selector")); sel != "" {
		selector, err := labels.Parse(sel)
		if err != nil {
			return errBadRequest("selector %q is not a label selector: %v", sel, err)
		}
		opts = append(opts, client.MatchingLabelsSelector{Selector: selector})
	}
	f := hostFilter{
		account:   q.Get("account"),
		phases:    commaList(q.Get("phase")),
		providers: commaList(q.Get("provider")),
		locations: commaList(q.Get("location")),
		powers:    commaList(q.Get("power")),
		acquired:  commaList(q.Get("acquisition")),
		disks:     commaList(q.Get("disks")),
		rescue:    commaList(q.Get("rescue")),
		q:         strings.ToLower(strings.TrimSpace(q.Get("q"))),
	}
	var list v1alpha1.MeshiHostList
	if err := listScope(r).list(r.Context(), s.opts.Client, &list, opts...); err != nil {
		return fmt.Errorf("listing meshihosts: %w", err)
	}
	out := HostList{Items: []Host{}}
	for i := range list.Items {
		h := NewHost(&list.Items[i])
		if f.match(&h) {
			out.Items = append(out.Items, h)
		}
	}
	sort.Slice(out.Items, func(i, j int) bool { return compareHosts(&out.Items[i], &out.Items[j]) < 0 })
	out.Total = len(out.Items)
	answers := make([]*Host, 0, len(out.Items))
	for i := range out.Items {
		answers = append(answers, &out.Items[i])
	}
	if err := s.places(r.Context(), answers...); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// hostDetail is a host's detail with its account (nil when the account
// is gone).
func (s *Server) hostDetail(ctx context.Context, h *v1alpha1.MeshiHost) (HostDetail, error) {
	var acct v1alpha1.MeshiAccount
	err := s.opts.Client.Get(ctx, types.NamespacedName{Namespace: h.Namespace, Name: h.Spec.AccountRef.Name}, &acct)
	switch {
	case apierrors.IsNotFound(err):
		return NewHostDetail(h, nil), nil
	case err != nil:
		return HostDetail{}, fmt.Errorf("reading %s of %s: %w", accountRef(h.Namespace, h.Spec.AccountRef.Name), hostRef(h.Namespace, h.Name), err)
	}
	out := NewHostDetail(h, &acct)
	if err := s.places(ctx, &out.Host); err != nil {
		return HostDetail{}, err
	}
	return out, nil
}

func (s *Server) handleGetHost(w http.ResponseWriter, r *http.Request) error {
	h, err := s.getHost(r.Context(), r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	d, err := s.hostDetail(r.Context(), h)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

func (s *Server) handlePatchHost(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in hostPatch
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	var p problems
	if in.Maintenance.Null {
		p.add("maintenance", "must be true or false")
	}
	if in.Description.HasValue() {
		checkDescription(&p, in.Description.Value)
	}
	for _, k := range sortedKeys(in.Labels) {
		checkLabelKey(&p, "labels", k)
		if v := in.Labels[k]; v != nil {
			checkLabelValue(&p, "labels", k, *v)
		}
	}
	var price *v1alpha1.PriceSpec
	if in.Price.HasValue() {
		price = checkPrice(&p, in.Price.Value)
	}
	if in.Since.HasValue() {
		checkSince(&p, in.Since.Value, s.now())
	}
	if err := p.err(); err != nil {
		return err
	}
	current, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	var newFields []string
	if in.Price.Set {
		newFields = append(newFields, "spec.price")
	}
	if in.Since.Set {
		newFields = append(newFields, "spec.since")
	}

	// A merge patch of just what the request names: labels it does not
	// name stay. Maintenance and a price or date depend on the host as it
	// is (maintenance does not apply to an archived host; an archived
	// host's record follows its price and date), so their write is locked
	// to the resourceVersion they were decided from: when the host changed
	// meanwhile, it is read again past the cache and the patch made again.
	// Labels and a description alone need no lock.
	locked := in.Maintenance.Set || in.Price.Set || in.Since.Set
	ctx, cancel := writeContext(r)
	defer cancel()
	var h *v1alpha1.MeshiHost
	attempt := 0
	err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempt > 0 {
			fresh, err := s.freshHost(ctx, ns, name)
			if err != nil {
				return err
			}
			current = fresh
		}
		attempt++
		patch, err := hostMergePatch(current, in, price)
		if err != nil {
			return err
		}
		if len(patch) == 0 {
			h = current
			return nil
		}
		if locked {
			meta, _ := patch["metadata"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
				patch["metadata"] = meta
			}
			meta["resourceVersion"] = current.ResourceVersion
		}
		data, err := json.Marshal(patch)
		if err != nil {
			return fmt.Errorf("encoding the patch of %s: %w", hostRef(ns, name), err)
		}
		// Into a new object, each time. Strict: a CRD older than meshi
		// would drop fields it does not know without a word; this way it
		// refuses them.
		h = &v1alpha1.MeshiHost{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
		return s.opts.Client.Patch(ctx, h, client.RawPatch(types.MergePatchType, data),
			client.FieldOwner(fieldManager), client.FieldValidation(metav1.FieldValidationStrict))
	})
	switch {
	case err == nil:
	case apierrors.IsNotFound(err):
		return errNotFound("%s not found", hostRef(ns, name))
	case apierrors.IsConflict(err):
		return errConflict("%s keeps changing; try again", hostRef(ns, name))
	case len(newFields) > 0 && unknownFields(err):
		return newError(http.StatusInternalServerError, CodeInternal,
			"the MeshiHost CRD in the cluster (meshihosts.%s) is older than meshi and does not know %s; upgrade meshi's CRDs (docs/install.md), then try again",
			v1alpha1.GroupVersion.Group, strings.Join(newFields, " or "))
	default:
		if _, ok := err.(*apiError); ok {
			return err
		}
		return fmt.Errorf("patching %s: %w", hostRef(ns, name), err)
	}
	if len(newFields) > 0 {
		s.opts.Log.Info("host price or date changed", "host", ns+"/"+name,
			"price", patchedValue(in.Price, priceText(price)), "since", patchedValue(in.Since, in.Since.Value), "by", principalOf(r))
	}
	d, err := s.hostDetail(ctx, h)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

// hostMergePatch is the merge patch of a PATCH request on host h: just
// what the request names, and an archived host's record when its price
// or date changes. Maintenance is refused on an archived host.
func hostMergePatch(h *v1alpha1.MeshiHost, in hostPatch, price *v1alpha1.PriceSpec) (map[string]any, error) {
	// An archived host's record may still be corrected (price, date,
	// description, labels); maintenance means nothing for it.
	if h.Spec.Archive != nil && in.Maintenance.Set {
		return nil, errConflict("%s is archived: maintenance does not apply to it; restore it first", hostRef(h.Namespace, h.Name))
	}
	patch := map[string]any{}
	if len(in.Labels) > 0 {
		lbls := map[string]any{}
		for k, v := range in.Labels {
			if v == nil {
				lbls[k] = nil
			} else {
				lbls[k] = *v
			}
		}
		patch["metadata"] = map[string]any{"labels": lbls}
	}
	spec := map[string]any{}
	if in.Maintenance.HasValue() {
		spec["maintenance"] = in.Maintenance.Value
	}
	if in.Description.Set {
		spec["description"] = in.Description.Value
	}
	// null removes spec.price and spec.since: the provider's price and
	// the date of firstSeen count again.
	if in.Price.Set {
		spec["price"] = price
	}
	if in.Since.Set {
		spec["since"] = nil
		if in.Since.HasValue() {
			spec["since"] = in.Since.Value
		}
	}
	if h.Spec.Archive != nil && (in.Price.Set || in.Since.Set) {
		spec["archive"] = archiveCorrection(h, in, price)
	}
	if len(spec) > 0 {
		patch["spec"] = spec
	}
	return patch, nil
}

// archiveCorrection is the merge patch of an archived host's
// spec.archive when its price or date is set or removed: the archive's
// price and date are the host's as it left, and a change to them now
// corrects that record.
func archiveCorrection(h *v1alpha1.MeshiHost, in hostPatch, price *v1alpha1.PriceSpec) map[string]any {
	next := h.DeepCopy()
	if in.Price.Set {
		next.Spec.Price = price
	}
	if in.Since.Set {
		next.Spec.Since = in.Since.Value
	}
	out := map[string]any{}
	if in.Price.Set {
		p, source := v1alpha1.EffectivePrice(next)
		out["price"], out["priceSource"] = nil, nil
		if p != nil {
			out["price"], out["priceSource"] = p, source
		}
	}
	if in.Since.Set {
		since, source := v1alpha1.Since(next)
		out["since"], out["sinceSource"] = nil, nil
		if since != "" {
			out["since"], out["sinceSource"] = since, source
		}
	}
	return out
}

// unknownFields says whether the API server refused a write with
// fieldValidation Strict for fields the CRD does not have.
func unknownFields(err error) bool {
	return err != nil && (apierrors.IsBadRequest(err) || apierrors.IsInvalid(err)) && strings.Contains(err.Error(), "unknown field")
}

// patchedValue is a field of a patch for the log: "unchanged" when the
// patch leaves it, "removed" when it removes it, else text.
func patchedValue[T any](o Optional[T], text string) string {
	switch {
	case !o.Set:
		return "unchanged"
	case o.Null:
		return "removed"
	}
	return text
}

// priceText is a price for the log: "49.00 EUR/month"; "" for none.
func priceText(p *v1alpha1.PriceSpec) string {
	if p == nil {
		return ""
	}
	return p.Amount + " " + p.Currency + "/" + p.Period
}

// claimedBy names a host's consumer.
func claimedBy(h *v1alpha1.MeshiHost) string {
	ref := h.Spec.ConsumerRef
	ns := ref.Namespace
	if ns == "" {
		ns = h.Namespace
	}
	return strings.ToLower(ref.Kind) + " " + ns + "/" + ref.Name
}

func (s *Server) handleDeleteHost(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	attempt := 0
	err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempt > 0 {
			fresh, ferr := s.freshHost(ctx, ns, name)
			if ferr != nil {
				return ferr
			}
			h = fresh
		}
		attempt++
		if h.Spec.ConsumerRef != nil {
			return errConflict("%s is claimed by %s; it cannot be deleted while claimed%s", hostRef(ns, name), claimedBy(h), givingBack(h))
		}
		if v1alpha1.IsHeld(h) {
			return errConflict("%s", v1alpha1.HeldRefusal(h, s.now()))
		}
		if action := stepsUnderWay(h); action != "" {
			return stepsRefusal(h, action)
		}
		pre := client.Preconditions{ResourceVersion: &h.ResourceVersion}
		if h.UID != "" {
			pre.UID = &h.UID
		}
		return s.opts.Client.Delete(ctx, h, pre)
	})
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			return errNotFound("%s not found", hostRef(ns, name))
		case apierrors.IsConflict(err):
			return errConflict("%s keeps changing; try again", hostRef(ns, name))
		}
		return err
	}
	s.opts.Log.Info("host deleted from the inventory", "host", ns+"/"+name, "by", principalOf(r))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// stepsUnderWay is the action of an operation of several steps that is
// under way on a host (v1alpha1.StepsActive, forward or cleanup) or
// requested of it; "" for none. Such a host and its account are not
// deleted: the operation's cleanup needs both.
func stepsUnderWay(h *v1alpha1.MeshiHost) string {
	if v1alpha1.StepsActive(h) {
		return h.Status.LastOperation.Action
	}
	if req := operationRequest(h); req != nil {
		if info, _ := lookupAction(req.Action); info.MultiStep() {
			return req.Action
		}
	}
	return ""
}

// stepsRefusal refuses to delete a host, or its account, while an
// operation of several steps is under way on it or requested.
func stepsRefusal(h *v1alpha1.MeshiHost, action string) error {
	return errConflict("%s has %s under way; cancel it (Cancel on the host page, or remove the %s annotation) and wait for its cleanup, or wait for it to end",
		hostRef(h.Namespace, h.Name), action, v1alpha1.AnnotationOperation)
}

// newOperationID is a new random operation ID: 16 hex digits.
func newOperationID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// lookupAction is the table of actions the API checks requests against;
// a variable so that tests can give an action another permission.
var lookupAction = v1alpha1.LookupAction

// actionPermission is the permission an action needs besides the
// route's hosts.operate: set-rdns changes the server's reverse DNS at
// the ISP, acquire-rescue what it boots and the keys there, accept makes a
// host Available and hold leaves a server alone, as a change of the host
// needs hosts.update; release frees a held host for what erases its disks,
// and install writes to them, so they need hosts.install.
func actionPermission(action string) authz.Permission {
	info, _ := lookupAction(action)
	return authz.Permission(info.Permission)
}

// checkAction refuses an action the host or its account cannot take now.
// What changes only the host asks nothing of the account.
func (s *Server) checkAction(ctx context.Context, h *v1alpha1.MeshiHost, in *actionRequest) error {
	if h.Spec.Archive != nil {
		return errConflict("%s is archived: meshi runs no operations on archived hosts; restore it first", hostRef(h.Namespace, h.Name))
	}
	if err := checkGivingBack(h, in.Action); err != nil {
		return err
	}
	if info, _ := lookupAction(in.Action); info.HostOnly {
		return s.checkHostOnlyAction(h, in.Action)
	}
	if v, ok := openRequest(h); ok && !takesOwnsPlace(h, in.Action) {
		switch {
		case v1alpha1.TakesNew(h):
			return errConflict("%s is a new server, and meshi moves it to the rescue system by itself: cancel that, or wait for it (%s)", hostRef(h.Namespace, h.Name), requestName(v))
		case v1alpha1.OwnMoveAsked(h):
			return errConflict("%s restarted while it waited in the rescue system, and meshi moves it back there: cancel that, or wait for it (%s)", hostRef(h.Namespace, h.Name), requestName(v))
		case v1alpha1.WaitsForMove(h):
			return errConflict("%s has %s that waits for its turn and has not started: withdraw it, then ask again", hostRef(h.Namespace, h.Name), requestName(v))
		}
		return errConflict("%s has %s that is not done yet; wait for it", hostRef(h.Namespace, h.Name), requestName(v))
	}
	if v1alpha1.StepsActive(h) {
		return cleaningUp(h)
	}
	info, _ := lookupAction(in.Action)
	switch {
	case h.Spec.ConsumerRef == nil:
	case info.Unclaimed:
		return errConflict("%s is claimed by %s; %s never runs on a claimed host", hostRef(h.Namespace, h.Name), claimedBy(h), in.Action)
	case v1alpha1.IsPowerAction(in.Action) && !in.Force:
		return errConflict("%s is claimed by %s; %s needs force", hostRef(h.Namespace, h.Name), claimedBy(h), in.Action)
	}
	if info.SparesHeld && v1alpha1.LeftAlone(h) {
		return errConflict("%s", v1alpha1.HeldRefusal(h, s.now()))
	}
	acctName := h.Spec.AccountRef.Name
	var acct v1alpha1.MeshiAccount
	if err := s.opts.Client.Get(ctx, types.NamespacedName{Namespace: h.Namespace, Name: acctName}, &acct); err != nil {
		if apierrors.IsNotFound(err) {
			return errConflict("%s of %s is not there; nothing can run its operations", accountRef(h.Namespace, acctName), hostRef(h.Namespace, h.Name))
		}
		return fmt.Errorf("reading %s: %w", accountRef(h.Namespace, acctName), err)
	}
	if why := v1alpha1.NoLogin(h, &acct); in.Action == v1alpha1.ActionInspect && why != "" {
		return errInvalid("action: inspect needs something to log in with: %s", why)
	}
	if err := checkAcquisitionAction(h, &acct, in.Action); err != nil {
		return err
	}
	if in.Action == v1alpha1.ActionSetRDNS {
		// CheckParams made it an address.
		if ip, err := netip.ParseAddr(in.Params[v1alpha1.ParamIP]); err != nil || !v1alpha1.HasAddress(h, ip) {
			return errInvalid("params.%s: %s is not one of the public addresses of %s (%s)",
				v1alpha1.ParamIP, in.Params[v1alpha1.ParamIP], hostRef(h.Namespace, h.Name), v1alpha1.PublicAddresses(h))
		}
	}
	// An account that never synced has no capabilities yet; the host
	// controller has the last word then.
	for _, need := range info.Capabilities {
		if len(acct.Status.Capabilities) > 0 && !slices.Contains(acct.Status.Capabilities, need) {
			return errInvalid("action: %s needs the %s capability, which the %s provider of %s lacks (it has: %s)",
				in.Action, need, acct.Spec.Type, accountRef(acct.Namespace, acct.Name), strings.Join(acct.Status.Capabilities, ", "))
		}
	}
	if acct.Spec.Paused {
		return errConflict("%s is paused; its hosts take no operations until it is resumed", accountRef(acct.Namespace, acct.Name))
	}
	if in.Action == v1alpha1.ActionInstall {
		return s.checkInstall(ctx, h, &acct, in)
	}
	return nil
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) error {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	var in actionRequest
	if err := decodeBody(w, r, &in); err != nil {
		return err
	}
	check, err := checkRequested(w, r)
	if err != nil {
		return err
	}
	if !slices.Contains(v1alpha1.Actions, in.Action) {
		return errInvalid("action: must be one of %s, not %q", strings.Join(askedActions(), ", "), in.Action)
	}
	if err := checkOwnAction(in.Action); err != nil {
		return err
	}
	if check && in.Action != v1alpha1.ActionInstall {
		return errBadRequest("dryRun: only install can be checked without starting it")
	}
	setAuditDetails(w, map[string]string{"action": in.Action, "force": strconv.FormatBool(in.Force)})
	// The params are checked before the permissions, so that the audit
	// event has them (once they pass their checks) even when a permission
	// refuses the request; their problems are answered after the
	// permissions, as a 403 comes before a 422.
	params, problems := v1alpha1.CheckParams(in.Action, in.Params)
	if len(problems) == 0 && len(params) > 0 {
		b, _ := json.Marshal(params)
		setAuditDetails(w, map[string]string{"params": string(b)})
	}
	// The route needs hosts.operate whatever the action; an action may
	// need a permission of its own too (set-rdns, accept, acquire-rescue
	// and hold: hosts.update; install and release: hosts.install), and
	// force needs hosts.force, whatever the action and whether the host
	// is claimed.
	if perm := actionPermission(in.Action); perm != authz.HostsOperate {
		if err := s.require(r, perm, ns); err != nil {
			return err
		}
	}
	if in.Force {
		if err := s.require(r, authz.HostsForce, ns); err != nil {
			return err
		}
	}
	// the names of all folders are for those who may decide about the
	// disks
	if in.Action == v1alpha1.ActionInspect && params[v1alpha1.ParamFolders] == "true" {
		if err := s.require(r, authz.HostsInstall, ns); err != nil {
			return err
		}
	}
	if len(problems) > 0 {
		return errInvalid("%s", problems.Error())
	}
	if info, _ := lookupAction(in.Action); info.Confirm && in.Confirm != name && !check {
		return errInvalid("confirm: type the host's name to confirm (%s)", name)
	}
	if in.MachineConfig != "" && in.Action != v1alpha1.ActionInstall {
		return errInvalid("machineConfig: only install takes one")
	}
	in.Params = params
	read := s.getHost
	if in.Action == v1alpha1.ActionInspect || in.Action == v1alpha1.ActionAcquire {
		// The UI asks for one of them right after it set the host's login.
		// The cache may not have that yet, and the refusal of a host that
		// meshi has nothing to log in to with would be wrong.
		read = s.freshHost
	}
	h, err := read(r.Context(), ns, name)
	if err != nil {
		return err
	}
	if in.Action == v1alpha1.ActionRelease && params[v1alpha1.ParamDisks] == v1alpha1.ReleaseFree {
		if err := s.checkReleaseFree(r.Context(), h, in.Confirm); err != nil {
			return err
		}
	}
	if check {
		if err := s.checkAction(r.Context(), h, &in); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, newInstallCheck(in.MachineConfig))
		return nil
	}
	req := v1alpha1.OperationRequest{
		ID:          newOperationID(),
		Action:      in.Action,
		RequestedBy: principalOf(r),
		RequestedAt: s.now().UTC().Truncate(time.Second),
		Force:       in.Force,
		Params:      params,
	}
	writes, cancel := writeContext(r)
	defer cancel()
	ctx, gone := withdraws(writes)
	attempt := 0
	err = retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if attempt > 0 {
			fresh, ferr := s.freshHost(ctx, ns, name)
			if ferr != nil {
				return ferr
			}
			h = fresh
		}
		attempt++
		if err := s.checkAction(ctx, h, &in); err != nil {
			return err
		}
		gone.from(h) // (a move of meshi's own, whose place this one takes)
		orig := h.DeepCopy()
		if h.Annotations == nil {
			h.Annotations = map[string]string{}
		}
		h.Annotations[v1alpha1.AnnotationOperation] = req.String()
		// The lock makes two requests at once end in one operation and
		// one conflict.
		return s.opts.Client.Patch(ctx, h, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		switch {
		case inprocess.IsLost(err):
			return gone.refusal(hostRef(ns, name))
		case apierrors.IsNotFound(err):
			return errNotFound("%s not found", hostRef(ns, name))
		case apierrors.IsConflict(err):
			return errConflict("%s keeps changing; try again", hostRef(ns, name))
		}
		return err
	}
	kv := []any{"host", ns + "/" + name, "action", req.Action, "id", req.ID, "force", req.Force, "by", req.RequestedBy}
	if len(req.Params) > 0 {
		kv = append(kv, "params", req.Params)
	}
	s.opts.Log.Info("operation requested", kv...)
	// Only now, so that of two requests at once the one that the host has
	// keeps its file.
	if in.MachineConfig != "" {
		if err := s.storeMachineConfig(writes, h, req.ID, in.MachineConfig); err != nil {
			return err
		}
	}
	// As the host's lastOperation shows the request until the host
	// controller takes it up.
	writeJSON(w, http.StatusAccepted, OperationAnswer{Operation: *pendingOperation(&req)})
	return nil
}

// takesOwnsPlace says whether an action takes the place of the move that meshi asked
// for by itself, and that has not started: whoever asks for something
// that decides what the server runs does not have to cancel that first.
func takesOwnsPlace(h *v1alpha1.MeshiHost, action string) bool {
	return v1alpha1.OwnMoveAsked(h) && (action == v1alpha1.ActionAcquireRescue || action == v1alpha1.ActionInstall || v1alpha1.IsPowerAction(action))
}

// cleaningUp refuses what must wait while an operation of several steps
// cleans up after a cancel: its request is gone, and the host takes no
// other until the cleanup ended.
func cleaningUp(h *v1alpha1.MeshiHost) error {
	return errConflict("%s is cleaning up after %s; wait for it", hostRef(h.Namespace, h.Name), h.Status.LastOperation.Action)
}

// handleCancelOperation cancels an operation: it removes the host's
// request of that ID from its operation annotation, with a patch locked
// to the host it read. A request that waits is withdrawn; an operation of
// several steps stops after the step under way and runs its cleanup. It
// needs the action's own permission, as asking for it did, and on a claimed
// host hosts.force as well. An operation of one step that runs runs to its
// end, and a cleanup and a give-back cannot be cancelled. With the query waiting=true only a request that waits goes: whoever
// withdraws many of them stops none that began meanwhile. One that may have begun
// in what the database lost stays until meshi has looked at the server (withdrawal).
func (s *Server) handleCancelOperation(w http.ResponseWriter, r *http.Request) error {
	ns, name, id := r.PathValue("namespace"), r.PathValue("name"), r.PathValue("id")
	setAuditDetails(w, map[string]string{"id": id})
	waiting := r.URL.Query().Get("waiting")
	if waiting != "" && waiting != "true" {
		return errInvalid("waiting: %q is not true: leave it out to cancel an operation that runs as well", waiting)
	}
	h, err := s.getHost(r.Context(), ns, name)
	if err != nil {
		return err
	}
	ctx, cancel := writeContext(r)
	defer cancel()
	ctx, gone := withdraws(ctx)
	var answer *Operation
	err = s.patchHostLocked(ctx, ns, name, h, "metadata.annotations", func(h *v1alpha1.MeshiHost) ([]map[string]any, error) {
		op, err := s.cancellable(r, w, h, id)
		if err != nil {
			return nil, err
		}
		if waiting != "" && op.State != string(v1alpha1.OperationPending) {
			return nil, errConflict("%s: %s has begun, and goes on", hostRef(h.Namespace, h.Name), op.Action)
		}
		answer = op
		gone.from(h)
		return removeRequest(h), nil
	})
	if inprocess.IsLost(err) {
		return gone.refusal(hostRef(ns, name))
	}
	if err != nil {
		return err
	}
	s.opts.Log.Info("operation cancelled", "host", ns+"/"+name, "action", answer.Action, "id", id, "by", principalOf(r))
	writeJSON(w, http.StatusAccepted, OperationAnswer{Operation: *answer})
	return nil
}

// removeRequest is the JSON patch that takes the operation request off a host.
// The value is tested too, as the host controller's removal does: only this
// request goes.
func removeRequest(h *v1alpha1.MeshiHost) []map[string]any {
	path := "/metadata/annotations/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(v1alpha1.AnnotationOperation)
	return []map[string]any{
		{"op": "test", "path": path, "value": h.Annotations[v1alpha1.AnnotationOperation]},
		{"op": "remove", "path": path},
	}
}

// cancellable says whether the operation id of a host may be cancelled
// now, by the request's principal: it returns the operation as it stands,
// or why not. The action's own permission from the table comes first. On a
// claimed host hosts.force is needed too, whatever the operation: what runs
// there is the cluster's. Elsewhere it is not, also for a request that had
// force: a cancel asks for nothing new.
func (s *Server) cancellable(r *http.Request, w http.ResponseWriter, h *v1alpha1.MeshiHost, id string) (*Operation, error) {
	ref := hostRef(h.Namespace, h.Name)
	req := operationRequest(h)
	if req != nil && req.ID != id {
		req = nil
	}
	last := h.Status.LastOperation
	if last != nil && last.ID != id {
		last = nil
	}
	action := ""
	switch {
	case req != nil:
		action = req.Action
	case last != nil:
		action = last.Action
	}
	if action != "" {
		setAuditDetails(w, map[string]string{"action": action})
		if perm := actionPermission(action); perm != authz.HostsOperate {
			if err := s.require(r, perm, h.Namespace); err != nil {
				return nil, err
			}
		}
		if h.Spec.ConsumerRef != nil {
			if err := s.require(r, authz.HostsForce, h.Namespace); err != nil {
				return nil, err
			}
		}
	}
	switch {
	case action == v1alpha1.ActionGiveBack && (req != nil || v1alpha1.StepsActive(h)):
		return nil, errConflict("%s", v1alpha1.GiveBackCannotBeCancelled(h))
	case last != nil && v1alpha1.StepsActive(h) && last.Cleanup != nil:
		return nil, errConflict("%s: %s (id %s) is cleaning up; its cleanup cannot be cancelled", ref, last.Action, id)
	case req == nil:
		return nil, errNotFound("%s has no operation request %s", ref, id)
	case last != nil && last.State == v1alpha1.OperationRunning && last.Step == "":
		return nil, errConflict("%s: %s is running and runs to its end", ref, req.Action)
	case last != nil:
		return newOperation(last), nil
	}
	return pendingOperation(req), nil
}
