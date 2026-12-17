// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// CloudServer is a server of the fake Hetzner Cloud project.
type CloudServer struct {
	// ID is the server's ID.
	ID int64
	// Name is the server's name, unique in the project.
	Name string
	// Status is running (when empty), off, initializing, starting,
	// stopping, rebuilding, migrating, deleting or unknown.
	Status string
	// Type is the server type's name: cx22, cpx31, cax21, ccx33 (see
	// CloudServerTypes); an unknown name gets a type with that name and
	// nothing else.
	Type string
	// Location is the location's name: fsn1, nbg1, hel1, ash, hil, sin;
	// empty: the Datacenter's.
	Location string
	// Datacenter is the datacenter's name, fsn1-dc14; empty: none, and
	// the server's "datacenter" is null as the API sends it today. Older
	// answers named one, with the location inside.
	Datacenter string
	// IPv4 is the server's primary IPv4 address; empty: none.
	IPv4 string
	// IPv6Net is the server's /64, "2001:db8:c1:1::/64"; empty: none.
	IPv6Net string
	// Labels are the server's labels.
	Labels map[string]string
	// Image is the image's name: ubuntu-24.04, debian-12, rocky-9;
	// empty: none (an image deleted since).
	Image string
	// Created is when the server was created.
	Created time.Time
	// PrimaryDiskSize is the disk in GB; 0: the type's.
	PrimaryDiskSize int
	// RescueEnabled and Locked as the API says them.
	RescueEnabled bool
	Locked        bool
	// BackupWindow is "22-02" when backups are on.
	BackupWindow string
	// Volumes are the IDs of attached volumes.
	Volumes []int64
	// PrivateNets are the server's addresses in private networks.
	PrivateNets []CloudPrivateNet
	// DeleteProtection and RebuildProtection as the API says them.
	DeleteProtection  bool
	RebuildProtection bool
	// PTRv4 is the reverse DNS entry of the IPv4 address; empty: the
	// default.
	PTRv4 string
	// PTRv6 are the reverse DNS entries in the /64, by address.
	PTRv6 map[string]string
	// OutgoingTraffic and IngoingTraffic are this month's bytes.
	OutgoingTraffic int64
	IngoingTraffic  int64
}

// CloudPrivateNet is a server's address in a private network.
type CloudPrivateNet struct {
	Network int64
	IP      string
	MAC     string
}

// CloudServerType is a Hetzner Cloud server type.
type CloudServerType struct {
	ID           int
	Name         string
	Description  string
	Cores        int
	Memory       float64 // GB (GiB)
	Disk         int     // GB
	CPUType      string  // shared, dedicated
	Architecture string  // x86, arm
	StorageType  string  // local, network
	Category     string
	// PricesNet are the monthly net prices in EUR, by location.
	PricesNet map[string]string
}

type cloudLocation struct {
	ID          int
	Name        string
	Description string
	Country     string
	City        string
	Latitude    float64
	Longitude   float64
	NetworkZone string
}

type cloudDatacenter struct {
	ID          int
	Description string
	Location    string
}

var cloudDatacenters = map[string]cloudDatacenter{
	"fsn1-dc14": {4, "Falkenstein 1 virtual DC 14", "fsn1"},
	"nbg1-dc3":  {2, "Nuremberg 1 virtual DC 3", "nbg1"},
	"hel1-dc2":  {3, "Helsinki 1 virtual DC 2", "hel1"},
	"ash-dc1":   {5, "Ashburn virtual DC 1", "ash"},
	"hil-dc1":   {6, "Hillsboro virtual DC 1", "hil"},
	"sin-dc1":   {7, "Singapore virtual DC 1", "sin"},
}

var cloudLocations = map[string]cloudLocation{
	"fsn1": {1, "fsn1", "Falkenstein DC Park 1", "DE", "Falkenstein", 50.47612, 12.370071, "eu-central"},
	"nbg1": {2, "nbg1", "Nuremberg DC Park 1", "DE", "Nuremberg", 49.452102, 11.076665, "eu-central"},
	"hel1": {3, "hel1", "Helsinki DC Park 1", "FI", "Helsinki", 60.169855, 24.938379, "eu-central"},
	"ash":  {4, "ash", "Ashburn, VA", "US", "Ashburn, VA", 39.045821, -77.487073, "us-east"},
	"hil":  {5, "hil", "Hillsboro, OR", "US", "Hillsboro, OR", 45.54222, -122.951924, "us-west"},
	"sin":  {6, "sin", "Singapore", "SG", "Singapore", 1.283333, 103.833333, "ap-southeast"},
}

