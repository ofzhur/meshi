// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sqlstore

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/go-logr/logr"
)

// keyring has the keys of this process.
//
// Where one process has the database for itself, they are those of its key
// file, and only RotateKey changes both. On a server other processes seal too,
// each with a copy of the key file, and a person brings a new key to the copies
// while they run. So a shared ring reads its file again when that has changed,
// and when the database needs a key that the ring lacks. It never gives up a key
// that it has read: a file that is being written, or that is gone, takes nothing
// away from a meshi that runs.
type keyring struct {
	// Pointer has the keys: those of the file first, and in its order.
	atomic.Pointer[Keys]
	file   string
	log    logr.Logger
	shared bool

	mu sync.RWMutex
	// read is the file as it was when it was read last, or nil when it has to
	// be read again in any case. listed are the ids of the keys in it.
	read   fs.FileInfo
	listed []string
	// checked is the file as it was when its owner and its rights were looked
	// at last. The log warns of the same ones once.
	checked fs.FileInfo
	// unread says that the log has it that the file cannot be read, and missed
	// are the keys of which the log says that the file lacks them.
	unread bool
	missed map[string]bool
}

// missingKeyError says that a Secret needs a key that this process does not
// have. Others may have it, and the file may get it at any moment.
type missingKeyError struct{ id, file string }

func (e *missingKeyError) Error() string {
	return fmt.Sprintf("the key %s is not in the key file %s", e.id, e.file)
}

// hold has the keys that were read in the file from now on, beside those from
// before.
func (r *keyring) hold(keys Keys) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checked, _ = os.Stat(r.file) // whoever has read it has looked
	r.add(keys)
}

func (r *keyring) add(keys Keys) {
	r.listed = keys.ids()
	if before := r.Load(); before != nil {
		for _, k := range *before {
			if !keys.has(k.id) {
				keys = append(keys, k)
			}
		}
	}
	r.Store(&keys)
	for _, id := range r.listed {
		if r.missed[id] {
			delete(r.missed, id)
			r.log.Info("the key file has the key of the database now", "file", r.file, "key", id)
		}
	}
}

// ids are the ids of the keys in the file.
func (r *keyring) ids() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.listed
}

// refresh reads the file of a shared ring if it has changed, or always.
func (r *keyring) refresh(always bool) {
	if !r.shared {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st, err := os.Stat(r.file) // before reading: what changes after it is read again
	if err == nil && !always && sameFile(r.read, st) {
		return
	}
	var keys Keys
	if err == nil {
		log := r.log
		if sameFile(r.checked, st) && r.checked.Mode() == st.Mode() {
			log = logr.Discard()
		}
		keys, err = readKeys(r.file, log)
		r.checked, _ = os.Stat(r.file) // with the rights that it has now
	}
	if err != nil {
		r.read = nil
		if !r.unread {
			r.unread = true
			r.log.Error(err, "the key file of the database cannot be used; meshi goes on with the keys that it has read before, and does not start again without the file", "file", r.file)
		}
		return
	}
	if r.unread {
		r.unread = false
		r.log.Info("the key file of the database can be used again", "file", r.file)
	}
	r.read = st
	r.add(keys)
}

// sameFile says whether st is that file, unchanged. before may be nil.
func sameFile(before, st fs.FileInfo) bool {
	return before != nil && os.SameFile(before, st) && before.ModTime().Equal(st.ModTime()) && before.Size() == st.Size()
}

// find is the key with that id. A shared ring that lacks it looks into its file
// first, and the log says it once: until the key is there, each request for the
// Secret asks again.
func (r *keyring) find(id string) (Key, error) {
	k, ok := r.Load().find(id)
	if !ok {
		r.refresh(true)
		k, ok = r.Load().find(id)
	}
	if !ok || r.shared && !slices.Contains(r.ids(), id) {
		r.miss(id, ok)
	}
	if !ok {
		return Key{}, &missingKeyError{id: id, file: r.file}
	}
	return k, nil
}

// miss has the log say once that the file lacks the key id. known says that this
// process still has it.
func (r *keyring) miss(id string, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.missed[id] || slices.Contains(r.listed, id) {
		return
	}
	if r.missed == nil {
		r.missed = map[string]bool{}
	}
	r.missed[id] = true
	if known {
		r.log.Info("WARNING: the key file lacks a key that the database needs. This meshi has read it before and goes on, but it cannot start again: put the key back into the file",
			"file", r.file, "key", id)
		return
	}
	r.log.Error(nil, "the key file lacks a key that the database needs, and what is sealed with it cannot be read here: add the line of that key, from the key file of another meshi on this database or from a backup, and keep the lines that are there. This meshi reads the file again by itself",
		"file", r.file, "key", id)
}

// open decrypts what a Key of the database has sealed for bound. The error is a
// missingKeyError when that key may still come.
func (r *keyring) open(sealed, bound []byte) ([]byte, error) {
	if id := sealedWith(sealed); r.shared && isKeyID(id) {
		if _, err := r.find(id); err != nil {
			return nil, err
		}
	}
	return r.Load().open(sealed, bound)
}

// isKeyID says whether id can be that of a key. What is damaged has another one,
// for which nobody has to wait.
func isKeyID(id string) bool {
	return len(id) == keyIDSize && !slices.ContainsFunc([]byte(id), func(c byte) bool {
		return (c < '0' || c > '9') && (c < 'a' || c > 'f')
	})
}
