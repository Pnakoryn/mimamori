// SPDX-License-Identifier: GPL-3.0-or-later

package provider

import "errors"

// ErrUnauthorized means the service rejected the instance's credentials (or they are
// missing). Adapters return an error that matches it with errors.Is, so the core can tell
// "fix the credentials" from "the service is down" whatever the adapter.
var ErrUnauthorized = errors.New("credentials rejected")

// ErrNotFound means the service does not know what was asked for: an ID of another
// namespace, or an anime it has no entry for. Adapters return an error that matches it with
// errors.Is.
var ErrNotFound = errors.New("not found")

// Unauthorized returns an error with the message msg that matches ErrUnauthorized, for
// adapters that keep their own wording (and sentinel) for a failed login.
func Unauthorized(msg string) error { return &unauthorizedError{msg: msg} }

type unauthorizedError struct{ msg string }

func (e *unauthorizedError) Error() string { return e.msg }

func (e *unauthorizedError) Is(target error) bool { return target == ErrUnauthorized }
