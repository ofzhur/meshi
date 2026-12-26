// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package hack has the tests of the scripts beside it.
package hack

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// testProgram stands for a package's test program: it lists its tests, or
// writes the flags that it is run with.
const testProgram = `#!/bin/sh
case "$*" in
"-test.short -test.list .") printf '%s\n' TestB TestA TestAB BenchmarkA FuzzA TestÄ ExampleA TestC ;;
*) echo "$@" ;;
esac
`

// TestParts: the parts together run every test of a package once, whatever
// their number, and the program gets the flags of go test besides.
func TestParts(t *testing.T) {
	program := filepath.Join(t.TempDir(), "some.test")
	if err := os.WriteFile(program, []byte(testProgram), 0o700); err != nil {
		t.Fatal(err)
	}
	all := []string{"TestB", "TestA", "TestAB", "FuzzA", "TestÄ", "ExampleA", "TestC"}
	for parts := 1; parts <= len(all)+1; parts++ {
		ran := map[string]int{}
		for part := 1; part <= parts; part++ {
			out, err := exec.Command("./test-part.sh", fmt.Sprintf("%d/%d", part, parts), program, "-test.timeout=25m0s").CombinedOutput()
			run, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "-test.timeout=25m0s -test.run ")
			if err != nil || !ok {
				t.Fatalf("part %d of %d: %v, %s", part, parts, err, out)
			}
			for _, name := range append(slices.Clone(all), "BenchmarkA") {
				if regexp.MustCompile(run).MatchString(name) {
					ran[name]++
				}
			}
		}
		for _, name := range all {
			if ran[name] != 1 {
				t.Errorf("%d parts run %s %d times", parts, name, ran[name])
			}
		}
		if len(ran) != len(all) {
			t.Errorf("%d parts run %v", parts, ran)
		}
	}
}

// TestPartRefused: a part that there is not, and a program that does not list
// its tests, or not them alone, fail: none passes for a part without tests.
func TestPartRefused(t *testing.T) {
	for _, part := range []string{"", "2", "0/4", "5/4", "2/4/6", "-1/4", "2/4 ", "a/b"} {
		out, err := exec.Command("./test-part.sh", part, "true").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "as in PART=2/5") {
			t.Errorf("PART=%s: %v, %s", part, err, out)
		}
	}
	if out, err := exec.Command("./test-part.sh", "1/4", "false").CombinedOutput(); err == nil {
		t.Errorf("a program that fails: %s", out)
	}
	program := filepath.Join(t.TempDir(), "some.test")
	for _, list := range []string{"", "a store starts ... TestA\nTestB\n", "TestA\nTestB\nthe store stopped\n"} {
		if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '"+list+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("./test-part.sh", "1/4", program).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "the names of its tests and nothing else") {
			t.Errorf("a program that lists %q: %v, %s", list, err, out)
		}
	}
}
