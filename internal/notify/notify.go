// SPDX-License-Identifier: GPL-3.0-or-later

// Package notify sends push notifications about what mimamori did or what needs
// the owner's attention: ntfy, a Discord webhook and a generic JSON webhook.
//
// Notifications never get in the way of the pipeline. Manager.Emit only queues the event
// (and drops it when the queue is full); a worker goroutine delivers it to every channel
// with retry and exponential backoff, and a channel that keeps failing is logged and given
// up on. Events that describe a lasting condition (a series needing attention, an expiring
// token) carry a Key and are sent again only after Repeat, remembered in the kv cache.
package notify

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
)

// Kind names an event type; each has an on_* switch in [notify].
type Kind string

// Event kinds.
const (
	Added        Kind = "added"        // a download was handed to the client
	Completed    Kind = "completed"    // a download finished
	Stalled      Kind = "stalled"      // a download was removed after making no progress for too long
	Failed       Kind = "failed"       // the client reports an error, or an add failed
	Attention    Kind = "attention"    // a series is held back until the user maps its files
	Unidentified Kind = "unidentified" // library files could not be identified
	TokenExpiry  Kind = "token_expiry" //nolint:gosec // G101: kind name, not a credential; the AniList token expires soon
	Approval     Kind = "approval"     // picks wait in the approval queue (mode "approve")
	DiskSpace    Kind = "disk_space"   // free space fell below min_free_space, or recovered
	GroupWait    Kind = "group_wait"   // a locked release group is late with an episode other groups have
	Problem      Kind = "problem"      // a run step or a scheduled backup started failing, or recovered
	Test         Kind = "test"         // sent by the Test button on Settings, Notifications; always enabled
)

// Action is a button of a notification: a link to open, or a request the channel sends
// when the button is pressed (only ntfy shows them).
type Action struct {
	Label string `json:"label"`
	URL   string `json:"url"`
	// Post makes the button send a POST request to URL instead of opening it.
	Post bool `json:"post,omitempty"`
}

// Event is one notification.
type Event struct {
	Kind    Kind
	Title   string
	Message string
	// Key and Repeat suppress repeats: an event with a Key is dropped when one with the
	// same Key was sent within Repeat. Without a Key every event is sent.
	Key    string
	Repeat time.Duration
	// Time is when the event happened; zero means now.
	Time time.Time
	// Actions are buttons (ntfy shows up to three); Click is the page a tap on the
	// notification opens.
	Actions []Action
	Click   string
}

// at is the event's time in UTC, now when it has none (a test sent straight to a channel).
func (e Event) at() time.Time {
	if e.Time.IsZero() {
		return time.Now().UTC()
	}
	return e.Time.UTC()
}

// Notifier delivers an event to one channel.
type Notifier interface {
	Name() string
	Notify(ctx context.Context, e Event) error
}

