// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

type req struct {
	Header http.Header
	Body   string
	Path   string
}

type capture struct {
	srv *httptest.Server
	mu  sync.Mutex
	got []req
}

func (c *capture) reqs() []req {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]req(nil), c.got...)
}

func newCapture(t *testing.T, status int) *capture {
	t.Helper()
	c := &capture{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.got = append(c.got, req{r.Header.Clone(), string(b), r.URL.Path})
		c.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

var ev = Event{Kind: Completed, Title: "Done: Frieren", Message: "Episode 3.", Time: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}

func TestNtfy(t *testing.T) {
	c := newCapture(t, 200)
	if err := NewNtfy(c.srv.URL+"/topic", "tk_secret", nil).Notify(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	r := c.reqs()[0]
	if r.Path != "/topic" || r.Body != "Episode 3." || r.Header.Get("Title") != "Done: Frieren" ||
		r.Header.Get("Authorization") != "Bearer tk_secret" || r.Header.Get("Tags") != "white_check_mark" {
		t.Errorf("request %+v", r)
	}
}

func TestDiscord(t *testing.T) {
	c := newCapture(t, 204)
	if err := NewDiscord(c.srv.URL+"/hook", nil).Notify(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Embeds []struct {
			Title, Description string
			Color              int
		}
	}
	body := c.reqs()[0].Body
	if err := json.Unmarshal([]byte(body), &p); err != nil || len(p.Embeds) != 1 {
		t.Fatalf("body %q: %v", body, err)
	}
	if e := p.Embeds[0]; e.Title != "Done: Frieren" || e.Description != "Episode 3." || e.Color != discordColor[Completed] {
		t.Errorf("embed %+v", e)
	}
}

func TestWebhook(t *testing.T) {
	c := newCapture(t, 200)
	if err := NewWebhook(c.srv.URL, "tok", nil).Notify(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	r := c.reqs()[0]
	var p WebhookPayload
	if err := json.Unmarshal([]byte(r.Body), &p); err != nil || p.Event != "completed" || p.Title != ev.Title || !p.Time.Equal(ev.Time) {
		t.Errorf("payload %+v: %v", p, err)
	}
	if r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", r.Header)
	}
}

// A test notification is sent without a time; the payload carries now, not year 1.
func TestWebhookTestEventCarriesNow(t *testing.T) {
	c := newCapture(t, 200)
	if err := NewWebhook(c.srv.URL, "", nil).Notify(context.Background(), Event{Kind: Test, Title: "test"}); err != nil {
		t.Fatal(err)
	}
	var p WebhookPayload
	if err := json.Unmarshal([]byte(c.reqs()[0].Body), &p); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(p.Time); d < -time.Minute || d > time.Minute {
		t.Errorf("payload time %v is not within a minute of now", p.Time)
	}
}

func TestErrorsHideTheURL(t *testing.T) {
	c := newCapture(t, 404)
	err := NewWebhook(c.srv.URL+"/secret-token", "", nil).Notify(context.Background(), ev)
	if err == nil || strings.Contains(err.Error(), "secret-token") || !errors.Is(err, ErrPermanent) {
		t.Errorf("err %v", err)
	}
	c.srv.Close()
	err = NewWebhook(c.srv.URL+"/secret-token", "", nil).Notify(context.Background(), ev)
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("connection error leaks the URL: %v", err)
	}
}

func TestRetryThenSuccess(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	m := NewManager(Options{Enabled: map[Kind]bool{Completed: true}, Backoff: time.Millisecond}, NewWebhook(srv.URL, "", nil))
	m.Emit(context.Background(), ev)
	m.Close(5 * time.Second)
	if n.Load() != 3 {
		t.Errorf("attempts %d, want 3", n.Load())
	}
}

func TestPermanentFailureIsNotRetried(t *testing.T) {
	c := newCapture(t, 400)
	m := NewManager(Options{Enabled: map[Kind]bool{Completed: true}, Backoff: time.Millisecond}, NewWebhook(c.srv.URL, "", nil))
	m.Emit(context.Background(), ev)
	m.Close(5 * time.Second)
	if n := len(c.reqs()); n != 1 {
		t.Errorf("attempts %d, want 1", n)
	}
}

func TestEmitNeverBlocks(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	m := NewManager(Options{Enabled: map[Kind]bool{Completed: true}, Queue: 2, Attempts: 1}, NewWebhook(srv.URL, "", nil))
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			m.Emit(context.Background(), ev) // the queue overflows; extra events are dropped
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Emit blocked")
	}
	close(release)
	m.Close(5 * time.Second)
}

func TestDisabledKindsAndNilManager(t *testing.T) {
	c := newCapture(t, 200)
	m := NewManager(Options{Enabled: map[Kind]bool{Added: true}}, NewWebhook(c.srv.URL, "", nil))
	m.Emit(context.Background(), ev) // completed is off
	m.Close(time.Second)
	if n := len(c.reqs()); n != 0 {
		t.Errorf("disabled event sent %d times", n)
	}
	var nilM *Manager
	nilM.Emit(context.Background(), ev)
	nilM.Close(time.Second)
	if nilM.Enabled(Added) {
		t.Error("nil manager enabled")
	}
}

type memCache struct {
	mu sync.Mutex
	m  map[string]bool
}

func (c *memCache) CacheGet(_ context.Context, k string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m[k] {
		return []byte("1"), nil
	}
	return nil, store.ErrNotFound
}

func (c *memCache) CacheSet(_ context.Context, k string, _ []byte, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[k] = true
	return nil
}

func TestRepeatSuppression(t *testing.T) {
	c := newCapture(t, 200)
	cache := &memCache{m: map[string]bool{}}
	m := NewManager(Options{Enabled: map[Kind]bool{Attention: true}, Cache: cache}, NewWebhook(c.srv.URL, "", nil))
	a := Event{Kind: Attention, Title: "x", Key: "42", Repeat: time.Hour}
	m.Emit(context.Background(), a)
	m.Emit(context.Background(), a)
	b := a
	b.Key = "43"
	m.Emit(context.Background(), b)
	m.Close(5 * time.Second)
	if n := len(c.reqs()); n != 2 {
		t.Errorf("sent %d, want 2 (one repeat suppressed)", n)
	}
}

func TestDroppedEventIsNotSuppressed(t *testing.T) {
	release, arrived := make(chan struct{}), make(chan struct{}, 8)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		arrived <- struct{}{}
		<-release
	}))
	defer srv.Close()
	cache := &memCache{m: map[string]bool{}}
	m := NewManager(Options{Enabled: map[Kind]bool{Attention: true}, Queue: 1, Attempts: 1, Cache: cache}, NewWebhook(srv.URL, "", nil))
	ctx := context.Background()
	m.Emit(ctx, Event{Kind: Attention, Title: "blocker"})
	<-arrived // the worker holds the blocker; the queue is empty
	m.Emit(ctx, Event{Kind: Attention, Title: "filler"})
	keyed := Event{Kind: Attention, Title: "keyed", Key: "k", Repeat: time.Hour}
	m.Emit(ctx, keyed) // queue full: dropped, must not be remembered
	close(release)
	<-arrived // the filler was delivered, so the queue has room again
	m.Emit(ctx, keyed)
	m.Emit(ctx, keyed) // a repeat inside the window
	m.Close(5 * time.Second)
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, b := range bodies {
		if strings.Contains(b, `"keyed"`) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("keyed event delivered %d times, want 1; bodies %v", n, bodies)
	}
}

