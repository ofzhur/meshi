// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	umpdisks "github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/ofzhur/meshi/api/v1alpha1"
	"github.com/ofzhur/meshi/internal/fakehetzner"
	"github.com/ofzhur/meshi/internal/inspect/inspecttest"
)

// The tests of what a give-back leaves alone, as it is not the cluster's any more, or
// never was: systems and disks that came later, and the next claim.

// puts has the server's disks be otherwise from now on, and not by what the cluster did.
func (d *takenHost) puts(change func(*umpdisks.Survey)) {
	d.t.Helper()
	survey := d.srv.Disks()
	change(survey)
	if err := d.srv.SetDisks(survey); err != nil {
		d.t.Fatal(err)
	}
	d.left = d.srv.Disks()
}

// named is the disk of that name in a look.
func (d *clusterHost) named(survey *umpdisks.Survey, name string) *umpdisks.Disk {
	d.t.Helper()
	i := slices.IndexFunc(survey.Disks, func(x umpdisks.Disk) bool { return x.Name == name })
	if i < 0 {
		d.t.Fatalf("there is no disk %s", name)
	}
	return &survey.Disks[i]
}

// installsOn has another system stand on a disk, and nothing else be there. It is the one
// that runs where the server starts from its disks, and the only one that a look names, as
// Talos has none of the files by which one is known.
func (d *clusterHost) installsOn(survey *umpdisks.Survey, name, table string) {
	d.t.Helper()
	for i := range survey.Disks {
		if survey.Disks[i].Word == umpdisks.OldSystem {
			survey.Disks[i].Word = umpdisks.HasData
		}
	}
	disk := d.named(survey, name)
	disk.Table, disk.Word = table, umpdisks.OldSystem
	gone := map[string]bool{}
	survey.Things = slices.DeleteFunc(survey.Things, func(x umpdisks.Thing) bool {
		gone[x.Key] = gone[x.Key] || slices.Contains(x.On, disk.Key)
		return gone[x.Key]
	})
	for i := range survey.Things {
		if survey.Things[i].At = nil; survey.Things[i].Role == umpdisks.RoleSystem {
			survey.Things[i].Role = umpdisks.RoleData
		}
	}
	survey.Things = append(survey.Things, umpdisks.Thing{
		Key: "new-root", On: []string{disk.Key}, Kind: umpdisks.KindPartition, Name: name + "1", Holds: "ext4", Start: 1 << 20, Size: 1 << 38, Used: 2 << 30, Written: -1, Role: umpdisks.RoleSystem, At: []string{"/"},
		Contents: []umpdisks.Identity{{Kind: umpdisks.IDFS, Value: "7c0e1d2f-0000-4000-8000-000000000001"}},
		Place:    []umpdisks.Identity{{Kind: umpdisks.IDPartition, Value: "7c0e1d2f-0000-4000-8000-000000000002"}, {Kind: umpdisks.IDStart, Value: disk.Key + ":2048"}},
	})
	survey.Systems = []umpdisks.System{{ID: "debian", Version: "13", Root: "new-root"}}
}

// goesAhead takes back that somebody gave up.
func (d *takenHost) goesAhead() {
	d.t.Helper()
	d.s.changeHost(d.t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.GiveBack.GiveUp = false })
}

