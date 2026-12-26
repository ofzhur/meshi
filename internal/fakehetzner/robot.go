// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import (
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// RobotServer is a dedicated server of the fake Robot account, as GET
// /server/{number} describes it, plus its power state.
type RobotServer struct {
	// Number is the server number, Robot's ID of the server.
	Number int
	// Name is the server's name in Robot; may be empty.
	Name string
	// Product is the server's model: a product ID of the catalog
	// ("AX41-NVMe"), or one the catalog does not list (an auction
	// server's).
	Product string
	// DC is the datacenter as Robot writes it: "FSN1-DC14".
	DC string
	// IPv4 is the server's main address (server_ip).
	IPv4 string
	// IPv6Net is the network address of the server's /64,
	// "2001:db8:10:1::" (server_ipv6_net).
	IPv6Net string
	// ExtraIPs are further single addresses of the server.
	ExtraIPs []string
	// Subnets are further address blocks of the server.
	Subnets []RobotSubnet
	// Traffic is the traffic allowance; "unlimited" when empty.
	Traffic string
	// Status is Robot's status of the server: ready (when empty) or in
	// process.
	Status string
	// Cancelled marks a server whose contract was cancelled.
	Cancelled bool
	// PaidUntil is the date the server is paid until, YYYY-MM-DD.
	PaidUntil string
	// Power is the operating status GET /reset/{number} reports:
	// running (when empty) or shut off.
	Power string
	// NoStatus: Robot does not tell the operating status ("not supported"),
	// as with some servers.
	NoStatus bool
	// ResetTypes are the reset types the server takes; sw, hw, man,
	// power and power_long when empty.
	ResetTypes []string
	// NoReset marks a server without reset (GET /reset/{number} is 404).
	NoReset bool
	// NoRescue marks a server without the rescue system.
	NoRescue bool
	// Features the server supports.
	VNC, Windows, Plesk, CPanel, WOL, HotSwap bool
	// LinkedStoragebox is the ID of a storage box linked to the server.
	LinkedStoragebox *int
	// FirewallActive switches the server's Robot firewall on (no rules).
	FirewallActive bool
}

// RobotSubnet is an address block of a dedicated server.
type RobotSubnet struct {
	IP   string
	Mask string
}

// RobotProduct is a product of Robot's server catalog (GET
// /order/server/product).
type RobotProduct struct {
	// ID is the product's ID, what a server's product says: "AX41-NVMe".
	ID string
	// Name is "Dedicated Server AX41-NVMe" when empty.
	Name string
	// Description is a line per component: "AMD Ryzen 5 3600 Hexa-Core",
	// "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD".
	Description []string
	// Traffic is "unlimited" when empty.
	Traffic string
	// Dist are the distributions offered.
	Dist []string
	// Locations are where the product is sold: FSN1, NBG1, HEL1.
	Locations []string
	// PriceNet is the monthly net price in EUR ("39.0000"), the same in
	// every location.
	PriceNet string
}

// robotServer is a server with the fake's state of it.
type robotServer struct {
	RobotServer
	rescue robotRescue
	resets []string
	boots  boots
}

type robotRescue struct {
	active   bool
	keys     []string // fingerprints
	hostKeys []robotHostKey
}

// robotKey is an SSH key registered at the account.
type robotKey struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
	Size        int    `json:"size"`
	Data        string `json:"data"`
	CreatedAt   string `json:"created_at"`
}

// Robot is a fake Robot web service account: its dedicated servers, the
// product catalog, SSH keys and reverse DNS entries. It is an
// http.Handler serving the paths of https://robot-ws.your-server.de.
type Robot struct {
	mu       sync.Mutex
	rec      recorder
	login    string
	password string
	servers  map[int]*robotServer
	catalog  []RobotProduct
	keys     []robotKey
	hostKeys HostKeyReport
	rdns     map[string]string
}

