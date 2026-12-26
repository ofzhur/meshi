// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package inspect

// rootSection is the script's section root: "memory" where the system that
// answers runs from memory, as a rescue system does, "disk" where it runs
// from a disk, and "unsure" where that cannot be told, or where the system
// has no awk. It reads two files, as every user may: the mounts
// (/proc/self/mountinfo), and whether ump's own rescue image is running
// (/etc/ump-rescue-version).
//
// A rescue system makes itself a new host key at each boot, so what is
// recorded of a server depends on the answer (Readings.InMemory). ump's
// library asks the same question (install.AskRoot), over a connection of its
// own library. The script asks it itself: an inspection logs in with its own
// client, which tries the key and then the password, and keeps a password
// out of every error. The answer has to come from the very login whose host
// key is at stake; from a second one, another system could answer.
const rootSection = `section root
` + rootQuestion

// rootQuestion is the question alone, for a POSIX shell.
const rootQuestion = rootOn + `image=0
[ ! -e /etc/ump-rescue-version ] || image=1
case $(root_on $image 2>/dev/null) in
memory*) echo memory ;;
disk*) echo disk ;;
*) echo unsure ;;
esac
`

// rootOn is ump's function root_on (install/survey.sh of v0.13.0), word for
// word: what / is on, as a word and what mountinfo says of it: "memory", also
// where it comes over the network; "disk ..."; or "unsure ...", where neither
// can be seen from here. Its argument is 1 in ump's own image.
//
// What an overlay writes to says where it is. Where that place is hidden, it
// is in memory in ump's image, and in another system when no disk is mounted
// at all. A part of it that is seen on a disk decides before that:
// overlayroot and ostree run so from the server's own disk. So do
// systemd.volatile=yes and NixOS with a / in memory, by their programs in
// /usr and /nix; but not ump's image, where the installer of a NixOS binds
// the new system's /nix from the disk to /nix.
//
// It is a copy: ump sends survey.sh to servers, and promises nothing about
// the functions in it. TestRootOnAsUmp says when ump's differs.
const rootOn = `root_on() {
	awk -v image="$1" '
		{
			for (i = 7; i < NF && $i != "-"; i++);
			split($3, dev, ":")
			type[$5] = $(i + 1)
			src[$5] = $(i + 2)
			opts[$5] = $(i + 3)
			# neither a memory disk, a loop, a CD, a network disk nor the
			# snapshots over a loop that a live system of dracut runs on, by
			# their whole names: a volume group may be called live
			disk[$5] = $(i + 1) == "zfs" || $(i + 1) != "iso9660" && $(i + 2) ~ "^/dev/" && $(i + 2) !~ "^/dev/(loop|sr|z?ram|nbd|fuse)" && $(i + 2) !~ "^/dev/mapper/live-(rw|ro|base|osimg-min)$" && dev[1] !~ /^(1|7|11|43)$/
		}
		function seen(at) { return type[at] " on " src[at] }
		# the mount that has a path: "" for that of /, which hides the
		# folders of an overlay
		function mount(path, at, on) {
			for (at in type) if (at != "/" && index(path "/", at "/") == 1 && length(at) > length(on)) on = at
			return on
		}
		END {
			t = type["/"]
			if (t == "") { print "unsure no / among its mounts"; exit }
			if (disk["/"]) { print "disk " seen("/"); exit }
			n = split("/usr /nix", dir, " ")
			if (!image) for (i = 1; i <= n; i++) if (disk[dir[i]]) { print "disk " t " with " dir[i] ", " seen(dir[i]); exit }
			if (t != "overlay") {
				print (t ~ /^(rootfs|tmpfs|ramfs|nfs4?)$/ ? "memory" : "unsure " seen("/"))
				exit
			}
			up = ""
			n = split(opts["/"], opt, ",")
			for (i = 1; i <= n; i++) {
				key = path = opt[i]
				sub(/[+]?=.*/, "", key)
				if (key !~ /^(upper|lower|data)dir$/) continue
				sub(/^[^=]*=/, "", path)
				k = split(path, dir, ":")
				if (key == "upperdir") { k = 1; dir[1] = up = path }
				for (j = 1; j <= k; j++) if (disk[on = mount(dir[j])]) { print "disk overlay with " on ", " seen(on); exit }
			}
			if (up == "") { print "unsure overlay that writes nowhere"; exit }
			on = mount(up)
			if (on != "") {
				print (type[on] ~ /^(rootfs|tmpfs|ramfs|nfs4?)$/ ? "memory" : "unsure overlay that writes to " on ", " seen(on))
				exit
			}
			if (!image) for (on in disk) if (disk[on]) { print "unsure overlay that hides where it writes to, beside " on ", " seen(on); exit }
			print "memory"
		}' /proc/self/mountinfo
}
`