// TestGiveBackAsksFirst: another system than the cluster's runs on the server, and lets
// meshi in. Whatever else stands in the way, and whatever is to become of the disks, meshi
// asks that system before it has the server restarted or switched off.
func TestGiveBackAsksFirst(t *testing.T) {
	s := needSuite(t)
	ispFails := func(times int) func(*takenHost) {
		return func(d *takenHost) {
			d.robot.Fail(fakehetzner.Failure{Method: http.MethodGet, Path: "/reset/*", Status: http.StatusInternalServerError, Code: "INTERNAL_ERROR", Times: times})
		}
	}
	account := func(d *takenHost) *v1alpha1.MeshiAccount {
		acct, err := s.getAccount(d.key.Namespace, "rescue")
		if err != nil {
			d.t.Fatal(err)
		}
		return acct
	}
	for name, tc := range map[string]struct {
		before func(*takenHost)
		disks  v1alpha1.GiveBackDisks
		// fails is what the first try ends with, where meshi cannot ask at first, and
		// then what somebody does about that.
		fails string
		then  func(*takenHost)
	}{
		"one answer of the ISP fails":     {before: ispFails(1)},
		"several answers of the ISP fail": {before: ispFails(5)},
		"the disks are to be kept":        {disks: v1alpha1.GiveBackKeep},
		"the account has no key at the time": {
			before: func(d *takenHost) {
				change(d.t, s.c, account(d), func(a *v1alpha1.MeshiAccount) {
					a.Annotations, a.Spec.Inspection = map[string]string{"example.com/key": a.Spec.Inspection.SSHKeyRef.Name}, nil
				})
			},
			fails: "nobody could ask the system that runs on the server whose it is",
			then: func(d *takenHost) {
				change(d.t, s.c, account(d), func(a *v1alpha1.MeshiAccount) {
					a.Spec.Inspection = &v1alpha1.InspectionSpec{SSHKeyRef: &v1alpha1.SecretReference{Name: a.Annotations["example.com/key"]}}
				})
			},
		},
		"somebody gave up, and took that back": {
			before: (*takenHost).givesUp, fails: "a person gave up, and took that back",
		},
		"somebody gave up, and took that back, and the disks are to be kept": {
			before: (*takenHost).givesUp, disks: v1alpha1.GiveBackKeep, fails: "a person gave up, and took that back",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.letsIn()
			d.anotherSystem()
			d.orders(cmp.Or(tc.disks, v1alpha1.GiveBackErase), nil)
			if tc.before != nil {
				tc.before(d)
			}
			if tc.fails != "" {
				if d.host().Spec.GiveBack.GiveUp {
					d.at(v1alpha1.StepSwitchOff)
					d.goesAhead()
				}
				h := d.waits(1)
				if st := h.Status.GiveBack; !strings.Contains(st.Message, tc.fails) || st.StoppedAt != nil || !strings.HasSuffix(st.Message, untilGivenUp) {
					t.Errorf("status.giveBack %+v", st)
				}
				if tc.then != nil {
					tc.then(d)
				}
			}
			d.expectKept(d.given(), elseNote, elseNote)
			d.expectServer(installtest.SystemRunning)
			if len(d.did()) > 0 {
				t.Errorf("the server saw %q", d.did())
			}
		})
	}
	t.Run("the cluster's own lets meshi in, and the disks are to be kept", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.letsIn()
		d.orders(v1alpha1.GiveBackKeep, nil)
		d.expectKept(d.given(), "the server was switched off; its disks were kept", "its disks were kept")
		d.expectServer(installtest.SystemOff)
	})
}

// TestGiveBackOtherSystem: the cluster's system is where it was, or a part of it, and
// somebody has put another one on the server since: on a disk of the cluster's, or after
// an erase had begun. Nothing of it is erased, and the host is held.
func TestGiveBackOtherSystem(t *testing.T) {
	s := needSuite(t)
	const on = "there is something else on it than clusters/worker-1 left (Debian 13 on ZC1ABCDE): nothing was erased"
	for _, in := range []bool{false, true} {
		t.Run("on the cluster's second disk, and meshi gets in "+map[bool]string{true: "yes", false: "no"}[in], func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			if in {
				d.letsIn()
			}
			d.puts(func(survey *umpdisks.Survey) { d.installsOn(survey, "sda", tableB) })
			d.orders(v1alpha1.GiveBackErase, nil)
			d.expectKept(d.given(), on, on)
			if in && len(d.did()) > 0 {
				t.Errorf("the server saw %q", d.did())
			}
		})
	}
	for name, table := range map[string]string{"with a partition table of the old kind": "", "with a GPT": "5e0c6b5b-5a0f-4d0b-8f8e-3f2d1c0b9a87"} {
		for how, before := range map[string]func(*takenHost){
			"that ump refused": func(d *takenHost) {
				d.erasesAs(func(e *installtest.EraseAnswer) { e.Refuse = "something has mounted nvme0n1" })
				d.orders(v1alpha1.GiveBackErase, nil)
				d.waits(1)
			},
			"that was cut off": func(d *takenHost) {
				d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks, e.Stuck = -1, true })
				d.orders(v1alpha1.GiveBackErase, nil)
				d.erasing()
				d.once()
				d.clock.Add(72 * time.Hour)
				d.waits(1)
				if d.record() == "" {
					d.t.Error("there is no record of the erase that began")
				}
			},
		} {
			t.Run("after an erase "+how+", "+name, func(t *testing.T) {
				t.Parallel()
				d := s.takenHost(t, rescueSetup{typ: robotType})
				before(d)
				erases := d.srv.Count("erase")
				d.erasesAs(nil)
				d.puts(func(survey *umpdisks.Survey) { d.installsOn(survey, "nvme0n1", table) })
				h := d.given()
				d.expectEnded(h, elseNote)
				d.expectHeldBack(h, elseNote)
				if n := d.srv.Count("erase"); n != erases {
					t.Errorf("%d erases, and %d before the other system came", n, erases)
				}
			})
		}
	}
	t.Run("and the system's disk went after an erase had begun", func(t *testing.T) {
		t.Parallel()
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.takes(d.left, func(c *v1alpha1.DisksClaimed) { c.Erase = `{"v":1}` })
		if err := d.srv.LoseDisk("nvme0n1"); err != nil {
			t.Fatal(err)
		}
		d.left = d.srv.Disks()
		d.letsIn()
		d.orders(v1alpha1.GiveBackErase, nil)
		d.expectKept(d.given(), "a disk that clusters/worker-1 took is not in the server any more", "nothing was erased")
		d.expectServer(installtest.SystemRunning)
		if len(d.did()) > 0 {
			t.Errorf("the server saw %q", d.did())
		}
	})
}

