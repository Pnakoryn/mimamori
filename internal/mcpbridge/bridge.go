// SPDX-License-Identifier: GPL-3.0-or-later

// Package mcpbridge is the stdio side of "mimamori mcp": a relay between an MCP
// client on stdin/stdout (Claude Desktop) and the /mcp endpoint of a running service. It
// forwards JSON-RPC messages unchanged and never opens the database.
package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultURL is the service address when none is given.
const DefaultURL = "http://127.0.0.1:8085"

// requestTimeout bounds one forwarded message, longer than the slowest tool. A variable so
// tests can shorten it.
var requestTimeout = 120 * time.Second

// Options configure Run.
type Options struct {
	// URL is the service ("http://host:port") or the full endpoint; "/mcp" is added to a
	// URL without a path.
	URL   string
	Token string
	// Stdio is the transport to the MCP client; nil uses the process's stdin and stdout.
	Stdio mcp.Transport
	// HTTP is the client for the service; nil uses http.DefaultClient's transport.
	HTTP *http.Client
	// Log receives one-line errors; nil discards them.
	Log io.Writer
}

// Endpoint returns the /mcp URL for a service URL.
func Endpoint(raw string) (string, error) {
	if raw == "" {
		raw = DefaultURL
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%q is not an http(s) URL", raw)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/mcp"
	}
	return u.String(), nil
}

// relay forwards messages from the client to the stateless service, one HTTP POST each.
type relay struct {
	endpoint string
	token    string
	client   *http.Client
	local    mcp.Connection
	log      io.Writer

	mu    sync.Mutex // serialises writes to the client: one whole message at a time
	logMu sync.Mutex // one log line at a time
}

// Run relays until stdin ends or ctx is done. Every message is forwarded in its own
// goroutine, so a slow call does not hold up a ping, a cancel or another call. A call the
// service cannot be asked, refuses with an HTTP error or does not answer within the
// timeout is answered with a JSON-RPC error, and the bridge keeps running. At EOF on
// stdin it waits for the calls in flight before it returns.
func Run(ctx context.Context, o Options) error {
	if o.Token == "" {
		return errors.New("no token: set MIMAMORI_MCP_TOKEN or --token-file")
	}
	endpoint, err := Endpoint(o.URL)
	if err != nil {
		return err
	}
	base := http.DefaultTransport
	if o.HTTP != nil && o.HTTP.Transport != nil {
		base = o.HTTP.Transport
	}
	stdio := o.Stdio
	if stdio == nil {
		stdio = &mcp.StdioTransport{}
	}
	local, err := stdio.Connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = local.Close() }()
	r := &relay{endpoint: endpoint, token: o.Token, client: &http.Client{Transport: base}, local: local, log: o.Log}

	var wg sync.WaitGroup
	defer wg.Wait() // before local.Close: in-flight calls still answer
	for {
		msg, err := local.Read(ctx)
		if err != nil {
			return streamErr(err)
		}
		wg.Go(func() { r.forward(ctx, msg) })
	}
}

// forward sends one message to the service and relays what comes back. A call that gets no
// response is answered with an error for its id; a notification is dropped.
func (r *relay) forward(ctx context.Context, msg jsonrpc.Message) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	answered, err := r.post(ctx, msg)
	if err == nil {
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("no answer from the service within %s", requestTimeout)
	}
	req, ok := msg.(*jsonrpc.Request)
	switch {
	case !ok:
		r.logf("error: %s (response dropped)", oneLine(err))
	case !req.IsCall():
		r.logf("error: %s (notification %q dropped)", oneLine(err), req.Method)
	default:
		r.logf("error: %s", oneLine(err))
		if !answered {
			r.write(ctx, &jsonrpc.Response{ID: req.ID, Error: &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: oneLine(err)}})
		}
	}
}

