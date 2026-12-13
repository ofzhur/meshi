// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package fakehetzner

import "time"

// Server numbers and IDs of the default fleets, for tests that pick one.
const (
	RobotWorker1  = 2345601 // AX41-NVMe, fsn1-dc14, running
	RobotWorker2  = 2345602 // AX41-NVMe, fsn1-dc14, running
	RobotDB       = 2345603 // AX102, nbg1-dc3, running, extra address and subnet
	RobotApp      = 2345604 // AX52, nbg1-dc3, running
	RobotCI       = 2345605 // EX44, hel1-dc2, running
	RobotBuild    = 2345606 // EX101, hel1-dc2, shut off
	RobotArm      = 2345607 // RX170 (arm64), fsn1-dc14, running
	RobotStorage  = 2345608 // SX65 (HDDs), nbg1-dc3, running
	RobotLegacy   = 2345609 // EX44, fsn1-dc14, cancelled
	RobotAuction  = 2345610 // SB (not in the catalog), hel1-dc2, running
	CloudWebFSN   = 51000001
	CloudWebNBG   = 51000002
	CloudAPI      = 51000003
	CloudArm      = 51000004
	CloudDB       = 51000005 // in datacenter fsn1-dc14
	CloudEdgeASH  = 51000006
	CloudStaging  = 51000007 // off
	CloudBatchASH = 51000008
)

func intPtr(v int) *int { return &v }