// TestGiveBackNameless: the server's disks have no serial numbers. One with another
// partition table than the cluster's is somebody's by now, and is not erased; one that
// looks empty is not known to be, as ump erases no disk without a number that has nothing
// on it: the host is held with that.
func TestGiveBackNameless(t *testing.T) {
	s := needSuite(t)
	nameless := func(t *testing.T) *takenHost {
		d := s.takenHost(t, rescueSetup{typ: robotType})
		d.puts(func(survey *umpdisks.Survey) {
			for i := range survey.Disks {
				survey.Disks[i].IDs = nil
			}
		})
		d.takes(d.left, nil)
		return d
	}
	t.Run("as the cluster left them", func(t *testing.T) {
		t.Parallel()
		d := nameless(t)
		d.puts(func(survey *umpdisks.Survey) {
			d.named(survey, "sda").Table, d.named(survey, "sda").Word = tableB, umpdisks.CannotTell
		})
		d.setDisksStatus(func(k *v1alpha1.MeshiHostDisks) { k.Status.Claimed.Tables = append(k.Status.Claimed.Tables, tableB) })
		d.orders(v1alpha1.GiveBackErase, nil)
		d.expectFree(d.given())
	})
	t.Run("another one of its size came", func(t *testing.T) {
		t.Parallel()
		d := nameless(t)
		d.puts(func(survey *umpdisks.Survey) {
			disk := d.named(survey, "sda")
			disk.Table, disk.Model, disk.Word = tableB, "ST4000NM000A-2HZ100", umpdisks.CannotTell
		})
		d.orders(v1alpha1.GiveBackErase, nil)
		h := d.given()
		d.expectEnded(h, "the disks that are there were erased, and read back empty; not erased: ")
		d.expectHeldBack(h, untold+"): may hold the secrets of clusters/worker-1")
		for _, disk := range d.srv.Disks().Disks {
			if (disk.Word == umpdisks.Blank) != (disk.Name != "sda") || disk.Name == "sda" && disk.Table != tableB {
				t.Errorf("disk %s is %s, with the partition table %q", disk.Name, disk.Word, disk.Table)
			}
		}
	})
	for _, number := range []bool{true, false} {
		t.Run("all of them look empty, with numbers "+map[bool]string{true: "yes", false: "no"}[number], func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			if !number {
				d = nameless(t)
			}
			if err := d.srv.SetDisks(blankSurvey(d.srv.Disks())); err != nil {
				t.Fatal(err)
			}
			d.left = d.srv.Disks()
			d.orders(v1alpha1.GiveBackErase, nil)
			h := d.given()
			if number {
				d.expectFree(h)
				return
			}
			d.expectKept(h, "not erased: ", onlyLooks)
			if st := h.Status.GiveBack; strings.Count(st.Message, onlyLooks) != 2 || !strings.HasSuffix(st.Message, "): nothing was erased; the host is held") {
				t.Errorf("status.giveBack %+v", st)
			}
		})
	}
}