type cloudImage struct {
	ID                             int
	Description, Flavor, OSVersion string
}

var cloudImages = map[string]cloudImage{
	"ubuntu-24.04": {161547269, "Ubuntu 24.04", "ubuntu", "24.04"},
	"ubuntu-22.04": {67794396, "Ubuntu 22.04", "ubuntu", "22.04"},
	"debian-12":    {114690387, "Debian 12", "debian", "12"},
	"rocky-9":      {76766499, "Rocky Linux 9", "rocky", "9"},
}

func eu(price string) map[string]string {
	return map[string]string{"fsn1": price, "nbg1": price, "hel1": price}
}

func everywhere(euPrice, usPrice, sgPrice string) map[string]string {
	m := eu(euPrice)
	m["ash"], m["hil"], m["sin"] = usPrice, usPrice, sgPrice
	return m
}

var cloudTypes = map[string]CloudServerType{
	"cx22":  {104, "cx22", "CX22", 2, 4, 40, "shared", "x86", "local", "cost_optimized", eu("3.7900")},
	"cx32":  {105, "cx32", "CX32", 4, 8, 80, "shared", "x86", "local", "cost_optimized", eu("6.8000")},
	"cx42":  {106, "cx42", "CX42", 8, 16, 160, "shared", "x86", "local", "cost_optimized", eu("16.4000")},
	"cx52":  {107, "cx52", "CX52", 16, 32, 320, "shared", "x86", "local", "cost_optimized", eu("32.4000")},
	"cpx11": {22, "cpx11", "CPX 11", 2, 2, 40, "shared", "x86", "local", "regular_purpose", everywhere("4.3500", "4.9900", "5.4900")},
	"cpx21": {23, "cpx21", "CPX 21", 3, 4, 80, "shared", "x86", "local", "regular_purpose", everywhere("7.5500", "8.9900", "9.9900")},
	"cpx31": {24, "cpx31", "CPX 31", 4, 8, 160, "shared", "x86", "local", "regular_purpose", everywhere("13.6000", "16.4900", "17.9900")},
	"cpx41": {25, "cpx41", "CPX 41", 8, 16, 240, "shared", "x86", "local", "regular_purpose", everywhere("25.2000", "30.4900", "33.4900")},
	"cax11": {45, "cax11", "CAX11", 2, 4, 40, "shared", "arm", "local", "cost_optimized", eu("3.7900")},
	"cax21": {93, "cax21", "CAX21", 4, 8, 80, "shared", "arm", "local", "cost_optimized", eu("6.4900")},
	"cax31": {94, "cax31", "CAX31", 8, 16, 160, "shared", "arm", "local", "cost_optimized", eu("12.4900")},
	"cax41": {95, "cax41", "CAX41", 16, 32, 320, "shared", "arm", "local", "cost_optimized", eu("24.4900")},
	"ccx13": {96, "ccx13", "CCX13 Dedicated CPU", 2, 8, 80, "dedicated", "x86", "local", "general_purpose", everywhere("12.4900", "14.4900", "15.4900")},
	"ccx23": {97, "ccx23", "CCX23 Dedicated CPU", 4, 16, 160, "dedicated", "x86", "local", "general_purpose", everywhere("24.4900", "28.4900", "30.4900")},
	"ccx33": {98, "ccx33", "CCX33 Dedicated CPU", 8, 32, 240, "dedicated", "x86", "local", "general_purpose", everywhere("48.4900", "56.4900", "60.4900")},
	"ccx43": {99, "ccx43", "CCX43 Dedicated CPU", 16, 64, 360, "dedicated", "x86", "local", "general_purpose", everywhere("96.4900", "112.4900", "120.4900")},
}

// CloudServerTypes returns the server types the fake knows, by name.
func CloudServerTypes() map[string]CloudServerType {
	out := make(map[string]CloudServerType, len(cloudTypes))
	for k, v := range cloudTypes {
		out[k] = v
	}
	return out
}

// cloudAction is an action of the fake project.
type cloudAction struct {
	ID       int64
	Command  string
	Status   string
	Progress int
	Started  time.Time
	Finished time.Time
	ServerID int64
	due      time.Time
	errCode  string
	errMsg   string
	done     func() // applies the action's effect when it finishes
}