func TestNotifiersFromConfig(t *testing.T) {
	cfg := config.Notify{OnAdded: true}
	if ns, _ := Notifiers(cfg, nil); len(ns) != 0 {
		t.Errorf("channels without URL: %v", ns)
	}
	cfg.Ntfy.URL, cfg.Discord.URL, cfg.Webhook.URL = "http://a/b", "http://c/d", "http://e/f"
	ns, en := Notifiers(cfg, nil)
	if len(ns) != 3 || !en[Added] || en[Failed] {
		t.Errorf("ns %d, enabled %v", len(ns), en)
	}
}

// A live manager picks up channels changed after it started, at its next Refresh.
func TestRefreshRebuildsChannels(t *testing.T) {
	c := newCapture(t, 200)
	var mu sync.Mutex
	settings := config.Notify{OnCompleted: true}
	m := NewLive(func(context.Context) (config.Notify, error) {
		mu.Lock()
		defer mu.Unlock()
		return settings, nil
	}, nil, nil)
	ctx := context.Background()
	if err := m.Refresh(ctx); err != nil || m.Enabled(Completed) {
		t.Fatalf("no channel yet: %v %v", err, m.Enabled(Completed))
	}
	mu.Lock()
	settings.Webhook.URL = config.Secret(c.srv.URL + "/one")
	mu.Unlock()
	m.Emit(ctx, ev) // not refreshed yet: dropped
	if err := m.Refresh(ctx); err != nil || !m.Enabled(Completed) {
		t.Fatalf("after refresh: %v", err)
	}
	m.Emit(ctx, ev)
	for deadline := time.Now().Add(5 * time.Second); len(c.reqs()) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	settings.Webhook.URL = config.Secret(c.srv.URL + "/two")
	settings.OnCompleted = false
	mu.Unlock()
	if err := m.Refresh(ctx); err != nil || m.Enabled(Completed) {
		t.Fatalf("switch off: %v", err)
	}
	m.Emit(ctx, Event{Kind: Test, Title: "t"})
	m.Close(5 * time.Second)
	got := c.reqs()
	if len(got) != 2 || got[0].Path != "/one" || got[1].Path != "/two" {
		t.Errorf("requests %+v", got)
	}
}

