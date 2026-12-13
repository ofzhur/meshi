// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package secrets

import "errors"

// The causes of a failed read or write, for errors.Is. Every error of a
// Store is an *Error that wraps one of them.
var (
	// ErrNotFound: there is no secret at the location.
	ErrNotFound = errors.New("not found")
	// ErrDeleted: the secret's current version is deleted or destroyed
	// (vault).
	ErrDeleted = errors.New("deleted")
	// ErrForbidden: the backend denies meshi the access, or the secret is
	// one meshi must not use there (a system Secret named by an account,
	// an account's Secret named by a provider).
	ErrForbidden = errors.New("forbidden")
	// ErrUnavailable: the backend does not answer.
	ErrUnavailable = errors.New("unavailable")
	// ErrSealed: Vault is sealed.
	ErrSealed = errors.New("sealed")
	// ErrAuth: the backend refuses meshi's login.
	ErrAuth = errors.New("authentication failed")
	// ErrInvalid: the reference or the secret is malformed (a missing
	// key, a value that is not text, a bad name).
	ErrInvalid = errors.New("invalid")
	// ErrNotConfigured: the reference names a backend that is off.
	ErrNotConfigured = errors.New("backend not configured")
	// ErrNotBound: a managed secret belongs to another owner.
	ErrNotBound = errors.New("bound to another owner")
	// ErrConflict: the secret's version is no longer the one given.
	ErrConflict = errors.New("version conflict")
	// ErrExists: Create found a secret at the location.
	ErrExists = errors.New("already exists")
	// ErrNotManaged: meshi does not manage the secret, so it does not
	// change or remove it.
	ErrNotManaged = errors.New("not managed by meshi")
)

// Operations, for Error.Op.
const (
	OpHead    = "head"
	OpGet     = "get"
	OpKeys    = "keys"
	OpCreate  = "create"
	OpUpdate  = "update"
	OpBind    = "bind"
	OpDestroy = "destroy"
	OpDelete  = "delete"
)

// Error is the error of every Store operation. Its message names the
// operation, the location and the cause, never a value:
//
//	secrets: get secret meshi-system/meshi-auth-keyring: unavailable: connection refused
type Error struct {
	// Op is the operation: head, get, keys, create, update, bind,
	// destroy or delete.
	Op string
	// Location names the secret as Meta.Location does.
	Location string
	// Err is the cause: one of the Err variables, or an error that wraps
	// one with detail.
	Err error
}

func (e *Error) Error() string {
	msg := "secrets: " + e.Op
	if e.Location != "" {
		msg += " " + e.Location
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap returns the cause, for errors.Is and errors.As.
func (e *Error) Unwrap() error { return e.Err }
