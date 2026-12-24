// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// catchUp brings the database up to date when an older meshi has written it
// (migrate). It leaves a copy of it as it was beside it, which the older
// meshi still opens: the packages start a new version by themselves, so
// nobody may have made a backup before.
//
// The copy is whole and on the disk before the update is. Without it, as on
// a full disk, there is no update. An update that fails leaves the database
// as it was, and takes the copy away again: a service that is started again
// and again would fill the disk with them.
func (s *Store) catchUp(ctx context.Context, file string, steps []migration, objects int) error {
	var was versions
	copied := ""
	err := migrate(ctx, s.writer, steps, objects, func(have versions) (err error) {
		was = have
		copied, err = (&File{name: file, lock: s.lock}).keepOlder(ctx, have, time.Now())
		return err
	})
	if copied == "" {
		return err
	}
	if err != nil {
		// The database says whether it is what it was. When it cannot, the
		// copy stays.
		if now, readErr := versionsIn(context.WithoutCancel(ctx), s.writer); readErr == nil && now == was {
			_ = os.Remove(copied)
		}
		return err
	}
	s.log.Info("WARNING: this meshi has brought the database up to date, and an older one does not open it any more. "+
		"The copy is the database from before. To go back, stop meshi, put the older version in its place, "+
		"and have that one restore the copy (meshi database restore)", "file", file, "copy", copied, "opensWith", releaseOf(was))
	return nil
}

// olderSuffix is in the name of a copy that catchUp has made, before the
// release that opens it and the time.
const olderSuffix = ".for-"

// updatingSuffix begins the rest of the name of a copy that is not whole
// yet.
const updatingSuffix = ".updating"

// unfinished is that rest: what writeBeside adds, and the journal that
// SQLite leaves beside a copy when it is killed.
var unfinished = regexp.MustCompile(`^` + regexp.QuoteMeta(updatingSuffix) + `\.[0-9]+(-journal)?$`)

// keepOlder copies the database, whose versions are have, to a new file
// beside it, and returns its name. Like a Backup it is the database of one
// moment, in one file, for this user only. The caller keeps others from
// writing until the database is updated.
func (f *File) keepOlder(ctx context.Context, have versions, now time.Time) (name string, err error) {
	name = f.name + olderSuffix + releaseOf(have) + "-" + now.UTC().Format(keptTime)
	defer func() {
		if err != nil {
			name, err = "", fmt.Errorf("an older meshi wrote it, and this one updates it only once there is a copy of it from before. "+
				"Writing the copy %s: %w. Nothing has changed, and the older meshi still opens the database", name, advise(err))
		}
	}()
	first := name
	for n := 2; isThere(name); n++ {
		name = first + "-" + strconv.Itoa(n)
	}
	if err := f.dropUnfinished(); err != nil {
		return name, err
	}
	db, err := f.reader(ctx)
	if err != nil {
		return name, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tmp, _, err := copyInto(ctx, db, f.name+updatingSuffix, "") // which key it needs is not asked here
	if err != nil {
		return name, err
	}
	defer func() { _ = os.Remove(tmp) }() // it is gone when all went well
	if _, err := syncFile(tmp); err != nil {
		return name, err
	}
	if err := giveName(tmp, name); err != nil {
		return name, err
	}
	if err := syncDirectory(filepath.Dir(name)); err != nil {
		_ = os.Remove(name) // there will be no update
		return name, err
	}
	return name, nil
}

// isThere says whether something has the name file.
func isThere(file string) bool {
	_, err := os.Lstat(file)
	return err == nil
}

// dropUnfinished removes what a start that was killed has left of its
// copy: it is as large as the database, and nobody would look for it. A
// file with another name is not meshi's, such as somebody's own copy.
func (f *File) dropUnfinished() error {
	dir, base := filepath.Split(f.name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		rest, ours := strings.CutPrefix(e.Name(), base)
		if !ours || !unfinished.MatchString(rest) || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}