// Cache is the part of *store.Store used to remember sent events.
type Cache interface {
	CacheGet(ctx context.Context, key string) ([]byte, error)
	CacheSet(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// Options configure a Manager.
type Options struct {
	// Enabled are the event kinds to send; nil sends none.
	Enabled map[Kind]bool
	// Cache backs Key/Repeat; nil disables the suppression.
	Cache Cache
	// Attempts is how many times a delivery is tried (default 4); Backoff is the wait
	// before the second try, doubling each time (default 2s).
	Attempts int
	Backoff  time.Duration
	// Queue is the capacity of the event queue (default 64).
	Queue int
	Log   *slog.Logger
	// Channels, when set, supplies the channel settings so that they can change while the
	// service runs: Refresh rebuilds the notifiers when they differ from those in use, and
	// the on_* switches are taken from them too. HTTP is the client of rebuilt channels.
	Channels func(ctx context.Context) (config.Notify, error)
	HTTP     HTTPDoer
}

// Manager queues events and delivers them to its notifiers in the background. A nil
// *Manager is valid and does nothing.
type Manager struct {
	opts      Options
	nmu       sync.RWMutex // guards notifiers, channels and opts.Enabled
	notifiers []Notifier
	channels  channelKey // the settings notifiers were built from (Channels)
	queue     chan Event
	wg        sync.WaitGroup
	mu        sync.RWMutex // guards closed and the send on queue
	closed    bool
	cancel    context.CancelFunc
}

// NewManager starts a Manager with one worker. Close it to stop the worker.
//
//nolint:contextcheck // the worker outlives its creator's context so Close can drain the queue
func NewManager(opts Options, notifiers ...Notifier) *Manager {
	if opts.Attempts <= 0 {
		opts.Attempts = 4
	}
	if opts.Backoff <= 0 {
		opts.Backoff = 2 * time.Second
	}
	if opts.Queue <= 0 {
		opts.Queue = 64
	}
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{opts: opts, notifiers: notifiers, queue: make(chan Event, opts.Queue), cancel: cancel}
	m.wg.Add(1)
	go m.work(ctx)
	return m
}

// channelKey is the part of config.Notify the notifiers are built from.
type channelKey struct {
	Ntfy    config.NotifyNtfy
	Discord config.NotifyDiscord
	Webhook config.NotifyWebhook
}

// NewLive starts a Manager whose channels come from channels (see Options.Channels). It
// has none until the first Refresh.
func NewLive(channels func(ctx context.Context) (config.Notify, error), cache Cache, log *slog.Logger) *Manager {
	return NewManager(Options{Channels: channels, Cache: cache, Log: log})
}

// Refresh asks Options.Channels for the channel settings and rebuilds the notifiers when
// they changed. Events already queued go to the new channels. Without Channels it does
// nothing. On an error the notifiers in use stay.
func (m *Manager) Refresh(ctx context.Context) error {
	if m == nil || m.opts.Channels == nil {
		return nil
	}
	c, err := m.opts.Channels(ctx)
	if err != nil {
		return err
	}
	key := channelKey{c.Ntfy, c.Discord, c.Webhook}
	ns, enabled := Notifiers(c, m.opts.HTTP)
	m.nmu.Lock()
	defer m.nmu.Unlock()
	m.opts.Enabled = enabled
	if key != m.channels {
		m.notifiers, m.channels = ns, key
		names := make([]string, len(ns))
		for i, n := range ns {
			names[i] = n.Name()
		}
		m.opts.Log.Info("notification channels changed", "channels", names)
	}
	return nil
}

func (m *Manager) current() []Notifier {
	m.nmu.RLock()
	defer m.nmu.RUnlock()
	return m.notifiers
}

// Enabled reports whether events of kind k would be sent anywhere.
func (m *Manager) Enabled(k Kind) bool {
	if m == nil {
		return false
	}
	m.nmu.RLock()
	defer m.nmu.RUnlock()
	return len(m.notifiers) > 0 && (k == Test || m.opts.Enabled[k])
}

// Emit queues e and returns at once. It never blocks and never fails: an event of a
// disabled kind, a repeat within its window, or one that does not fit the queue is
// dropped (the last one with a warning).
func (m *Manager) Emit(ctx context.Context, e Event) {
	if !m.Enabled(e.Kind) {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	ck := ""
	if e.Key != "" && e.Repeat > 0 && m.opts.Cache != nil {
		ck = "notify:" + string(e.Kind) + ":" + e.Key
		_, err := m.opts.Cache.CacheGet(ctx, ck)
		if err == nil {
			return
		}
		if !errors.Is(err, store.ErrNotFound) {
			m.opts.Log.Warn("notify: cannot read sent events", "err", err)
		}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return
	}
	select {
	case m.queue <- e:
		// Remember it only once queued: a dropped event may be sent on its next occurrence.
		if ck != "" {
			if err := m.opts.Cache.CacheSet(ctx, ck, []byte("1"), e.Repeat); err != nil {
				m.opts.Log.Warn("notify: cannot remember sent event", "err", err)
			}
		}
	default:
		m.opts.Log.Warn("notify: queue full, dropping event", "kind", e.Kind, "title", e.Title)
	}
}

// problemTTL is how long a problem is remembered; an empty value means "fine".
const problemTTL = 400 * 24 * time.Hour

// Problem reports the state of one thing that can fail (key, e.g. "backup"): it sends
// one "Problem" event when err first appears and one "Recovered" event when it is gone,
// never one per check. The state is kept in the cache, so a restart does not resend. It is
// cleared on success also while the kind is off or no channel is set (nothing is sent then),
// so turning it on does not send a stale "Recovered"; a failure is stored only while sending,
// so an outage still going on when it is turned on is reported by the next failure.
func (m *Manager) Problem(ctx context.Context, key, what string, err error) {
	if m == nil || m.opts.Cache == nil {
		return
	}
	ck := "problem." + key
	v, gerr := m.opts.Cache.CacheGet(ctx, ck)
	if gerr != nil && !errors.Is(gerr, store.ErrNotFound) {
		m.opts.Log.Warn("notify: cannot read problem state", "err", gerr)
		return
	}
	stored := gerr == nil && len(v) > 0
	switch {
	case err != nil && !stored:
		if !m.Enabled(Problem) {
			return // not sending: store nothing, so the first failure after turning it on is reported
		}
		m.Emit(ctx, Event{Kind: Problem, Title: "Problem: " + what, Message: err.Error()})
		m.setProblem(ctx, ck, []byte("1"))
	case err == nil && stored:
		m.Emit(ctx, Event{Kind: Problem, Title: "Recovered: " + what, Message: "It works again."})
		m.setProblem(ctx, ck, nil)
	}
}

func (m *Manager) setProblem(ctx context.Context, ck string, v []byte) {
	if err := m.opts.Cache.CacheSet(ctx, ck, v, problemTTL); err != nil {
		m.opts.Log.Warn("notify: cannot remember problem state", "err", err)
	}
}

// Close delivers what is queued, waiting at most timeout, then stops the worker.
func (m *Manager) Close(timeout time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if !m.closed {
		m.closed = true
		close(m.queue)
	}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		m.cancel() // abandon the rest
		<-done
	}
	m.cancel()
}

func (m *Manager) work(ctx context.Context) {
	defer m.wg.Done()
	for e := range m.queue {
		for _, n := range m.current() {
			if err := m.deliver(ctx, n, e); err != nil {
				m.opts.Log.Warn("notify: giving up", "channel", n.Name(), "kind", e.Kind, "err", err)
			}
		}
	}
}

// deliver tries n.Notify up to Attempts times with doubling waits in between.
func (m *Manager) deliver(ctx context.Context, n Notifier, e Event) error {
	wait := m.opts.Backoff
	var err error
	for i := 0; i < m.opts.Attempts; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(wait):
			}
			wait *= 2
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = n.Notify(cctx, e)
		cancel()
		if err == nil || errors.Is(err, ErrPermanent) {
			return err
		}
		m.opts.Log.Debug("notify: attempt failed", "channel", n.Name(), "attempt", i+1, "err", err)
	}
	return err
}

