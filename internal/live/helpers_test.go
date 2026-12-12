// SPDX-License-Identifier: GPL-3.0-or-later

//go:build live

package live

import (
	"context"
	"testing"
	"time"
)

// loadEnv returns the configuration, failing the test when a *_FILE cannot be read.
func loadEnv(t *testing.T) Env {
	t.Helper()
	e, err := LoadEnv()
	if err != nil {
		t.Fatalf("%s", MaskAll(err.Error(), nil))
	}
	return e
}

// logf logs through the secret mask. Every message in this package goes through it, and
// livereport additionally fails the run if a secret still shows up in the output.
func logf(t *testing.T, e Env, format string, args ...any) {
	t.Helper()
	t.Logf("%s", e.Mask(sprintf(format, args...)))
}

// fatalf fails the test with a masked message.
func fatalf(t *testing.T, e Env, format string, args ...any) {
	t.Helper()
	t.Fatalf("%s", e.Mask(sprintf(format, args...)))
}

// errorf marks the test failed with a masked message and goes on.
func errorf(t *testing.T, e Env, format string, args ...any) {
	t.Helper()
	t.Errorf("%s", e.Mask(sprintf(format, args...)))
}

// cleanupCtx is for cleanup code, which must run even when the test's own context is gone.
func cleanupCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 30*time.Second)
}