func (a *cloudAction) json() map[string]any {
	var finished, actionErr any
	if !a.Finished.IsZero() {
		finished = a.Finished.Format(time.RFC3339)
	}
	if a.errCode != "" {
		actionErr = map[string]string{"code": a.errCode, "message": a.errMsg}
	}
	return map[string]any{
		"id": a.ID, "command": a.Command, "status": a.Status, "progress": a.Progress,
		"started": a.Started.Format(time.RFC3339), "finished": finished,
		"resources": []any{map[string]any{"id": a.ServerID, "type": "server"}}, "error": actionErr,
	}
}

type cloudKey struct {
	ID          int64             `json:"id"`
	Name        string            `json:"name"`
	Fingerprint string            `json:"fingerprint"`
	PublicKey   string            `json:"public_key"`
	Labels      map[string]string `json:"labels"`
	Created     string            `json:"created"`
}

// Cloud is a fake Hetzner Cloud project: its servers, actions and SSH
// keys. It is an http.Handler serving the paths under
// https://api.hetzner.cloud/v1.
type Cloud struct {
	mu             sync.Mutex
	rec            recorder
	token          string
	readToken      string
	servers        map[int64]*CloudServer
	actions        map[int64]*cloudAction
	nextAction     int64
	actionDuration time.Duration
	failNext       map[int64][2]string
	keys           []cloudKey
	nextKey        int64
	boots          map[int64]*boots
	passwords      []string
	now            func() time.Time
}

// NewCloud returns a fake Hetzner Cloud project with the API token it
// takes (bearer authentication) and its servers. Actions take a second
// (SetActionDuration), as a client sees them running before they succeed.
func NewCloud(token string, servers []CloudServer) *Cloud {
	c := &Cloud{
		token: token, servers: map[int64]*CloudServer{}, actions: map[int64]*cloudAction{},
		nextAction: 9000001, nextKey: 7000001, actionDuration: time.Second,
		failNext: map[int64][2]string{}, boots: map[int64]*boots{}, now: time.Now,
	}
	for _, s := range servers {
		s := normalizeCloud(s)
		c.servers[s.ID] = &s
	}
	return c
}

func normalizeCloud(s CloudServer) CloudServer {
	if s.Status == "" {
		s.Status = "running"
	}
	if s.Created.IsZero() {
		s.Created = time.Date(2026, 3, 2, 9, 30, 0, 0, time.UTC)
	}
	if s.Location == "" && s.Datacenter != "" {
		if dc, ok := cloudDatacenters[s.Datacenter]; ok {
			s.Location = dc.Location
		} else {
			s.Location, _, _ = strings.Cut(s.Datacenter, "-")
		}
	}
	s.Labels = copyLabels(s.Labels)
	if s.PTRv6 != nil {
		ptrs := make(map[string]string, len(s.PTRv6))
		for k, v := range s.PTRv6 {
			ptrs[k] = v
		}
		s.PTRv6 = ptrs
	}
	return s
}

func copyLabels(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// AddServer adds a server, or replaces the one with its ID.
func (c *Cloud) AddServer(s CloudServer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s = normalizeCloud(s)
	c.servers[s.ID] = &s
	delete(c.boots, s.ID)
}

// RemoveServer removes a server; false when there is none of that ID.
func (c *Cloud) RemoveServer(id int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.servers[id]
	delete(c.servers, id)
	delete(c.boots, id)
	return ok
}

// Server returns a copy of a server.
func (c *Cloud) Server(id int64) (CloudServer, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep()
	s, ok := c.servers[id]
	if !ok {
		return CloudServer{}, false
	}
	c.settle(s)
	return normalizeCloud(*s), true
}

// Servers returns copies of the servers, by ID.
func (c *Cloud) Servers() []CloudServer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep()
	out := make([]CloudServer, 0, len(c.servers))
	for _, id := range c.ids() {
		c.settle(c.servers[id])
		out = append(out, normalizeCloud(*c.servers[id]))
	}
	return out
}

// SetPower switches a server on (running) or off; one that was off boots.
func (c *Cloud) SetPower(id int64, on bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.servers[id]
	if !ok {
		return fmt.Errorf("fake cloud: no server %d", id)
	}
	c.settle(s)
	c.setPower(s, on, s.Status != "off")
	return nil
}

// SetToken changes the API token the fake takes.
func (c *Cloud) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = token
}

// SetReadToken sets a second API token, one made with Read permission
// ("" for none): requests with it read, and every write (any method but
// GET and HEAD) is refused with 403 forbidden, as Hetzner Cloud refuses
// the writes of a Read token.
func (c *Cloud) SetReadToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readToken = token
}