// ErrPermanent marks errors that retrying cannot fix (a 4xx answer other than 408/429).
var ErrPermanent = errors.New("permanent failure")

// Notifiers builds the notifiers of the configured channels and the enabled kinds.
// client may be nil.
func Notifiers(c config.Notify, client HTTPDoer) ([]Notifier, map[Kind]bool) {
	var ns []Notifier
	if u := c.Ntfy.URL.Reveal(); u != "" {
		ns = append(ns, NewNtfy(u, c.Ntfy.Token.Reveal(), client))
	}
	if u := c.Discord.URL.Reveal(); u != "" {
		ns = append(ns, NewDiscord(u, client))
	}
	if u := c.Webhook.URL.Reveal(); u != "" {
		ns = append(ns, NewWebhook(u, c.Webhook.Token.Reveal(), client))
	}
	return ns, map[Kind]bool{
		Added: c.OnAdded, Completed: c.OnCompleted, Stalled: c.OnStalled, Failed: c.OnFailed,
		Attention: c.OnAttention, Unidentified: c.OnUnidentified, TokenExpiry: c.OnTokenExpiry,
		Approval: c.OnApproval, DiskSpace: c.OnDiskSpace, GroupWait: c.OnGroupWait,
		Problem: c.OnProblem,
	}
}