// TestGiveBackInstalledOver: an install of the cluster's machine did not go through, and
// somebody installed or restored another system on the server then, in the ISP's console,
// on the disk with the cluster's system or on another one that the install had wiped. That
// one is not erased, whatever the decision that the install went by allows.
func TestGiveBackInstalledOver(t *testing.T) {
	s := needSuite(t)
	// where the old system was on the second disk, and the cluster's goes to the first
	const back, noTable = "the old system again, on the second disk", ", and the install was cut off before its partition table"
	for _, allow := range []string{umpdisks.AllowListed, umpdisks.AllowOldSystem, umpdisks.AllowAnything} {
		for _, then := range []string{"another system", "another system, without a GPT", "the old system again", back, back + noTable, "nothing", "nothing" + noTable} {
			t.Run(allow+", then "+then, func(t *testing.T) {
				t.Parallel()
				c, decision := s.clusterHost(t, rescueSetup{typ: robotType, refuses: true, machine: looksAtDisks(nil)}, &eraseWish)
				c.claimed("")
				second, nothing := strings.HasPrefix(then, back), strings.HasPrefix(then, "nothing")
				wiped := func(survey *umpdisks.Survey, name string) *umpdisks.Disk {
					disk := c.named(survey, name)
					survey.Things = slices.DeleteFunc(survey.Things, func(x umpdisks.Thing) bool { return slices.Contains(x.On, disk.Key) })
					disk.Table, disk.Word, disk.Samples = "", umpdisks.Blank, ""
					return disk
				}
				if second || nothing {
					survey := c.srv.Disks()
					wiped(survey, "nvme0n1")
					c.installsOn(survey, "sda", tableB)
					if err := c.srv.SetDisks(survey); err != nil {
						t.Fatal(err)
					}
					if c.keepSurvey(); allow == umpdisks.AllowListed {
						decision = c.decideInstall(eraseWish)
					} else {
						c.decideBlind(allow)
						decision = c.kept().Spec.Decision
					}
				} else if allow != umpdisks.AllowListed {
					old, err := inspecttest.SurveyOf(inspecttest.DisksOldSystem)
					if err != nil {
						t.Fatal(err)
					}
					if err := c.srv.SetDisks(old); err != nil {
						t.Fatal(err)
					}
					c.decideBlind(allow)
					decision = c.kept().Spec.Decision
				}
				old := c.srv.Disks()
				c.changeDisks(func(k *v1alpha1.MeshiHostDisks) { k.Spec.Decision.Free = true })
				c.once()
				c.claimed("worker-1")
				c.srv.Configure(func(o *installtest.Options) { o.Install = installtest.Fail })
				c.tries(decision)
				h := c.run("")
				d := &takenHost{clusterHost: c, left: c.srv.Disks()}
				took := d.kept().Status.Claimed
				if h.Status.LastOperation.State != v1alpha1.OperationFailed || took == nil {
					t.Fatalf("the install ended %s: %s, and took %+v", h.Status.LastOperation.State, h.Status.LastOperation.Message, took)
				}
				refs, sys := refsOf(took), ""
				for i, disk := range claimedDisks(refs, nil, old) {
					if refs[i].Use == umpdisks.UseSystem {
						sys = disk.Name
					}
				}
				if second || nothing {
					now := d.srv.Disks()
					if sys != "nvme0n1" || !madeBy(took.Tables, d.named(now, sys).Table) || d.named(now, "sda").Word != umpdisks.Blank {
						t.Fatalf("the install wrote its system to %s, and left %+v", sys, now.Disks)
					}
				} else if err := d.srv.SetDisks(old); err != nil {
					t.Fatal(err)
				}
				d.puts(func(survey *umpdisks.Survey) {
					if strings.HasSuffix(then, noTable) {
						disk := wiped(survey, sys)
						disk.Word = umpdisks.CannotTell
						survey.Things = append(survey.Things, umpdisks.Thing{
							Key: "half-written", On: []string{disk.Key}, Kind: umpdisks.KindWholeDisk, Name: sys, Holds: umpdisks.HoldsBytes, Size: disk.Size, Used: -1, Written: -1, Role: umpdisks.RoleClosed,
						})
					}
					switch {
					case then == "another system":
						d.installsOn(survey, sys, "5e0c6b5b-5a0f-4d0b-8f8e-3f2d1c0b9a87")
					case then == "another system, without a GPT":
						d.installsOn(survey, sys, "")
					case second:
						d.installsOn(survey, "sda", tableB)
					}
				})
				d.orders(v1alpha1.GiveBackErase, nil)
				h = d.given()
				switch {
				case nothing:
					d.expectFree(h)
				case then == back:
					note := strings.Replace(elseNote, ":", " (Debian 13 on "+surveyDiskName(*d.named(d.left, "sda"))+"):", 1)
					d.expectKept(h, note, note)
				default:
					d.expectKept(h, elseNote, elseNote)
				}
			})
		}
	}
}