// SetActionDuration sets how long actions run before they succeed; 0
// answers them succeeded at once.
func (c *Cloud) SetActionDuration(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.actionDuration = d
}

// FailNextAction makes the next action on a server end in an error with
// that code and message, without its effect.
func (c *Cloud) FailNextAction(id int64, code, message string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failNext[id] = [2]string{code, message}
}

// Fail injects a failure: matching requests get it as their answer.
func (c *Cloud) Fail(f Failure) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rec.fail(f)
}

// RateLimit makes matching requests (a path.Match pattern; "" for every
// path) fail as Hetzner Cloud refuses requests over its limit (429
// rate_limit_exceeded), times times (0: until cleared).
func (c *Cloud) RateLimit(pathPattern string, times int) {
	c.Fail(Failure{Path: pathPattern, Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "limit of 3600 requests per hour reached", Times: times})
}

// ServerError makes matching requests fail with 500 server_error.
func (c *Cloud) ServerError(pathPattern string, times int) {
	c.Fail(Failure{Path: pathPattern, Status: http.StatusInternalServerError, Times: times})
}

// ClearFailures removes the injected failures.
func (c *Cloud) ClearFailures() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rec.failures = nil
}

// Requests returns the number of requests for a path (any method).
func (c *Cloud) Requests(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rec.requests[path]
}

// TotalRequests returns the number of requests served.
func (c *Cloud) TotalRequests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rec.total
}

// ResetRequests sets the request counters to zero.
func (c *Cloud) ResetRequests() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rec.requests, c.rec.total = nil, 0
}

func (c *Cloud) ids() []int64 {
	out := make([]int64, 0, len(c.servers))
	for id := range c.servers {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// sweep finishes the actions whose time is up.
func (c *Cloud) sweep() {
	now := c.now()
	for _, a := range c.actions {
		if a.Status == "running" && !now.Before(a.due) {
			c.finish(a, now)
		}
	}
}

func (c *Cloud) finish(a *cloudAction, at time.Time) {
	a.Finished, a.Progress = at, 100
	if a.errCode != "" {
		a.Status = "error"
		return
	}
	a.Status = "success"
	if a.done != nil {
		a.done()
	}
}

// cloudError answers in Hetzner Cloud's error format.
func cloudError(w http.ResponseWriter, status int, code, message string) {
	if code == "" {
		code = map[int]string{
			http.StatusBadRequest: "invalid_input", http.StatusUnauthorized: "unauthorized", http.StatusForbidden: "forbidden",
			http.StatusNotFound: "not_found", http.StatusMethodNotAllowed: "method_not_allowed", http.StatusConflict: "conflict",
			http.StatusLocked: "locked", http.StatusTooManyRequests: "rate_limit_exceeded",
			http.StatusInternalServerError: "server_error", http.StatusServiceUnavailable: "unavailable",
		}[status]
		if code == "" {
			code = "server_error"
		}
	}
	if message == "" {
		message = strings.ToLower(http.StatusText(status))
	}
	writeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message, "details": map[string]any{}}})
}

func cloudInvalid(w http.ResponseWriter, field, message string) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]any{
		"code": "invalid_input", "message": "invalid input in field '" + field + "'",
		"details": map[string]any{"fields": []any{map[string]any{"name": field, "messages": []string{message}}}},
	}})
}

