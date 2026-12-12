// SPDX-License-Identifier: GPL-3.0-or-later

// Package providertest holds the checks every contract suite shares: the adapter's
// declaration and factory, and that secrets never leak into errors or formatted values.
package providertest

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/Pnakoryn/mimamori/internal/provider"
)

// CheckAdapter registers a in a fresh registry of version apiVersion, builds inst (which
// must be valid for a, with deps) and checks that an unknown setting is refused.
func CheckAdapter[T any](t *testing.T, apiVersion int, a provider.Adapter[T], inst provider.Instance, deps provider.Deps) T {
	t.Helper()
	r := provider.NewRegistry[T](a.Kind, apiVersion)
	if err := r.Register(a); err != nil {
		t.Fatalf("register: %v", err)
	}
	if inst.Kind == "" {
		inst.Kind = a.Kind
	}
	if inst.Type == "" {
		inst.Type = a.Type
	}
	if inst.Name == "" {
		inst.Name = a.Type
	}
	v, err := r.Build(inst, deps)
	if err != nil {
		t.Fatalf("build %s: %v", inst, err)
	}

	bad := inst
	bad.Settings = map[string]any{"no_such_setting": 1}
	for k, val := range inst.Settings {
		bad.Settings[k] = val
	}
	_, err = r.Build(bad, deps)
	if err == nil || !strings.Contains(err.Error(), "no_such_setting") {
		t.Errorf("an unknown setting was not refused (err = %v)", err)
	}
	if a.Singleton {
		other := inst
		other.Name = "other_" + inst.Name
		if _, err := r.Build(other, deps); err == nil {
			t.Errorf("a singleton adapter built an instance named %q", other.Name)
		}
	}
	return v
}

// NoSecrets fails the test when one of values, formatted with %v, %+v and %#v, contains one
// of the secrets. Use it on every error an adapter returns and on the adapter itself.
func NoSecrets(t *testing.T, secrets []string, what string, values ...any) {
	t.Helper()
	for _, v := range values {
		if v == nil {
			continue
		}
		for _, verb := range []string{"%v", "%+v", "%#v"} {
			s := fmt.Sprintf(verb, v)
			for _, secret := range secrets {
				if secret != "" && strings.Contains(s, secret) {
					t.Errorf("%s leaks a secret when formatted with %s", what, verb)
				}
			}
		}
	}
}

// Log captures what an adapter logs: pass Logger() as Deps.Log and hand String() to
// NoSecretsIn once the adapter has been exercised. The handler records at debug level, so
// even verbose output is checked.
type Log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Logger returns a logger that writes to l.
func (l *Log) Logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&lockedWriter{l}, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

type lockedWriter struct{ l *Log }

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.l.mu.Lock()
	defer w.l.mu.Unlock()
	return w.l.buf.Write(p)
}

// String is everything logged so far.
func (l *Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// NoSecretsIn fails the test when text (captured log output, a rendered page, a response
// body) contains one of the secrets.
func NoSecretsIn(t *testing.T, secrets []string, what, text string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			i := strings.Index(text, secret)
			t.Errorf("%s contains a secret: ...%s...", what, text[max(0, i-40):min(len(text), i+len(secret)+10)])
		}
	}
}