// TestGiveBackButton: a server that is off, at an ISP that does not say so. A press of its
// power button would start the cluster's system.
func TestGiveBackButton(t *testing.T) {
	s := needSuite(t)
	for _, off := range []bool{true, false} {
		t.Run("off "+map[bool]string{true: "yes", false: "no"}[off], func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType, off: off})
			d.changeRobot(func(s *fakehetzner.RobotServer) { s.NoStatus = true })
			d.orders(v1alpha1.GiveBackKeep, nil)
			ran := false
			h := d.goesOn("the end of try 3", func(h *v1alpha1.MeshiHost) bool {
				ran = ran || d.srv.System() != installtest.SystemOff
				return h.Status.GiveBack != nil && h.Status.GiveBack.Tries >= 3 && !v1alpha1.OperationActive(h)
			})
			if off && ran {
				t.Errorf("the server was off, and started: it saw %q", d.did())
			}
			if st := h.Status.GiveBack; !strings.Contains(st.Message, "its provider does not say whether it is off") || h.Spec.ConsumerRef == nil || st.StoppedAt != nil {
				t.Errorf("status.giveBack %+v", st)
			}
			d.mu.Lock()
			presses := slices.DeleteFunc(slices.Clone(d.switched), func(what string) bool { return !strings.HasPrefix(what, pressed+": ") })
			d.mu.Unlock()
			if want := map[bool][]string{true: {}, false: {pressed + ": " + installtest.SystemRunning}}[off]; !slices.Equal(presses, want) {
				t.Errorf("the power button was pressed %q, want %q", presses, want)
			}
			d.expectServer(installtest.SystemOff)
		})
	}
}

// TestGiveBackRecordLost: the record of the disks goes between two tries. The cluster's
// system was on them as the last try looked, and says so still: the host is held, whatever
// the order says of it, and with how far an erase came.
func TestGiveBackRecordLost(t *testing.T) {
	s := needSuite(t)
	for name, tc := range map[string]struct {
		erase func(*installtest.EraseAnswer)
		note  string
	}{
		"nothing was erased": {
			erase: func(e *installtest.EraseAnswer) { e.Refuse = "something has mounted sda" }, note: "took, so nothing was erased: they may hold its secrets",
		},
		"an erase had begun": {
			erase: func(e *installtest.EraseAnswer) { e.Looks, e.Fail = 1, map[string]string{"sda": "a write failed"} }, note: " % is done): what is left may hold its secrets",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := s.takenHost(t, rescueSetup{typ: robotType})
			d.erasesAs(tc.erase)
			d.orders(v1alpha1.GiveBackErase, func(o *v1alpha1.HostGiveBack) { o.Provisioned = false })
			d.waits(1)
			d.noRecord()
			h := d.given()
			d.expectEnded(h, "the server was switched off; nobody knows any more which of its disks clusters/worker-1 took")
			d.expectHeldBack(h, tc.note)
			d.expectServer(installtest.SystemOff)
		})
	}
}

// TestGiveBackSameAgain: somebody takes the claim away in the middle of an erase, and the
// same machine has its system installed there anew. What was known of that erase says
// nothing of the new system's disks: they are erased from their beginning.
func TestGiveBackSameAgain(t *testing.T) {
	s := needSuite(t)
	c, _ := s.clusterHost(t, rescueSetup{typ: robotType, machine: looksAtDisks(nil)}, nil)
	req := c.tries(nil)
	c.expectCluster(c.run(""), req)
	d := &takenHost{clusterHost: c}
	d.erasesAs(func(e *installtest.EraseAnswer) { e.Looks = -1 })
	d.orders(v1alpha1.GiveBackErase, nil)
	d.erasing()
	d.once()
	s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack = nil, nil })
	d.given()
	if d.record() == "" {
		t.Fatal("the record of the erase went with the claim")
	}
	d.erasesAs(nil)
	d.keepSurvey()
	decision := d.decideInstall(eraseWish)
	d.claimed("worker-1")
	d.tries(decision)
	if op := d.run("").Status.LastOperation; op.State != v1alpha1.OperationSucceeded {
		t.Fatalf("the second install ended %s: %s", op.State, op.Message)
	}
	if got := d.record(); got != "" {
		t.Errorf("after the second install the record of the erase is %q", got)
	}
	d.orders(v1alpha1.GiveBackErase, nil)
	h := d.goesOn("the end, or a try that failed", func(h *v1alpha1.MeshiHost) bool {
		st := h.Status.GiveBack
		return h.Spec.ConsumerRef == nil && isGiven(h) || st != nil && st.Tries > 0
	})
	if h.Spec.ConsumerRef != nil || h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostAvailable {
		t.Errorf("the second give-back: %s", d.state(h))
	}
	for _, disk := range d.srv.Disks().Disks {
		if disk.Word != umpdisks.Blank {
			t.Errorf("disk %s is %s", disk.Name, disk.Word)
		}
	}
}