// ServeHTTP implements http.Handler.
func (c *Cloud) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	failure := c.rec.note(req)
	c.sweep()
	w.Header().Set("RateLimit-Limit", "3600")
	w.Header().Set("RateLimit-Remaining", strconv.Itoa(max(0, 3600-c.rec.total)))
	w.Header().Set("RateLimit-Reset", strconv.FormatInt(c.now().Add(time.Hour).Unix(), 10))
	auth := req.Header.Get("Authorization")
	bearer, ok := strings.CutPrefix(auth, "Bearer ")
	readOnly := ok && c.readToken != "" && subtle.ConstantTimeCompare([]byte(bearer), []byte(c.readToken)) == 1
	if !ok || (subtle.ConstantTimeCompare([]byte(bearer), []byte(c.token)) != 1 && !readOnly) {
		cloudError(w, http.StatusUnauthorized, "unauthorized", "unable to authenticate")
		return
	}
	if readOnly && req.Method != http.MethodGet && req.Method != http.MethodHead {
		cloudError(w, http.StatusForbidden, "forbidden", "insufficient permissions for this request")
		return
	}
	if failure != nil {
		cloudError(w, failure.Status, failure.Code, failure.Message)
		return
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	switch {
	case parts[0] == "servers" && len(parts) == 1:
		if req.Method != http.MethodGet {
			cloudError(w, http.StatusMethodNotAllowed, "", "")
			return
		}
		c.listServers(w, req)
	case parts[0] == "servers" && len(parts) == 3 && parts[1] == "actions",
		parts[0] == "actions" && len(parts) == 2:
		c.getAction(w, req, parts[len(parts)-1])
	case parts[0] == "servers" && len(parts) == 2:
		c.server(w, req, parts[1])
	case parts[0] == "servers" && len(parts) == 4 && parts[2] == "actions":
		c.serverAction(w, req, parts[1], parts[3])
	case parts[0] == "ssh_keys" && len(parts) <= 2:
		c.sshKeys(w, req, parts[1:])
	default:
		cloudError(w, http.StatusNotFound, "not_found", "not found")
	}
}

func (c *Cloud) lookup(w http.ResponseWriter, id string) *CloudServer {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		cloudInvalid(w, "id", "must be an integer")
		return nil
	}
	s, ok := c.servers[n]
	if !ok {
		cloudError(w, http.StatusNotFound, "not_found", fmt.Sprintf("server with ID '%d' not found", n))
		return nil
	}
	return s
}

func (c *Cloud) serverType(s *CloudServer) CloudServerType {
	if t, ok := cloudTypes[s.Type]; ok {
		return t
	}
	return CloudServerType{Name: s.Type, Description: strings.ToUpper(s.Type)}
}

func (c *Cloud) serverJSON(s *CloudServer) map[string]any {
	c.settle(s)
	t := c.serverType(s)
	prices := []any{}
	locations := make([]string, 0, len(t.PricesNet))
	for loc := range t.PricesNet {
		locations = append(locations, loc)
	}
	sort.Strings(locations)
	for _, loc := range locations {
		net := t.PricesNet[loc]
		monthly, _ := strconv.ParseFloat(net, 64)
		hourly := strconv.FormatFloat(monthly/730, 'f', 10, 64)
		prices = append(prices, map[string]any{
			"location":             loc,
			"price_hourly":         map[string]string{"net": hourly, "gross": gross10(hourly)},
			"price_monthly":        map[string]string{"net": pad10(net), "gross": gross10(net)},
			"included_traffic":     int64(20) << 40,
			"price_per_tb_traffic": map[string]string{"net": "1.0000000000", "gross": "1.1900000000"},
		})
	}
	serverType := map[string]any{
		"id": t.ID, "name": t.Name, "description": t.Description, "cores": t.Cores, "memory": t.Memory, "disk": t.Disk,
		"deprecated": false, "deprecation": nil, "prices": prices, "storage_type": t.StorageType, "cpu_type": t.CPUType,
		"architecture": t.Architecture, "category": t.Category,
	}

	loc, ok := cloudLocations[s.Location]
	if !ok {
		loc = cloudLocation{Name: s.Location, Description: s.Location}
	}
	location := map[string]any{
		"id": loc.ID, "name": loc.Name, "description": loc.Description, "country": loc.Country, "city": loc.City,
		"latitude": loc.Latitude, "longitude": loc.Longitude, "network_zone": loc.NetworkZone,
	}
	var datacenter any
	if s.Datacenter != "" {
		dc, ok := cloudDatacenters[s.Datacenter]
		if !ok {
			dc = cloudDatacenter{Description: s.Datacenter}
		}
		types := c.typeIDsAt(loc.Name)
		datacenter = map[string]any{
			"id": dc.ID, "name": s.Datacenter, "description": dc.Description, "location": location,
			"server_types": map[string]any{"supported": types, "available": types, "available_for_migration": types},
		}
	}
	publicNet := map[string]any{"ipv4": nil, "ipv6": nil, "floating_ips": []any{}, "firewalls": []any{}}
	if s.IPv4 != "" {
		ptr := s.PTRv4
		if ptr == "" {
			ptr = "static." + reverse(s.IPv4) + ".clients.your-server.de" // Hetzner Cloud's default
		}
		publicNet["ipv4"] = map[string]any{"id": s.ID + 1000, "ip": s.IPv4, "blocked": false, "dns_ptr": ptr}
	}
	if s.IPv6Net != "" {
		entries := []any{}
		ips := make([]string, 0, len(s.PTRv6))
		for ip := range s.PTRv6 {
			ips = append(ips, ip)
		}
		sort.Strings(ips)
		for _, ip := range ips {
			entries = append(entries, map[string]string{"ip": ip, "dns_ptr": s.PTRv6[ip]})
		}
		publicNet["ipv6"] = map[string]any{"id": s.ID + 2000, "ip": s.IPv6Net, "blocked": false, "dns_ptr": entries}
	}
	private := []any{}
	for _, n := range s.PrivateNets {
		private = append(private, map[string]any{"network": n.Network, "ip": n.IP, "alias_ips": []string{}, "mac_address": n.MAC})
	}
	var image, backup any
	if img, ok := cloudImages[s.Image]; ok {
		image = map[string]any{
			"id": img.ID, "type": "system", "status": "available", "name": s.Image, "description": img.Description,
			"os_flavor": img.Flavor, "os_version": img.OSVersion, "architecture": t.Architecture, "rapid_deploy": true,
			"protection": map[string]bool{"delete": false}, "labels": map[string]string{},
		}
	}
	if s.BackupWindow != "" {
		backup = s.BackupWindow
	}
	disk := s.PrimaryDiskSize
	if disk == 0 {
		disk = t.Disk
	}
	volumes := s.Volumes
	if volumes == nil {
		volumes = []int64{}
	}
	return map[string]any{
		"id": s.ID, "name": s.Name, "status": s.Status, "created": s.Created.UTC().Format("2006-01-02T15:04:05+00:00"),
		"public_net": publicNet, "private_net": private, "server_type": serverType, "datacenter": datacenter, "location": location,
		"image": image, "iso": nil, "rescue_enabled": s.RescueEnabled, "locked": s.Locked, "backup_window": backup,
		"outgoing_traffic": s.OutgoingTraffic, "ingoing_traffic": s.IngoingTraffic, "included_traffic": int64(20) << 40,
		"protection": map[string]bool{"delete": s.DeleteProtection, "rebuild": s.RebuildProtection},
		"labels":     copyLabels(s.Labels), "volumes": volumes, "load_balancers": []any{},
		"primary_disk_size": disk, "placement_group": nil,
	}
}