// NewRobot returns a fake Robot account with the web service login and
// password it takes (HTTP basic authentication), its servers and the
// product catalog.
func NewRobot(login, password string, servers []RobotServer, catalog []RobotProduct) *Robot {
	r := &Robot{login: login, password: password, servers: map[int]*robotServer{}, rdns: map[string]string{}}
	for _, s := range servers {
		r.servers[s.Number] = &robotServer{RobotServer: normalizeRobot(s)}
	}
	r.catalog = append(r.catalog, catalog...)
	return r
}

func normalizeRobot(s RobotServer) RobotServer {
	if s.Traffic == "" {
		s.Traffic = "unlimited"
	}
	if s.Status == "" {
		s.Status = "ready"
	}
	if s.Power == "" {
		s.Power = "running"
	}
	if s.ResetTypes == nil {
		s.ResetTypes = []string{"sw", "hw", "man", "power", "power_long"}
	}
	if s.PaidUntil == "" {
		s.PaidUntil = "2027-01-31"
	}
	return s
}

// AddServer adds a server, or replaces the one with its number.
func (r *Robot) AddServer(s RobotServer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.servers[s.Number] = &robotServer{RobotServer: normalizeRobot(s)}
}

// RemoveServer removes a server; false when there is none of that number.
func (r *Robot) RemoveServer(number int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.servers[number]
	delete(r.servers, number)
	return ok
}

// Server returns a copy of a server.
func (r *Robot) Server(number int) (RobotServer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[number]
	if !ok {
		return RobotServer{}, false
	}
	out := s.RobotServer
	out.Power = s.operatingStatus()
	return out, true
}

// Servers returns copies of the servers, by number.
func (r *Robot) Servers() []RobotServer {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RobotServer, 0, len(r.servers))
	for _, n := range r.numbers() {
		s := r.servers[n].RobotServer
		s.Power = r.servers[n].operatingStatus()
		out = append(out, s)
	}
	return out
}

// SetPower switches a server on (running) or off (shut off), as its power
// button does: one that was off boots.
func (r *Robot) SetPower(number int, on bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[number]
	if !ok {
		return fmt.Errorf("fake robot: no server %d", number)
	}
	s.setPower(on)
	return nil
}

// Resets returns the reset types posted for a server, oldest first.
func (r *Robot) Resets(number int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.servers[number]; ok {
		return append([]string(nil), s.resets...)
	}
	return nil
}

// RescueActive says whether the rescue system of a server is armed for
// the next boot.
func (r *Robot) RescueActive(number int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[number]
	return ok && s.armed()
}

// SetCredentials changes the login and password the fake takes.
func (r *Robot) SetCredentials(login, password string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.login, r.password = login, password
}

// SetCatalog replaces the product catalog.
func (r *Robot) SetCatalog(catalog []RobotProduct) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.catalog = append([]RobotProduct(nil), catalog...)
}

// SetPTR sets the reverse DNS entry of an address; "" removes it.
func (r *Robot) SetPTR(ip, ptr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ptr == "" {
		delete(r.rdns, ip)
		return
	}
	r.rdns[ip] = ptr
}

// PTR returns the reverse DNS entry of an address; false when it has
// none.
func (r *Robot) PTR(ip string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ptr, ok := r.rdns[ip]
	return ptr, ok
}

// Fail injects a failure: matching requests get it as their answer.
func (r *Robot) Fail(f Failure) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.fail(f)
}

// RateLimit makes matching requests (a path.Match pattern; "" for every
// path) fail as Robot refuses requests over its limit (403
// RATE_LIMIT_EXCEEDED), times times (0: until cleared).
func (r *Robot) RateLimit(pathPattern string, times int) {
	r.Fail(Failure{Path: pathPattern, Status: http.StatusForbidden, Code: "RATE_LIMIT_EXCEEDED", Message: "Rate limit exceeded", Times: times})
}

// ServerError makes matching requests fail with 500 INTERNAL_ERROR.
func (r *Robot) ServerError(pathPattern string, times int) {
	r.Fail(Failure{Path: pathPattern, Status: http.StatusInternalServerError, Times: times})
}

// ClearFailures removes the injected failures.
func (r *Robot) ClearFailures() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.failures = nil
}