// DefaultRobot returns a realistic fleet of dedicated servers and the
// product catalog that describes them: AX41-NVMe, AX52, AX102, EX44,
// EX101, RX170 (arm64), SX65 (storage with HDDs) in fsn1-dc14, nbg1-dc3
// and hel1-dc2; one server is switched off, one cancelled, and one is
// from the server auction ("SB"), a product the catalog does not list.
func DefaultRobot() ([]RobotServer, []RobotProduct) {
	servers := []RobotServer{
		{Number: RobotWorker1, Name: "fsn-worker-01", Product: "AX41-NVMe", DC: "FSN1-DC14", IPv4: "192.0.2.11", IPv6Net: "2001:db8:10:1::", VNC: true, WOL: true},
		{Number: RobotWorker2, Name: "fsn-worker-02", Product: "AX41-NVMe", DC: "FSN1-DC14", IPv4: "192.0.2.12", IPv6Net: "2001:db8:10:2::", VNC: true, WOL: true},
		{Number: RobotDB, Name: "nbg-db-01", Product: "AX102", DC: "NBG1-DC3", IPv4: "192.0.2.21", IPv6Net: "2001:db8:10:3::",
			ExtraIPs: []string{"203.0.113.21"}, Subnets: []RobotSubnet{{IP: "203.0.113.32", Mask: "29"}}, VNC: true, WOL: true, FirewallActive: true},
		{Number: RobotApp, Name: "nbg-app-01", Product: "AX52", DC: "NBG1-DC3", IPv4: "192.0.2.22", IPv6Net: "2001:db8:10:4::", VNC: true, WOL: true},
		{Number: RobotCI, Name: "hel-ci-01", Product: "EX44", DC: "HEL1-DC2", IPv4: "192.0.2.31", IPv6Net: "2001:db8:10:5::", VNC: true, WOL: true},
		{Number: RobotBuild, Name: "hel-build-01", Product: "EX101", DC: "HEL1-DC2", IPv4: "192.0.2.32", IPv6Net: "2001:db8:10:6::", Power: "shut off", VNC: true, WOL: true},
		{Number: RobotArm, Name: "fsn-arm-01", Product: "RX170", DC: "FSN1-DC14", IPv4: "192.0.2.13", IPv6Net: "2001:db8:10:7::", WOL: true},
		{Number: RobotStorage, Name: "nbg-backup-01", Product: "SX65", DC: "NBG1-DC3", IPv4: "192.0.2.23", IPv6Net: "2001:db8:10:8::",
			VNC: true, WOL: true, HotSwap: true, LinkedStoragebox: intPtr(410001)},
		{Number: RobotLegacy, Name: "legacy-web-01", Product: "EX44", DC: "FSN1-DC14", IPv4: "192.0.2.14", IPv6Net: "2001:db8:10:9::",
			Cancelled: true, PaidUntil: "2026-12-31", VNC: true},
		{Number: RobotAuction, Name: "auction-01", Product: "SB", DC: "HEL1-DC2", IPv4: "192.0.2.33", IPv6Net: "2001:db8:10:a::",
			ResetTypes: []string{"sw", "hw", "man", "power"}},
	}
	dist := []string{"Rescue system", "Ubuntu 24.04 LTS base", "Debian 12 base", "Rocky Linux 9 base", "AlmaLinux 9 base", "Arch Linux latest minimal"}
	catalog := []RobotProduct{
		{ID: "AX41-NVMe", Description: []string{"AMD Ryzen™ 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"}, Dist: dist, PriceNet: "39.0000"},
		{ID: "AX52", Description: []string{"AMD Ryzen™ 7 7700 Octa-Core", "64 GB DDR5 ECC RAM", "2 x 1 TB NVMe SSD"}, Dist: dist, PriceNet: "59.0000"},
		{ID: "AX102", Description: []string{"AMD Ryzen™ 9 7950X3D 16-Core", "128 GB DDR5 ECC RAM", "2 x 1.92 TB NVMe SSD Datacenter Edition"}, Dist: dist, PriceNet: "104.0000"},
		{ID: "AX162-R", Description: []string{"AMD EPYC™ 9454P 48-Core", "256 GB DDR5 ECC RAM", "2 x 1.92 TB NVMe SSD Datacenter Edition"}, Dist: dist, PriceNet: "199.0000"},
		{ID: "EX44", Description: []string{"Intel® Core™ i5-13500 14-Core (Hybrid)", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"}, Dist: dist, PriceNet: "44.0000"},
		{ID: "EX101", Description: []string{"Intel® Core™ i9-13900 24-Core (Hybrid)", "64 GB DDR5 ECC RAM", "2 x 1.92 TB NVMe SSD Datacenter Edition"}, Dist: dist, PriceNet: "84.0000"},
		{ID: "RX170", Description: []string{"Ampere® Altra® Q80-30 80-Core", "128 GB DDR4 ECC RAM", "2 x 960 GB NVMe SSD"}, Dist: dist,
			Locations: []string{"FSN1"}, PriceNet: "179.0000"},
		{ID: "RX220", Description: []string{"Ampere® Altra® Q80-30 80-Core", "256 GB DDR4 ECC RAM", "2 x 3.84 TB NVMe SSD Datacenter Edition"}, Dist: dist,
			Locations: []string{"FSN1"}, PriceNet: "239.0000"},
		{ID: "SX65", Description: []string{"AMD Ryzen™ 7 3700X Octa-Core", "64 GB DDR4 ECC RAM", "2 x 1 TB NVMe SSD", "4 x 22 TB SATA Enterprise Hard Drive"}, Dist: dist,
			PriceNet: "104.0000"},
	}
	return servers, catalog
}

// DefaultCloud returns a realistic Hetzner Cloud project: cx22, cpx31,
// cax21 (arm64) and ccx33 servers in fsn1, nbg1, hel1 and ash, with
// labels; one is off. The API names no datacenter today; db-fsn-1 has
// one (fsn1-dc14), as older answers did.
func DefaultCloud() []CloudServer {
	at := func(month, day int) time.Time { return time.Date(2026, time.Month(month), day, 10, 15, 0, 0, time.UTC) }
	return []CloudServer{
		{ID: CloudWebFSN, Name: "web-fsn-1", Type: "cx22", Location: "fsn1", IPv4: "198.51.100.11", IPv6Net: "2001:db8:c1:1::/64",
			Labels: map[string]string{"env": "prod", "role": "web"}, Image: "ubuntu-24.04", Created: at(2, 3),
			PTRv4: "web-fsn-1.example.net", PTRv6: map[string]string{"2001:db8:c1:1::1": "web-fsn-1.example.net"}, OutgoingTraffic: 48318382080, IngoingTraffic: 9663676416},
		{ID: CloudWebNBG, Name: "web-nbg-1", Type: "cx22", Location: "nbg1", IPv4: "198.51.100.12", IPv6Net: "2001:db8:c1:2::/64",
			Labels: map[string]string{"env": "prod", "role": "web"}, Image: "ubuntu-24.04", Created: at(2, 3), PTRv4: "web-nbg-1.example.net"},
		{ID: CloudAPI, Name: "api-fsn-1", Type: "cpx31", Location: "fsn1", IPv4: "198.51.100.13", IPv6Net: "2001:db8:c1:3::/64",
			Labels: map[string]string{"env": "prod", "role": "api"}, Image: "debian-12", Created: at(4, 18), BackupWindow: "22-02", Volumes: []int64{100001}},
		{ID: CloudArm, Name: "arm-hel-1", Type: "cax21", Location: "hel1", IPv4: "198.51.100.14", IPv6Net: "2001:db8:c1:4::/64",
			Labels: map[string]string{"env": "dev", "role": "build"}, Image: "debian-12", Created: at(6, 9)},
		{ID: CloudDB, Name: "db-fsn-1", Type: "ccx33", Location: "fsn1", Datacenter: "fsn1-dc14", IPv4: "198.51.100.15", IPv6Net: "2001:db8:c1:5::/64",
			Labels: map[string]string{"env": "prod", "role": "db"}, Image: "ubuntu-24.04", Created: at(1, 21), DeleteProtection: true, RebuildProtection: true,
			PrivateNets: []CloudPrivateNet{{Network: 3000001, IP: "10.0.1.5", MAC: "86:00:00:00:00:05"}}},
		{ID: CloudEdgeASH, Name: "edge-ash-1", Type: "cpx31", Location: "ash", IPv4: "198.51.100.16", IPv6Net: "2001:db8:c1:6::/64",
			Labels: map[string]string{"env": "prod", "role": "edge"}, Image: "ubuntu-24.04", Created: at(7, 30)},
		{ID: CloudStaging, Name: "staging-nbg-1", Type: "cx22", Location: "nbg1", Status: "off", IPv4: "198.51.100.17", IPv6Net: "2001:db8:c1:7::/64",
			Labels: map[string]string{"env": "staging"}, Image: "ubuntu-22.04", Created: at(9, 12)},
		{ID: CloudBatchASH, Name: "batch-ash-1", Type: "ccx33", Location: "ash", IPv4: "198.51.100.18", IPv6Net: "2001:db8:c1:8::/64",
			Labels: map[string]string{"env": "prod", "role": "batch"}, Image: "rocky-9", Created: at(10, 5)},
	}
}

// NewDefaultRobot returns a fake Robot account with DefaultRobot's
// servers and catalog, and reverse DNS entries for the servers' main
// addresses.
func NewDefaultRobot(login, password string) *Robot {
	servers, catalog := DefaultRobot()
	r := NewRobot(login, password, servers, catalog)
	for _, s := range servers {
		r.SetPTR(s.IPv4, s.Name+".example.net")
	}
	return r
}

// NewDefaultCloud returns a fake Hetzner Cloud project with
// DefaultCloud's servers.
func NewDefaultCloud(token string) *Cloud {
	return NewCloud(token, DefaultCloud())
}