// typeIDsAt returns the IDs of the server types sold at a location (they
// have a price there), sorted.
func (c *Cloud) typeIDsAt(location string) []int {
	ids := []int{}
	for _, t := range cloudTypes {
		if _, ok := t.PricesNet[location]; ok {
			ids = append(ids, t.ID)
		}
	}
	sort.Ints(ids)
	return ids
}

// reverse writes an IPv4 address backwards, as reverse DNS names do.
func reverse(ip string) string {
	parts := strings.Split(ip, ".")
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, ".")
}

func pad10(v string) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v
	}
	return strconv.FormatFloat(f, 'f', 10, 64)
}

func gross10(net string) string {
	f, err := strconv.ParseFloat(net, 64)
	if err != nil {
		return net
	}
	return strconv.FormatFloat(f*1.19, 'f', 10, 64)
}

func (c *Cloud) listServers(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	page, perPage := 1, 25
	if v := q.Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			cloudInvalid(w, "page", "must be a positive integer")
			return
		}
		page = n
	}
	if v := q.Get("per_page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 50 {
			cloudInvalid(w, "per_page", "must be between 1 and 50")
			return
		}
		perPage = n
	}
	var matching []*CloudServer
	for _, id := range c.ids() {
		s := c.servers[id]
		if name := q.Get("name"); name != "" && s.Name != name {
			continue
		}
		if statuses := q["status"]; len(statuses) > 0 && !contains(statuses, s.Status) {
			continue
		}
		matching = append(matching, s)
	}
	total := len(matching)
	last := max(1, (total+perPage-1)/perPage)
	servers := []any{}
	for i := (page - 1) * perPage; i < total && i < page*perPage; i++ {
		servers = append(servers, c.serverJSON(matching[i]))
	}
	var prev, next any
	if page > 1 {
		prev = page - 1
	}
	if page < last {
		next = page + 1
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": servers, "meta": map[string]any{"pagination": map[string]any{
		"page": page, "per_page": perPage, "previous_page": prev, "next_page": next, "last_page": last, "total_entries": total,
	}}})
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// hostname is what Hetzner Cloud takes as a server name.
var hostname = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

