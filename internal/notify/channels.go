// SPDX-License-Identifier: GPL-3.0-or-later

package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// HTTPDoer is the part of *http.Client the channels use.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

func orDefault(c HTTPDoer) HTTPDoer {
	if c == nil {
		return &http.Client{Timeout: 15 * time.Second}
	}
	return c
}

// post sends one request and turns a non-2xx answer into an error. The URL is a secret
// (it often holds a token), so errors never include it.
func post(ctx context.Context, c HTTPDoer, url string, body []byte, header map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", ErrPermanent)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	req.Header.Set("User-Agent", "mimamori")
	resp, err := c.Do(req)
	if err != nil {
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) && ue.Unwrap() != nil {
			err = ue.Unwrap() // net/http's *url.Error carries the URL
		}
		return fmt.Errorf("send: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	if resp.StatusCode/100 == 2 {
		return nil
	}
	err = fmt.Errorf("HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests &&
		resp.StatusCode != http.StatusRequestTimeout {
		return fmt.Errorf("%w: %w", err, ErrPermanent)
	}
	return err
}

// Ntfy publishes to an ntfy topic.
type Ntfy struct {
	url, token string
	c          HTTPDoer
}

// NewNtfy returns a notifier for the topic URL (e.g. https://ntfy.sh/topic). token is an
// optional access token. client may be nil.
func NewNtfy(url, token string, client HTTPDoer) *Ntfy {
	return &Ntfy{url: url, token: token, c: orDefault(client)}
}

// Name implements Notifier.
func (*Ntfy) Name() string { return "ntfy" }

var ntfyTags = map[Kind]string{
	Added: "inbox_tray", Completed: "white_check_mark", Stalled: "hourglass", Failed: "x",
	Attention: "warning", Unidentified: "question", TokenExpiry: "key", Test: "bell", Approval: "raised_hand",
}

func ntfyPriority(k Kind) string {
	switch k {
	case Failed, TokenExpiry:
		return "4"
	case Attention, Unidentified, Stalled, Approval:
		return "3"
	default:
		// Other kinds: default priority below.
	}
	return "2"
}

// Notify implements Notifier: the message is the body, the rest goes in headers.
func (n *Ntfy) Notify(ctx context.Context, e Event) error {
	h := map[string]string{"Title": headerSafe(e.Title), "Tags": ntfyTags[e.Kind], "Priority": ntfyPriority(e.Kind)}
	if n.token != "" {
		h["Authorization"] = "Bearer " + n.token
	}
	if a := ntfyActions(e.Actions); a != "" {
		h["Actions"] = a
	}
	if e.Click != "" {
		h["Click"] = headerSafe(e.Click)
	}
	return post(ctx, n.c, n.url, []byte(e.Message), h)
}

// ntfyActions renders buttons for ntfy's Actions header (at most three). A pressed "http"
// button sends its request from the ntfy app and then clears the notification.
func ntfyActions(as []Action) string {
	var parts []string
	for _, a := range as[:min(len(as), 3)] {
		label := strings.NewReplacer(",", " ", ";", " ").Replace(headerSafe(a.Label))
		if a.Post {
			parts = append(parts, "http, "+label+", "+headerSafe(a.URL)+", method=POST, clear=true")
		} else {
			parts = append(parts, "view, "+label+", "+headerSafe(a.URL))
		}
	}
	return strings.Join(parts, "; ")
}

// headerSafe keeps a title valid as an HTTP header value (ntfy reads UTF-8 headers).
func headerSafe(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c == 0x7f {
			b[i] = ' '
		}
	}
	return string(b)
}

// Discord posts an embed to a Discord webhook.
type Discord struct {
	url string
	c   HTTPDoer
}

// NewDiscord returns a notifier for a Discord webhook URL. client may be nil.
func NewDiscord(url string, client HTTPDoer) *Discord {
	return &Discord{url: url, c: orDefault(client)}
}

// Name implements Notifier.
func (*Discord) Name() string { return "discord" }

var discordColor = map[Kind]int{
	Added: 0x3498db, Completed: 0x2ecc71, Stalled: 0xe67e22, Failed: 0xe74c3c,
	Attention: 0xf1c40f, Unidentified: 0xf1c40f, TokenExpiry: 0xe74c3c, Test: 0x95a5a6,
}

// Notify implements Notifier.
func (d *Discord) Notify(ctx context.Context, e Event) error {
	emb := map[string]any{
		"title": clip(e.Title, 256), "description": clip(e.Message, 4000),
		"color": discordColor[e.Kind], "timestamp": e.at().Format(time.RFC3339),
		"footer": map[string]string{"text": "mimamori · " + string(e.Kind)},
	}
	body, err := json.Marshal(map[string]any{"username": "mimamori", "embeds": []any{emb}})
	if err != nil {
		return err
	}
	return post(ctx, d.c, d.url, body, map[string]string{"Content-Type": "application/json"})
}

// clip shortens s to at most n runes.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Webhook posts the event as JSON to any URL.
type Webhook struct {
	url, token string
	c          HTTPDoer
}

// NewWebhook returns a notifier for a generic JSON webhook; token, when set, is sent as a
// bearer token. client may be nil.
func NewWebhook(url, token string, client HTTPDoer) *Webhook {
	return &Webhook{url: url, token: token, c: orDefault(client)}
}

// Name implements Notifier.
func (*Webhook) Name() string { return "webhook" }

// WebhookPayload is the JSON body sent to the generic webhook.
type WebhookPayload struct {
	Event   string    `json:"event"`
	Title   string    `json:"title"`
	Message string    `json:"message"`
	Time    time.Time `json:"time"`
	Actions []Action  `json:"actions,omitempty"`
}

// Notify implements Notifier.
func (w *Webhook) Notify(ctx context.Context, e Event) error {
	body, err := json.Marshal(WebhookPayload{Event: string(e.Kind), Title: e.Title, Message: e.Message, Time: e.at(),
		Actions: e.Actions})
	if err != nil {
		return err
	}
	h := map[string]string{"Content-Type": "application/json"}
	if w.token != "" {
		h["Authorization"] = "Bearer " + w.token
	}
	return post(ctx, w.c, w.url, body, h)
}
