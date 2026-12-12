// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"log/slog"
	"os"
	"runtime"
	"sync"
	"syscall"
)

// exitRestart is EX_TEMPFAIL: the process could not re-exec itself, so it exits and lets the
// supervisor (systemd Restart=on-failure, a Docker restart policy) start it again
// (docs/adr/0006-simple-to-run.md §5).
const exitRestart = 75

// restarter turns POST /api/restart into a restart: the serve context is cancelled (the same
// path as SIGTERM), serve shuts down, and only then is the binary executed again.
type restarter struct {
	cancel    func()
	requested chan struct{}
	once      sync.Once
	exec      func(path string, argv, env []string) error // syscall.Exec in production
	exe       func() (string, error)                      // os.Executable
	exit      func(code int)                              // os.Exit
	args, env []string
	log       *slog.Logger
}

func newRestarter(cancel func(), log *slog.Logger) *restarter {
	return &restarter{cancel: cancel, requested: make(chan struct{}), exec: execSelf, exe: os.Executable,
		exit: os.Exit, args: os.Args, env: os.Environ(), log: log}
}

// Restart is Options.Restart: it asks serve to shut down. Repeated calls are harmless.
func (r *restarter) Restart() {
	r.once.Do(func() {
		close(r.requested)
		r.cancel()
	})
}

// after runs once serve has returned: when a restart was requested and serve shut down cleanly
// it re-executes the binary; if that is impossible (Windows, no executable path, exec error) it
// exits with code 75. It returns when no restart was requested or serve failed.
func (r *restarter) after(serveErr error) {
	select {
	case <-r.requested:
	default:
		return
	}
	if serveErr != nil {
		return
	}
	if runtime.GOOS == "windows" {
		r.exit(exitRestart)
		return
	}
	path, err := r.exe()
	if err == nil {
		r.log.Info("restarting", "path", path)
		err = r.exec(path, r.args, r.env)
	}
	r.log.Error("restart: cannot re-execute, exiting for the supervisor", "err", err, "code", exitRestart)
	r.exit(exitRestart)
}

func execSelf(path string, argv, env []string) error {
	if runtime.GOOS == "windows" {
		return syscall.EINVAL
	}
	return syscall.Exec(path, argv, env) //nolint:gosec // re-executes our own os.Executable()
}