func (c *Cloud) server(w http.ResponseWriter, req *http.Request, id string) {
	s := c.lookup(w, id)
	if s == nil {
		return
	}
	switch req.Method {
	case http.MethodGet:
	case http.MethodPut:
		var body struct {
			Name   *string            `json:"name"`
			Labels *map[string]string `json:"labels"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			cloudError(w, http.StatusBadRequest, "json_error", "invalid JSON: "+err.Error())
			return
		}
		if body.Name != nil {
			if !hostname.MatchString(*body.Name) || len(*body.Name) > 253 {
				cloudInvalid(w, "name", "invalid hostname")
				return
			}
			for _, other := range c.servers {
				if other.ID != s.ID && other.Name == *body.Name {
					cloudError(w, http.StatusConflict, "uniqueness_error", "server name is already used")
					return
				}
			}
			s.Name = *body.Name
		}
		if body.Labels != nil {
			s.Labels = copyLabels(*body.Labels)
		}
	default:
		cloudError(w, http.StatusMethodNotAllowed, "", "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"server": c.serverJSON(s)})
}

func (c *Cloud) getAction(w http.ResponseWriter, req *http.Request, id string) {
	if req.Method != http.MethodGet {
		cloudError(w, http.StatusMethodNotAllowed, "", "")
		return
	}
	n, err := strconv.ParseInt(id, 10, 64)
	a, ok := c.actions[n]
	if err != nil || !ok {
		cloudError(w, http.StatusNotFound, "not_found", fmt.Sprintf("action with ID '%s' not found", id))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": a.json()})
}

// actionCommands are the server actions the fake runs, with their
// commands as the API names them.
var actionCommands = map[string]string{
	"poweron": "start_server", "poweroff": "stop_server", "shutdown": "shutdown_server", "reboot": "reboot_server",
	"reset": "reset_server", "enable_rescue": "enable_rescue", "disable_rescue": "disable_rescue", "change_dns_ptr": "change_dns_ptr",
}

// serverAction serves POST /servers/{id}/actions/{action}: the action
// starts running and takes effect when it succeeds (actionDuration later);
// meanwhile a server being started or stopped says so in its status. A
// server that boots starts its rescue system once when it is armed, else
// its disks.
func (c *Cloud) serverAction(w http.ResponseWriter, req *http.Request, id, name string) {
	command, known := actionCommands[name]
	if !known {
		cloudError(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	if req.Method != http.MethodPost {
		cloudError(w, http.StatusMethodNotAllowed, "", "")
		return
	}
	s := c.lookup(w, id)
	if s == nil {
		return
	}
	if s.Locked {
		cloudError(w, http.StatusLocked, "locked", "server is locked")
		return
	}
	c.settle(s)
	now, was := c.now(), s.Status != "off"
	a := &cloudAction{ID: c.nextAction, Command: command, Status: "running", Started: now, ServerID: s.ID, due: now.Add(c.actionDuration)}
	extra := map[string]any{}
	transitional := "" // the server's status while the action runs
	switch name {
	case "poweron":
		if s.Status == "off" {
			transitional = "starting"
		}
		a.done = func() { c.setPower(s, true, was) }
	case "poweroff", "shutdown":
		if s.Status == "running" {
			transitional = "stopping"
		}
		a.done = func() { c.setPower(s, false, was) }
	case "reboot":
		a.done = func() {
			if was {
				c.restart(s)
			}
		}
	case "reset":
		a.done = func() { c.restart(s) }
	case "enable_rescue":
		var body struct {
			Type    string  `json:"type"`
			SSHKeys []int64 `json:"ssh_keys"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			cloudError(w, http.StatusBadRequest, "json_error", "invalid JSON: "+err.Error())
			return
		}
		if body.Type != "" && body.Type != "linux64" {
			cloudInvalid(w, "type", "unknown rescue type")
			return
		}
		for _, k := range body.SSHKeys {
			if !c.hasKey(k) {
				cloudInvalid(w, "ssh_keys", fmt.Sprintf("ssh key %d not found", k))
				return
			}
		}
		password := randomHex(8)
		c.passwords = append(c.passwords, password)
		extra["root_password"] = password
		a.done = func() { c.setRescue(s, true, body.SSHKeys) }
	case "disable_rescue":
		a.done = func() { c.setRescue(s, false, nil) }
	case "change_dns_ptr":
		var body struct {
			IP     string  `json:"ip"`
			DNSPtr *string `json:"dns_ptr"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			cloudError(w, http.StatusBadRequest, "json_error", "invalid JSON: "+err.Error())
			return
		}
		ip, err := netip.ParseAddr(body.IP)
		if err != nil || !ownsCloud(s, ip) {
			cloudInvalid(w, "ip", "ip does not belong to the server")
			return
		}
		a.done = func() { setCloudPTR(s, ip, body.DNSPtr) }
	}
	if f, ok := c.failNext[s.ID]; ok {
		delete(c.failNext, s.ID)
		a.errCode, a.errMsg = f[0], f[1]
	} else if transitional != "" {
		s.Status = transitional
	}
	c.nextAction++
	c.actions[a.ID] = a
	if c.actionDuration <= 0 {
		c.finish(a, now)
	}
	extra["action"] = a.json()
	writeJSON(w, http.StatusCreated, extra)
}

func ownsCloud(s *CloudServer, ip netip.Addr) bool {
	if a, err := netip.ParseAddr(s.IPv4); err == nil && a == ip {
		return true
	}
	p, err := netip.ParsePrefix(s.IPv6Net)
	return err == nil && p.Contains(ip)
}

func setCloudPTR(s *CloudServer, ip netip.Addr, ptr *string) {
	if ip.Is4() {
		s.PTRv4 = ""
		if ptr != nil {
			s.PTRv4 = *ptr
		}
		return
	}
	if s.PTRv6 == nil {
		s.PTRv6 = map[string]string{}
	}
	if ptr == nil {
		delete(s.PTRv6, ip.String())
		return
	}
	s.PTRv6[ip.String()] = *ptr
}

func (c *Cloud) hasKey(id int64) bool {
	for _, k := range c.keys {
		if k.ID == id {
			return true
		}
	}
	return false
}

// sshKeys serves /ssh_keys and /ssh_keys/{id}.
func (c *Cloud) sshKeys(w http.ResponseWriter, req *http.Request, rest []string) {
	if len(rest) == 1 {
		n, _ := strconv.ParseInt(rest[0], 10, 64)
		for i, k := range c.keys {
			if k.ID != n {
				continue
			}
			switch req.Method {
			case http.MethodGet:
				writeJSON(w, http.StatusOK, map[string]any{"ssh_key": k})
			case http.MethodDelete:
				c.keys = append(c.keys[:i], c.keys[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
			default:
				cloudError(w, http.StatusMethodNotAllowed, "", "")
			}
			return
		}
		cloudError(w, http.StatusNotFound, "not_found", fmt.Sprintf("ssh_key with ID '%s' not found", rest[0]))
		return
	}
	switch req.Method {
	case http.MethodGet:
		q := req.URL.Query()
		keys := []cloudKey{}
		for _, k := range c.keys {
			if fp := q.Get("fingerprint"); fp != "" && !strings.EqualFold(fp, k.Fingerprint) {
				continue
			}
			if name := q.Get("name"); name != "" && name != k.Name {
				continue
			}
			keys = append(keys, k)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ssh_keys": keys, "meta": map[string]any{"pagination": map[string]any{
			"page": 1, "per_page": 25, "previous_page": nil, "next_page": nil, "last_page": 1, "total_entries": len(keys),
		}}})
	case http.MethodPost:
		var body struct {
			Name      string            `json:"name"`
			PublicKey string            `json:"public_key"`
			Labels    map[string]string `json:"labels"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			cloudError(w, http.StatusBadRequest, "json_error", "invalid JSON: "+err.Error())
			return
		}
		if body.Name == "" {
			cloudInvalid(w, "name", "is required")
			return
		}
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(body.PublicKey))
		if err != nil {
			cloudInvalid(w, "public_key", "invalid public key")
			return
		}
		fp := ssh.FingerprintLegacyMD5(pub)
		for _, k := range c.keys {
			if k.Name == body.Name || k.Fingerprint == fp {
				cloudError(w, http.StatusConflict, "uniqueness_error", "SSH key with the same name or fingerprint already exists")
				return
			}
		}
		k := cloudKey{ID: c.nextKey, Name: body.Name, Fingerprint: fp, PublicKey: strings.TrimSpace(body.PublicKey),
			Labels: copyLabels(body.Labels), Created: c.now().UTC().Format(time.RFC3339)}
		c.nextKey++
		c.keys = append(c.keys, k)
		writeJSON(w, http.StatusCreated, map[string]any{"ssh_key": k})
	default:
		cloudError(w, http.StatusMethodNotAllowed, "", "")
	}
}