// Requests returns the number of requests for a path (any method).
func (r *Robot) Requests(path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.requests[path]
}

// TotalRequests returns the number of requests served.
func (r *Robot) TotalRequests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rec.total
}

// ResetRequests sets the request counters to zero.
func (r *Robot) ResetRequests() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rec.requests, r.rec.total = nil, 0
}

func (r *Robot) numbers() []int {
	out := make([]int, 0, len(r.servers))
	for n := range r.servers {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// robotError answers in Robot's error format.
func robotError(w http.ResponseWriter, status int, code, message string, extra map[string]any) {
	if code == "" {
		code = map[int]string{
			http.StatusBadRequest: "INVALID_INPUT", http.StatusUnauthorized: "UNAUTHORIZED", http.StatusForbidden: "FORBIDDEN",
			http.StatusNotFound: "NOT_FOUND", http.StatusMethodNotAllowed: "METHOD_NOT_ALLOWED", http.StatusConflict: "CONFLICT",
			http.StatusInternalServerError: "INTERNAL_ERROR", http.StatusServiceUnavailable: "MAINTENANCE",
		}[status]
		if code == "" {
			code = "ERROR"
		}
	}
	if message == "" {
		message = http.StatusText(status)
	}
	body := map[string]any{"status": status, "code": code, "message": message}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, status, map[string]any{"error": body})
}

func robotInvalid(w http.ResponseWriter, invalid ...string) {
	robotError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid input", map[string]any{"missing": nil, "invalid": invalid})
}

// ServeHTTP implements http.Handler.
func (r *Robot) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	failure := r.rec.note(req)
	user, pass, ok := req.BasicAuth()
	if !ok || subtle.ConstantTimeCompare([]byte(user), []byte(r.login)) != 1 || subtle.ConstantTimeCompare([]byte(pass), []byte(r.password)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="Webservice"`)
		robotError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Unauthorized", nil)
		return
	}
	if failure != nil {
		var extra map[string]any
		if failure.Code == "RATE_LIMIT_EXCEEDED" {
			extra = map[string]any{"max_request": 200, "interval": 3600}
		}
		robotError(w, failure.Status, failure.Code, failure.Message, extra)
		return
	}
	if req.Method == http.MethodPost || req.Method == http.MethodPut {
		if err := req.ParseForm(); err != nil {
			robotInvalid(w)
			return
		}
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	route := req.Method + " " + parts[0]
	switch {
	case route == "GET server" && len(parts) == 1:
		r.listServers(w)
	case parts[0] == "server" && len(parts) == 2:
		r.server(w, req, parts[1])
	case route == "GET reset" && len(parts) == 1:
		r.listResets(w)
	case parts[0] == "reset" && len(parts) == 2:
		r.reset(w, req, parts[1])
	case parts[0] == "boot" && len(parts) == 3 && parts[2] == "rescue":
		r.rescue(w, req, parts[1])
	case parts[0] == "key":
		r.key(w, req, parts[1:])
	case parts[0] == "rdns":
		r.rdnsEntry(w, req, parts[1:])
	case route == "GET firewall" && len(parts) == 2:
		r.firewall(w, parts[1])
	case route == "GET order" && len(parts) == 3 && parts[1] == "server" && parts[2] == "product":
		r.products(w)
	case robotResources[parts[0]] && len(parts) <= 3:
		robotError(w, http.StatusMethodNotAllowed, "", "", nil)
	default:
		robotError(w, http.StatusNotFound, "NOT_FOUND", "Not Found", nil)
	}
}

// robotResources are the first path segments the fake serves.
var robotResources = map[string]bool{"server": true, "reset": true, "boot": true, "key": true, "rdns": true, "firewall": true, "order": true}

// lookup returns the server of a path's number, or answers 404.
func (r *Robot) lookup(w http.ResponseWriter, number string) *robotServer {
	n, err := strconv.Atoi(number)
	if s, ok := r.servers[n]; err == nil && ok {
		return s
	}
	robotError(w, http.StatusNotFound, "SERVER_NOT_FOUND", "Server not found", nil)
	return nil
}

func (s *robotServer) json(detail bool) map[string]any {
	ips := append([]string{s.IPv4}, s.ExtraIPs...)
	subnets := []map[string]string{}
	if s.IPv6Net != "" {
		subnets = append(subnets, map[string]string{"ip": s.IPv6Net, "mask": "64"})
	}
	for _, sn := range s.Subnets {
		subnets = append(subnets, map[string]string{"ip": sn.IP, "mask": sn.Mask})
	}
	out := map[string]any{
		"server_ip": s.IPv4, "server_ipv6_net": s.IPv6Net, "server_number": s.Number, "server_name": s.Name,
		"product": s.Product, "dc": s.DC, "traffic": s.Traffic, "status": s.Status, "cancelled": s.Cancelled,
		"paid_until": s.PaidUntil, "ip": ips, "subnet": subnets, "linked_storagebox": s.LinkedStoragebox,
	}
	if detail {
		out["reset"] = !s.NoReset
		out["rescue"] = !s.NoRescue
		out["vnc"] = s.VNC
		out["windows"] = s.Windows
		out["plesk"] = s.Plesk
		out["cpanel"] = s.CPanel
		out["wol"] = s.WOL
		out["hot_swap"] = s.HotSwap
	}
	return out
}

func (r *Robot) listServers(w http.ResponseWriter) {
	if len(r.servers) == 0 {
		robotError(w, http.StatusNotFound, "SERVER_NOT_FOUND", "No server found", nil)
		return
	}
	out := []map[string]any{}
	for _, n := range r.numbers() {
		out = append(out, map[string]any{"server": r.servers[n].json(false)})
	}
	writeJSON(w, http.StatusOK, out)
}

func (r *Robot) server(w http.ResponseWriter, req *http.Request, number string) {
	s := r.lookup(w, number)
	if s == nil {
		return
	}
	switch req.Method {
	case http.MethodGet:
	case http.MethodPost:
		name, ok := req.PostForm["server_name"]
		if !ok || len(name[0]) > 100 {
			robotInvalid(w, "server_name")
			return
		}
		s.Name = name[0]
	default:
		robotError(w, http.StatusMethodNotAllowed, "", "", nil)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"server": s.json(true)})
}

func (r *Robot) listResets(w http.ResponseWriter) {
	out := []map[string]any{}
	for _, n := range r.numbers() {
		s := r.servers[n]
		if s.NoReset {
			continue
		}
		out = append(out, map[string]any{"reset": map[string]any{
			"server_ip": s.IPv4, "server_ipv6_net": s.IPv6Net, "server_number": s.Number, "type": s.ResetTypes,
		}})
	}
	if len(out) == 0 {
		robotError(w, http.StatusNotFound, "RESET_NOT_AVAILABLE", "No server with reset found", nil)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// reset serves GET and POST /reset/{number}. A press of the power button
// (power) switches a running server off (the operating system shuts
// down) and one that is off on; a long press (power_long) switches it
// off; a software or hardware reset reboots a running server and does
// nothing to one that is off. A server that boots starts its rescue system
// once when it is armed, which uses the arming up, else its disks. A server
// whose system ignores the button (IgnoreButton) runs on.
func (r *Robot) reset(w http.ResponseWriter, req *http.Request, number string) {
	s := r.lookup(w, number)
	if s == nil {
		return
	}
	if s.NoReset {
		robotError(w, http.StatusNotFound, "RESET_NOT_AVAILABLE", "The server has no reset option", nil)
		return
	}
	switch req.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"reset": map[string]any{
			"server_ip": s.IPv4, "server_ipv6_net": s.IPv6Net, "server_number": s.Number,
			"type": s.ResetTypes, "operating_status": s.told(),
		}})
	case http.MethodPost:
		typ := req.PostForm.Get("type")
		known := false
		for _, t := range s.ResetTypes {
			known = known || t == typ
		}
		if !known {
			robotInvalid(w, "type")
			return
		}
		if typ == "man" && len(s.resets) > 0 && s.resets[len(s.resets)-1] == "man" {
			robotError(w, http.StatusConflict, "RESET_MANUAL_ACTIVE", "There is already a running manual reset", nil)
			return
		}
		switch typ {
		case "power":
			if !s.on() || !s.boots.ignores {
				s.setPower(!s.on())
			}
		case "power_long":
			s.setPower(false)
		case "sw", "hw":
			s.restart()
		}
		s.resets = append(s.resets, typ)
		writeJSON(w, http.StatusOK, map[string]any{"reset": map[string]any{
			"server_ip": s.IPv4, "server_ipv6_net": s.IPv6Net, "server_number": s.Number, "type": typ,
		}})
	default:
		robotError(w, http.StatusMethodNotAllowed, "", "", nil)
	}
}

// rescue serves GET, POST and DELETE /boot/{number}/rescue.
func (r *Robot) rescue(w http.ResponseWriter, req *http.Request, number string) {
	s := r.lookup(w, number)
	if s == nil {
		return
	}
	if s.NoRescue {
		robotError(w, http.StatusNotFound, "BOOT_NOT_AVAILABLE", "No boot configuration available for this server", nil)
		return
	}
	password := any(nil)
	switch req.Method {
	case http.MethodGet:
	case http.MethodPost:
		if s.armed() {
			robotError(w, http.StatusConflict, "BOOT_ALREADY_ENABLED", "The boot configuration is already enabled", nil)
			return
		}
		if os := req.PostForm.Get("os"); os != "linux" && os != "vkvm" {
			robotInvalid(w, "os")
			return
		}
		var keys []string
		for _, fp := range req.PostForm["authorized_key[]"] {
			if r.keyByFingerprint(fp) == nil {
				robotInvalid(w, "authorized_key")
				return
			}
			keys = append(keys, fp)
		}
		if err := r.arm(s, keys); err != nil {
			robotError(w, http.StatusInternalServerError, "", err.Error(), nil)
			return
		}
		if len(keys) == 0 {
			password = randomHex(6)
		}
	case http.MethodDelete:
		s.disarm()
	default:
		robotError(w, http.StatusMethodNotAllowed, "", "", nil)
		return
	}
	body := map[string]any{
		"server_ip": s.IPv4, "server_ipv6_net": s.IPv6Net, "server_number": s.Number,
		"os": []string{"linux", "vkvm"}, "arch": []int{64}, "active": false, "password": password,
		"authorized_key": []any{}, "host_key": []any{}, "boot_time": nil,
	}
	if s.armed() {
		body["os"], body["arch"], body["active"] = "linux", 64, true
		authorized := []any{}
		for _, fp := range s.rescue.keys {
			k := r.keyByFingerprint(fp)
			if k == nil {
				continue // removed from the account since
			}
			authorized = append(authorized, map[string]any{"key": map[string]any{"name": k.Name, "fingerprint": k.Fingerprint, "type": k.Type, "size": k.Size}})
		}
		body["authorized_key"] = authorized
		hostKeys := []any{}
		for _, hk := range s.rescue.hostKeys {
			hostKeys = append(hostKeys, map[string]any{"key": hk})
		}
		body["host_key"] = hostKeys
	}
	writeJSON(w, http.StatusOK, map[string]any{"rescue": body})
}

func (r *Robot) keyByFingerprint(fp string) *robotKey {
	for i := range r.keys {
		if strings.EqualFold(r.keys[i].Fingerprint, fp) {
			return &r.keys[i]
		}
	}
	return nil
}

// key serves /key and /key/{fingerprint}.
func (r *Robot) key(w http.ResponseWriter, req *http.Request, rest []string) {
	switch {
	case len(rest) == 0 && req.Method == http.MethodGet:
		if len(r.keys) == 0 {
			robotError(w, http.StatusNotFound, "NOT_FOUND", "No keys found", nil)
			return
		}
		out := []any{}
		for _, k := range r.keys {
			out = append(out, map[string]any{"key": k})
		}
		writeJSON(w, http.StatusOK, out)
	case len(rest) == 0 && req.Method == http.MethodPost:
		name, data := req.PostForm.Get("name"), req.PostForm.Get("data")
		if name == "" || data == "" {
			robotInvalid(w, "name", "data")
			return
		}
		k, err := newRobotKey(name, data)
		if err != nil {
			robotError(w, http.StatusBadRequest, "KEY_INVALID", "The key is invalid", nil)
			return
		}
		if r.keyByFingerprint(k.Fingerprint) != nil {
			robotError(w, http.StatusConflict, "KEY_ALREADY_EXISTS", "The key already exists", nil)
			return
		}
		r.keys = append(r.keys, k)
		writeJSON(w, http.StatusCreated, map[string]any{"key": k})
	case len(rest) == 1:
		k := r.keyByFingerprint(rest[0])
		if k == nil {
			robotError(w, http.StatusNotFound, "NOT_FOUND", "Key not found", nil)
			return
		}
		switch req.Method {
		case http.MethodGet:
			writeJSON(w, http.StatusOK, map[string]any{"key": *k})
		case http.MethodDelete:
			for i := range r.keys {
				if &r.keys[i] == k {
					r.keys = append(r.keys[:i], r.keys[i+1:]...)
					break
				}
			}
			w.WriteHeader(http.StatusOK)
		default:
			robotError(w, http.StatusMethodNotAllowed, "", "", nil)
		}
	default:
		robotError(w, http.StatusMethodNotAllowed, "", "", nil)
	}
}

// newRobotKey reads an authorized_keys line as Robot registers it, with
// its MD5 fingerprint.
func newRobotKey(name, data string) (robotKey, error) {
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(data))
	if err != nil {
		return robotKey{}, err
	}
	typ, size := strings.ToUpper(strings.TrimPrefix(pub.Type(), "ssh-")), 0
	if cpk, ok := pub.(ssh.CryptoPublicKey); ok {
		switch k := cpk.CryptoPublicKey().(type) {
		case *rsa.PublicKey:
			size = k.N.BitLen()
		case *ecdsa.PublicKey:
			typ, size = "ECDSA", k.Curve.Params().BitSize
		default:
			size = 256
		}
	}
	return robotKey{
		Name: name, Fingerprint: ssh.FingerprintLegacyMD5(pub), Type: typ, Size: size,
		Data: strings.TrimSpace(data), CreatedAt: time.Now().UTC().Format("2006-01-02 15:04:05"),
	}, nil
}

// owns says whether an address is one of the account's: a server's main
// or extra address, or in one of its subnets or /64s.
func (r *Robot) owns(ip netip.Addr) bool {
	for _, s := range r.servers {
		for _, a := range append([]string{s.IPv4}, s.ExtraIPs...) {
			if b, err := netip.ParseAddr(a); err == nil && b == ip {
				return true
			}
		}
		prefixes := []string{}
		if s.IPv6Net != "" {
			prefixes = append(prefixes, s.IPv6Net+"/64")
		}
		for _, sn := range s.Subnets {
			prefixes = append(prefixes, sn.IP+"/"+sn.Mask)
		}
		for _, p := range prefixes {
			if pf, err := netip.ParsePrefix(p); err == nil && pf.Contains(ip) {
				return true
			}
		}
	}
	return false
}

// rdnsEntry serves /rdns and /rdns/{ip}: GET lists or reads, PUT creates,
// POST changes, DELETE removes.
func (r *Robot) rdnsEntry(w http.ResponseWriter, req *http.Request, rest []string) {
	if len(rest) == 0 {
		if req.Method != http.MethodGet {
			robotError(w, http.StatusMethodNotAllowed, "", "", nil)
			return
		}
		ips := make([]string, 0, len(r.rdns))
		for ip := range r.rdns {
			ips = append(ips, ip)
		}
		sort.Strings(ips)
		filter := req.URL.Query().Get("server_ip")
		out := []any{}
		for _, ip := range ips {
			if filter == "" || filter == ip {
				out = append(out, map[string]any{"rdns": map[string]string{"ip": ip, "ptr": r.rdns[ip]}})
			}
		}
		if len(out) == 0 {
			robotError(w, http.StatusNotFound, "RDNS_NOT_FOUND", "No reverse DNS entries found", nil)
			return
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	if len(rest) != 1 {
		robotError(w, http.StatusNotFound, "NOT_FOUND", "Not Found", nil)
		return
	}
	addr, err := netip.ParseAddr(rest[0])
	if err != nil || !r.owns(addr) {
		robotError(w, http.StatusNotFound, "IP_NOT_FOUND", "The IP address was not found", nil)
		return
	}
	ip := addr.String()
	current, exists := r.rdns[ip]
	switch req.Method {
	case http.MethodGet:
		if !exists {
			robotError(w, http.StatusNotFound, "RDNS_NOT_FOUND", "The reverse DNS entry was not found", nil)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"rdns": map[string]string{"ip": ip, "ptr": current}})
	case http.MethodPut, http.MethodPost:
		ptr := req.PostForm.Get("ptr")
		if ptr == "" {
			robotInvalid(w, "ptr")
			return
		}
		if req.Method == http.MethodPut && exists {
			robotError(w, http.StatusConflict, "RDNS_ALREADY_EXISTS", "The reverse DNS entry already exists", nil)
			return
		}
		if req.Method == http.MethodPost && !exists {
			robotError(w, http.StatusNotFound, "RDNS_NOT_FOUND", "The reverse DNS entry was not found", nil)
			return
		}
		r.rdns[ip] = ptr
		status := http.StatusOK
		if req.Method == http.MethodPut {
			status = http.StatusCreated
		}
		writeJSON(w, status, map[string]any{"rdns": map[string]string{"ip": ip, "ptr": ptr}})
	case http.MethodDelete:
		if !exists {
			robotError(w, http.StatusNotFound, "RDNS_NOT_FOUND", "The reverse DNS entry was not found", nil)
			return
		}
		delete(r.rdns, ip)
		w.WriteHeader(http.StatusOK)
	default:
		robotError(w, http.StatusMethodNotAllowed, "", "", nil)
	}
}

func (r *Robot) firewall(w http.ResponseWriter, number string) {
	s := r.lookup(w, number)
	if s == nil {
		return
	}
	status := "disabled"
	if s.FirewallActive {
		status = "active"
	}
	writeJSON(w, http.StatusOK, map[string]any{"firewall": map[string]any{
		"server_ip": s.IPv4, "server_number": s.Number, "status": status, "filter_ipv6": false,
		"whitelist_hos": true, "port": "main", "rules": map[string]any{"input": []any{}, "output": []any{}},
	}})
}

func (r *Robot) products(w http.ResponseWriter) {
	out := []any{}
	for _, p := range r.catalog {
		name := p.Name
		if name == "" {
			name = "Dedicated Server " + p.ID
		}
		traffic := p.Traffic
		if traffic == "" {
			traffic = "unlimited"
		}
		locations := p.Locations
		if locations == nil {
			locations = []string{"FSN1", "NBG1", "HEL1"}
		}
		prices := []any{}
		for _, loc := range locations {
			prices = append(prices, map[string]any{
				"location":    loc,
				"price":       map[string]string{"net": p.PriceNet, "gross": gross(p.PriceNet)},
				"price_setup": map[string]string{"net": "0.0000", "gross": "0.0000"},
			})
		}
		out = append(out, map[string]any{"product": map[string]any{
			"id": p.ID, "name": name, "description": stringsOrEmpty(p.Description), "traffic": traffic,
			"dist": stringsOrEmpty(p.Dist), "arch": []int{64}, "lang": []string{"en"}, "location": locations,
			"prices": prices, "orderable_addons": []any{},
		}})
	}
	writeJSON(w, http.StatusOK, out)
}

// gross adds German VAT (19%) to a net price.
func gross(net string) string {
	v, err := strconv.ParseFloat(net, 64)
	if err != nil {
		return net
	}
	return strconv.FormatFloat(v*1.19, 'f', 4, 64)
}
