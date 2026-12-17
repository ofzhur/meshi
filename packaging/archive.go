// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"os"
	"time"
)

// file is one of an archive: its name there, where it comes from, and its
// rights.
type file struct {
	name, from string
	mode       int64
}

// writeArchive writes files into the directory dir of a new archive. They
// belong to root and have the time at, whoever builds them.
func writeArchive(name, dir string, files []file, at time.Time) (err error) {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	z, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		return err
	}
	t := tar.NewWriter(z)
	header := tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755, ModTime: at, Uname: "root", Gname: "root", Format: tar.FormatUSTAR}
	if err := t.WriteHeader(&header); err != nil {
		return err
	}
	for _, in := range files {
		text, err := os.ReadFile(in.from)
		if err != nil {
			return err
		}
		h := header
		h.Typeflag, h.Name, h.Mode, h.Size = tar.TypeReg, dir+"/"+in.name, in.mode, int64(len(text))
		if err := t.WriteHeader(&h); err != nil {
			return err
		}
		if _, err := t.Write(text); err != nil {
			return err
		}
	}
	return errors.Join(t.Close(), z.Close())
}
