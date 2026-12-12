// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
)

func testRestarter(cancel func()) (*restarter, *[]string, *int) {
	var execArgs []string
	code := -1
	r := newRestarter(cancel, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.exe = func() (string, error) { return "/bin/self", nil }
	r.exec = func(_ string, argv, _ []string) error { execArgs = argv; return nil }
	r.exit = func(c int) { code = c }
	r.args = []string{"mimamori", "serve"}
	return r, &execArgs, &code
}

func TestRestartRunsShutdownThenExec(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r, execArgs, code := testRestarter(cancel)
	r.Restart()
	r.Restart() // idempotent
	select {
	case <-ctx.Done():
	default:
		t.Fatal("Restart did not cancel the serve context")
	}
	if *execArgs != nil {
		t.Fatal("exec ran before the shutdown finished")
	}
	r.after(nil) // serve has returned
	if !slices.Equal(*execArgs, r.args) {
		t.Errorf("exec argv %v, want %v", *execArgs, r.args)
	}
	// A real exec never returns; a mock that does counts as a failed exec.
	if *code != 75 {
		t.Errorf("exit code %d, want 75 after a returning exec", *code)
	}
}

func TestRestartExecErrorExits75(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	r, _, code := testRestarter(cancel)
	r.exec = func(string, []string, []string) error { return errors.New("boom") }
	r.Restart()
	r.after(nil)
	if *code != 75 {
		t.Errorf("exit code %d, want 75", *code)
	}
}

func TestNoRestartRequestedNoExec(t *testing.T) {
	_, cancel := context.WithCancel(context.Background())
	r, execArgs, code := testRestarter(cancel)
	r.after(nil)
	if *execArgs != nil || *code != -1 {
		t.Error("exec or exit without a restart request")
	}
}

func TestRestartConcurrentDoesNotPanic(*testing.T) {
	r, _, _ := testRestarter(func() {})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(r.Restart)
	}
	wg.Wait()
}
