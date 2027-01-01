// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import "fmt"

// versions are what a database says about itself: which tables it has, and
// which objects.
type versions struct{ tables, objects int }

// format is what a meshi writes into a database.
type format struct {
	versions
	// crds is the hash of the CRDs that the version of the objects was last
	// decided for.
	crds string
	// after is the release that came before this format. The version of the
	// objects was decided for what has changed since then.
	after string
	// release is the release of meshi that writes this format. Without one,
	// no release does yet.
	release string
}

// formats are the formats of the releases, the newest first, and before
// them that of these sources while no release has it. The package's comment
// says when the version of the objects goes up. TestObjectVersion fails
// when the CRDs change, and says what to do here.
//
// The next release puts its name into the first line, or a line with its
// name before the others when nothing has changed since the last one, and
// writes the same into testdata/releases.txt. From then on that line stays
// as it is, and the next change needs a new one.
//
// Each has one line, and nothing is between them: so a merge conflicts when
// two pull requests change the CRDs, or when a release came in between. The
// tests fail when that was resolved with a number that was decided before
// the release, or with a release's line changed or lost.
var formats = []format{
	{versions{1, 5}, "91953856d2b4744c7bd72204dc0b7efd290088c8b2a71c3a8054899ad55fd0d6", "v0.1.0-rc.7", ""},
	{versions{1, 4}, "97913b799a0565c64561cdd8a5251d7d0ed4607f2a47f4322ba6f635d8d5ff25", "v0.1.0-rc.6", "v0.1.0-rc.7"},
	{versions{1, 3}, "74749d616b3e8046c2b3f1aff824baba922288b4a2b38544e123f6a043b74659", "v0.1.0-rc.5", "v0.1.0-rc.6"},
	{versions{1, 2}, "7c09103e8f304a48a73aa86316c108ce145f587b1a280699c1af05b51da299d5", "v0.1.0-rc.4", "v0.1.0-rc.5"},
	{versions{1, 1}, "b8e4b6169dba2c37f8373593d79b89ccbdbdedaeb012a72de8a008624eaf5ae5", "v0.1.0-rc.3", "v0.1.0-rc.4"},
	{versions{1, 1}, "b8e4b6169dba2c37f8373593d79b89ccbdbdedaeb012a72de8a008624eaf5ae5", "v0.1.0-rc.2", "v0.1.0-rc.3"},
	{versions{1, 1}, "17998bf37a2e4dfeb8060cd949696384f75e5a4e4ede9521470bc4e878045f20", "", "v0.1.0-rc.2"},
}

// objectVersion is the version of the objects' format. A meshi that knows
// less than a database says does not open it: it would drop the fields it
// does not know with its first write.
var objectVersion = formats[0].objects

// releaseOf names the newest release that writes databases of these
// versions, or the versions themselves when none does.
func releaseOf(v versions) string {
	for _, f := range formats {
		if f.versions == v && f.release != "" {
			return f.release
		}
	}
	return fmt.Sprintf("tables-%d-objects-%d", v.tables, v.objects)
}
