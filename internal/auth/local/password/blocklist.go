// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package password

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"slices"
	"sync"
	"unicode/utf8"
)

// blocklistGz is the list of common passwords: the 100,000 most common
// passwords of Mark Burnett's ten million passwords, as SecLists has them
// (Passwords/Common-Credentials/xato-net-10-million-passwords-100000.txt,
// read on 2026-12-12, SHA-256 of the text
// 1472aafa2561df5e3293aee252aee3ca660c12b399a283cf808bb01b39be388b),
// unchanged and compressed with gzip -9 -n. SecLists' licence:
//
//	MIT License
//
//	Copyright (c) 2018 Daniel Miessler
//
//	Permission is hereby granted, free of charge, to any person obtaining a copy
//	of this software and associated documentation files (the "Software"), to deal
//	in the Software without restriction, including without limitation the rights
//	to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
//	copies of the Software, and to permit persons to whom the Software is
//	furnished to do so, subject to the following conditions:
//
//	The above copyright notice and this permission notice shall be included in all
//	copies or substantial portions of the Software.
//
//	THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
//	IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
//	FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
//	AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
//	LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
//	OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
//	SOFTWARE.
//
//go:embed blocklist.txt.gz
var blocklistGz []byte

// minListedLength is the least password.minLength allows: a listed
// password shorter than this is refused for its length anyway, so the
// list in memory leaves it out (about 39,000 of the 100,000 remain).
const minListedLength = 8

// blocklist is the list in memory, read at the first check: each
// password normalised and case-folded as Check takes a new one, sorted,
// without duplicates.
var blocklist = sync.OnceValue(func() []string {
	zr, err := gzip.NewReader(bytes.NewReader(blocklistGz))
	if err != nil {
		panic("password: the embedded list of common passwords is not gzip: " + err.Error())
	}
	var list []string
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		if s := fold(Normalize(sc.Text())); utf8.RuneCountInString(s) >= minListedLength {
			list = append(list, s)
		}
	}
	if err := sc.Err(); err != nil {
		panic("password: the embedded list of common passwords cannot be read: " + err.Error())
	}
	slices.Sort(list)
	return slices.Compact(list)
})

// common says whether folded, a normalised and case-folded password, is
// on the list of common passwords.
func common(folded string) bool {
	_, found := slices.BinarySearch(blocklist(), folded)
	return found
}
