// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
)

// ChangeReader is a Reader that reads a secret's values only when its
// version changed, in one request (the kubernetes backend: one GET).
// ReadIfChanged uses it when the Reader has it.
type ChangeReader interface {
	// ReadIfChanged is ReadIfChanged for this reader.
	ReadIfChanged(ctx context.Context, ref Ref, known string) (Meta, map[string][]byte, error)
}

// readIfChangedAttempts bounds the Head and Get pairs ReadIfChanged makes
// when the secret changes between the two.
const readIfChangedAttempts = 3

// ReadIfChanged returns the secret's values only when its version differs
// from known; otherwise its Meta and nil values. known "" always reads
// the values.
//
// A Reader that is a ChangeReader does it in one request. Any other is
// asked for the Meta first, then for the values of the version the Meta
// named, so that values and version always belong together; when the
// secret changes between the two, it asks again (at most three times,
// then the ErrConflict stands).
func ReadIfChanged(ctx context.Context, r Reader, ref Ref, known string) (Meta, map[string][]byte, error) {
	if cr, ok := r.(ChangeReader); ok {
		return cr.ReadIfChanged(ctx, ref, known)
	}
	var (
		meta Meta
		err  error
	)
	for range readIfChangedAttempts {
		meta, err = r.Head(ctx, ref)
		if err != nil {
			return meta, nil, err
		}
		if known != "" && meta.Version == known {
			return meta, nil, nil
		}
		var data map[string][]byte
		meta, data, err = r.Get(ctx, ref, meta.Version)
		if !errors.Is(err, ErrConflict) {
			return meta, data, err
		}
	}
	return meta, nil, err
}