func TestNtfyActions(t *testing.T) {
	c := newCapture(t, 200)
	e := Event{Kind: Approval, Title: "2 downloads wait", Message: "x", Click: "https://anime.lan/approvals", Actions: []Action{
		{Label: "Approve all", URL: "https://anime.lan/approval-link/tok.sig", Post: true},
		{Label: "Reject, all; now", URL: "https://anime.lan/approval-link/tok2.sig", Post: true},
		{Label: "Open queue", URL: "https://anime.lan/approvals"},
		{Label: "fourth", URL: "https://example.org"},
	}}
	if err := NewNtfy(c.srv.URL+"/topic", "", nil).Notify(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	h := c.reqs()[0].Header
	want := "http, Approve all, https://anime.lan/approval-link/tok.sig, method=POST, clear=true; " +
		"http, Reject  all  now, https://anime.lan/approval-link/tok2.sig, method=POST, clear=true; " +
		"view, Open queue, https://anime.lan/approvals"
	if h.Get("Actions") != want || h.Get("Click") != "https://anime.lan/approvals" || h.Get("Tags") != "raised_hand" {
		t.Errorf("headers %v", h)
	}
	// Without actions the header is absent.
	if err := NewNtfy(c.srv.URL+"/topic", "", nil).Notify(context.Background(), Event{Kind: Added, Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if got := c.reqs()[1].Header.Get("Actions"); got != "" {
		t.Errorf("Actions %q", got)
	}
}

// valCache keeps values, so a cleared (empty) entry reads as stored-but-empty.
type valCache struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (c *valCache) CacheGet(_ context.Context, k string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[k]
	if !ok {
		return nil, store.ErrNotFound
	}
	return v, nil
}

func (c *valCache) CacheSet(_ context.Context, k string, v []byte, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[k] = v
	return nil
}

func TestProblemSendsOnStartAndRecovery(t *testing.T) {
	for _, on := range []bool{true, false} {
		c := newCapture(t, 200)
		m := NewManager(Options{Enabled: map[Kind]bool{Problem: on}, Cache: &valCache{m: map[string][]byte{}}}, NewWebhook(c.srv.URL, "", nil))
		ctx := context.Background()
		boom := errors.New("boom")
		m.Problem(ctx, "backup", "the backup", boom)
		m.Problem(ctx, "backup", "the backup", boom) // repeat
		m.Problem(ctx, "backup", "the backup", nil)  // recovery
		m.Problem(ctx, "backup", "the backup", nil)  // nothing after
		m.Close(5 * time.Second)
		reqs := c.reqs()
		if !on {
			if len(reqs) != 0 {
				t.Errorf("switch off: sent %d", len(reqs))
			}
			continue
		}
		if len(reqs) != 2 || !strings.Contains(reqs[0].Body, "Problem: the backup") || !strings.Contains(reqs[0].Body, "boom") ||
			!strings.Contains(reqs[1].Body, "Recovered: the backup") {
			t.Errorf("sent %+v, want one Problem then one Recovered", reqs)
		}
	}
	var nilM *Manager
	nilM.Problem(context.Background(), "k", "x", errors.New("e"))
}

func TestProblemFailureWhileOffReportedWhenOn(t *testing.T) {
	c := newCapture(t, 200)
	m := NewManager(Options{Enabled: map[Kind]bool{Problem: false}, Cache: &valCache{m: map[string][]byte{}}}, NewWebhook(c.srv.URL, "", nil))
	ctx := context.Background()
	boom := errors.New("boom")
	m.Problem(ctx, "backup", "the backup", boom) // off: nothing sent, nothing stored
	m.opts.Enabled[Problem] = true
	m.Problem(ctx, "backup", "the backup", boom) // Problem
	m.Problem(ctx, "backup", "the backup", nil)  // Recovered
	m.Close(5 * time.Second)
	reqs := c.reqs()
	if len(reqs) != 2 || !strings.Contains(reqs[0].Body, "Problem: the backup") || !strings.Contains(reqs[1].Body, "Recovered: the backup") {
		t.Errorf("sent %+v, want one Problem then one Recovered", reqs)
	}
}

func TestProblemEndedWhileOffSendsNothing(t *testing.T) {
	c := newCapture(t, 200)
	m := NewManager(Options{Enabled: map[Kind]bool{Problem: false}, Cache: &valCache{m: map[string][]byte{}}}, NewWebhook(c.srv.URL, "", nil))
	ctx := context.Background()
	m.Problem(ctx, "backup", "the backup", errors.New("boom"))
	m.Problem(ctx, "backup", "the backup", nil)
	m.opts.Enabled[Problem] = true
	m.Problem(ctx, "backup", "the backup", nil)
	m.Close(5 * time.Second)
	if reqs := c.reqs(); len(reqs) != 0 {
		t.Errorf("sent %+v, want nothing", reqs)
	}
}

func TestProblemStateKeptWhileOff(t *testing.T) {
	c := newCapture(t, 200)
	enabled := map[Kind]bool{Problem: true}
	m := NewManager(Options{Enabled: enabled, Cache: &valCache{m: map[string][]byte{}}}, NewWebhook(c.srv.URL, "", nil))
	ctx := context.Background()
	boom := errors.New("boom")
	m.Problem(ctx, "backup", "the backup", boom) // stored and sent while on
	m.opts.Enabled[Problem] = false              // switched off
	m.Problem(ctx, "backup", "the backup", nil)  // recovers while off: state must clear
	m.opts.Enabled[Problem] = true               // switched back on
	m.Problem(ctx, "backup", "the backup", nil)  // no stale "Recovered"
	m.Close(5 * time.Second)
	reqs := c.reqs()
	if len(reqs) != 1 || !strings.Contains(reqs[0].Body, "Problem: the backup") {
		t.Errorf("sent %+v, want only the first Problem and no Recovered", reqs)
	}
}