// TestGiveBackNextClaim: somebody takes the claim away with kubectl right before one of
// meshi's writes, and the next machine claims the host at once. From then on nothing is
// done to the server: it is not restarted, not switched off, and no erase starts.
func TestGiveBackNextClaim(t *testing.T) {
	s := needSuite(t)
	for _, name := range []string{"erased on Robot", "erased on Cloud", "kept"} {
		path := giveBackPaths[name]
		var writes int
		t.Run(name, func(t *testing.T) {
			d := s.takenHost(t, rescueSetup{typ: path.typ})
			n := d.writing(nil, nil)
			path.starts(d)
			d.given()
			writes = *n
		})
		for n := 1; n <= writes; n++ {
			t.Run(fmt.Sprintf("%s, claimed before write %d", name, n), func(t *testing.T) {
				t.Parallel()
				d := s.takenHost(t, rescueSetup{typ: path.typ})
				saw := -1
				d.writing(func(at int, _ client.Object) {
					if at != n || d.host().Spec.GiveBack == nil {
						return
					}
					s.changeHost(t, d.key.Namespace, d.key.Name, func(h *v1alpha1.MeshiHost) { h.Spec.ConsumerRef, h.Spec.GiveBack, h.Spec.Hold = nil, nil, nil })
					d.claimed("worker-2")
					saw = len(d.srv.Effects())
				}, nil)
				path.starts(d)
				d.goesOn("the end", func(h *v1alpha1.MeshiHost) bool { return (saw >= 0 || isGiven(h)) && !v1alpha1.OperationActive(h) })
				if saw < 0 {
					return // (the claim was over by then)
				}
				for range 3 {
					d.clock.Add(max(d.once().RequeueAfter, time.Minute))
				}
				h := d.host()
				if c := h.Spec.ConsumerRef; c == nil || c.Name != "worker-2" || h.Spec.Hold != nil || h.Status.Phase != v1alpha1.HostClaimed {
					t.Errorf("the next claim: %s", d.state(h))
				}
				for _, e := range d.srv.Effects()[saw:] {
					if e != "disarm" {
						t.Errorf("the server saw %q since the next claim", d.srv.Effects()[saw:])
						break
					}
				}
			})
		}
	}
}

// TestGiveBackDeletionWaits: a host that somebody deletes while it is claimed says that it
// stays, and for what, once in an event and for as long as that is so in a condition.
func TestGiveBackDeletionWaits(t *testing.T) {
	s := needSuite(t)
	d := s.takenHost(t, rescueSetup{typ: robotType})
	d.once()
	drain(d.events)
	waiting := func() string {
		for _, c := range d.host().Status.Conditions {
			if c.Type == v1alpha1.ConditionDeleting {
				return string(c.Status) + " " + c.Reason + ": " + c.Message
			}
		}
		return ""
	}
	if got := waiting(); got != "" {
		t.Errorf("nobody deleted the host, and it has the condition %q", got)
	}
	if err := s.c.Delete(context.Background(), d.host()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		d.clock.Add(max(d.once().RequeueAfter, time.Hour))
	}
	if got, want := waiting(), "True Claimed: it goes once its server was given back: order that in spec.giveBack"; got != want {
		t.Errorf("the condition is %q, want %q", got, want)
	}
	told := slices.DeleteFunc(drain(d.events), func(e string) bool { return !strings.Contains(e, EventDeletionWaits) })
	if want := []string{"Warning DeletionWaits the host was deleted, and stays while clusters/worker-1 has it: it goes once its server was given back: order that in spec.giveBack"}; !slices.Equal(told, want) {
		t.Errorf("the events %q, want %q", told, want)
	}
	d.pause(true)
	d.orders(v1alpha1.GiveBackErase, nil)
	d.goesOn("the wait for the account", func(h *v1alpha1.MeshiHost) bool {
		return h.Status.GiveBack != nil && h.Status.GiveBack.State == v1alpha1.GiveBackWaiting
	})
	d.once()
	if got, want := waiting(), "True Claimed: it goes once its server was given back, which status.giveBack tells of"; got != want {
		t.Errorf("the condition is %q, want %q", got, want)
	}
}
