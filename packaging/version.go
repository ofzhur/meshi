// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"regexp"
	"strings"
)

// described is a version as git describe --tags --dirty says it: the tag,
// the number of commits after it with the last one's name, and -dirty.
var described = regexp.MustCompile(`^v([0-9]+\.[0-9]+\.[0-9]+)(-[0-9A-Za-z.]+)??(?:-([0-9]+)-g([0-9a-f]+))?(-dirty)?$`)

// versions are the version as the names of the files have it, and as the
// packages do. There a pre-release comes before its release, as ~ does in
// deb and rpm, and a build after a tag comes after that and before the
// next one: v0.2.0-rc.1 is 0.2.0~rc.1, and v0.2.0-3-gabc1234 is
// 0.2.0+3.gabc1234. A file's name keeps the -, as GitHub replaces a ~.
func versions(version string) (release, packaged string, err error) {
	m := described.FindStringSubmatch(version)
	if m == nil {
		return "", "", fmt.Errorf("the version %q is none that a package can have: use a tag such as v0.2.0 or v0.2.0-rc.1, or a build after one (make VERSION=v0.2.0 ...)", version)
	}
	var parts []string
	if m[3] != "" {
		parts = append(parts, m[3], "g"+m[4])
	}
	if m[5] != "" {
		parts = append(parts, "dirty")
	}
	build := ""
	if len(parts) > 0 {
		build = "+" + strings.Join(parts, ".")
	}
	return m[1] + m[2] + build, m[1] + strings.Replace(m[2], "-", "~", 1) + build, nil
}

// showVersions prints versions as the packages have them, for the test that
// dpkg and rpm sort them so.
func showVersions(args []string) error {
	for _, version := range args {
		_, packaged, err := versions(version)
		if err != nil {
			return err
		}
		fmt.Println(packaged)
	}
	return nil
}