// post POSTs msg and writes every message of the answer (one JSON body or an event stream)
// to the client. answered reports whether a response was among them.
func (r *relay) post(ctx context.Context, msg jsonrpc.Message) (answered bool, err error) {
	data, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(data))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+r.token)
	setProtocolHeaders(req.Header, msg)
	resp, err := r.client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if detail := strings.Join(strings.Fields(string(body)), " "); detail != "" {
			return false, fmt.Errorf("the service answered %s: %s", resp.Status, detail)
		}
		return false, fmt.Errorf("the service answered %s", resp.Status)
	}
	ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch ct {
	case "application/json":
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return false, err
		}
		return r.relayData(ctx, body)
	case "text/event-stream":
		return r.relayEvents(ctx, resp.Body)
	}
	if call, ok := msg.(*jsonrpc.Request); ok && call.IsCall() {
		return false, fmt.Errorf("the service answered %s with content type %q", resp.Status, ct)
	}
	return false, nil // a notification or response: 202 Accepted, no body
}

// setProtocolHeaders sets the headers the SDK's client transport derives from a request
// that carries its protocol version in _meta (SEP-2575): Mcp-Protocol-Version, and from
// 2026-07-28 on Mcp-Method and, for a named call, Mcp-Name, which the service checks
// against the body. A request without that _meta field gets none.
func setProtocolHeaders(h http.Header, msg jsonrpc.Message) {
	req, ok := msg.(*jsonrpc.Request)
	if !ok || len(req.Params) == 0 {
		return
	}
	var p struct {
		Meta struct {
			Version string `json:"io.modelcontextprotocol/protocolVersion"`
		} `json:"_meta"`
		Name string `json:"name"` // tools/call, prompts/get
		URI  string `json:"uri"`  // resources/read
	}
	if json.Unmarshal(req.Params, &p) != nil || p.Meta.Version == "" {
		return
	}
	h.Set("Mcp-Protocol-Version", p.Meta.Version)
	if p.Meta.Version < "2026-07-28" { // dates in ISO form compare as strings
		return
	}
	h.Set("Mcp-Method", req.Method)
	switch req.Method {
	case "tools/call", "prompts/get":
		h.Set("Mcp-Name", p.Name)
	case "resources/read":
		h.Set("Mcp-Name", p.URI)
	}
}

// relayEvents writes the data of each server-sent event to the client.
func (r *relay) relayEvents(ctx context.Context, body io.Reader) (answered bool, err error) {
	br := bufio.NewReader(body)
	var data []byte
	for {
		line, rerr := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		// "event:", "id:", "retry:" and comments carry nothing to relay.
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, strings.TrimPrefix(rest, " ")...)
		}
		if (line == "" || rerr != nil) && len(data) > 0 { // end of an event
			ok, err := r.relayData(ctx, data)
			answered = answered || ok
			if err != nil {
				return answered, err
			}
			data = data[:0]
		}
		if errors.Is(rerr, io.EOF) {
			return answered, nil
		}
		if rerr != nil {
			return answered, rerr
		}
	}
}

// relayData decodes one message from the service and writes it to the client.
func (r *relay) relayData(ctx context.Context, data []byte) (answered bool, err error) {
	m, err := jsonrpc.DecodeMessage(data)
	if err != nil {
		return false, fmt.Errorf("undecodable answer from the service: %w", err)
	}
	r.write(ctx, m)
	_, answered = m.(*jsonrpc.Response)
	return answered, nil
}

// write sends one whole message to the client; a failure is logged, as stdin decides when
// the bridge ends. It is not cancelled with ctx: the error for a call that timed out must
// still go out.
func (r *relay) write(ctx context.Context, m jsonrpc.Message) {
	r.mu.Lock()
	err := r.local.Write(context.WithoutCancel(ctx), m)
	r.mu.Unlock()
	if err != nil {
		r.logf("error: write to the client: %s", oneLine(err))
	}
}

func (r *relay) logf(format string, a ...any) {
	if r.log == nil {
		return
	}
	r.logMu.Lock()
	defer r.logMu.Unlock()
	_, _ = fmt.Fprintf(r.log, format+"\n", a...)
}

// streamErr turns the end of a stream into a clean stop.
func streamErr(err error) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) || errors.Is(err, mcp.ErrConnectionClosed) {
		return nil
	}
	return errors.New(oneLine(err))
}

func oneLine(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }
