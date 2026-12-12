// SPDX-License-Identifier: GPL-3.0-or-later

package mcpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// rpc is the part of a JSON-RPC message the tests look at.
type rpc struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (m rpc) String() string {
	if m.Error != nil {
		return fmt.Sprintf("id=%s error=%d %q", m.ID, m.Error.Code, m.Error.Message)
	}
	return fmt.Sprintf("id=%s result (%d bytes)", m.ID, len(m.Result))
}

type bridge struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	done  chan error
}

// startBridge runs the bridge against url with a pipe for stdin and stdout. Every line on
// stdout must be one whole JSON message.
func startBridge(t *testing.T, url string) *bridge {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	b := &bridge{t: t, in: inW, lines: make(chan string, 64), done: make(chan error, 1)}
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			b.lines <- sc.Text()
		}
		close(b.lines)
	}()
	go func() {
		b.done <- Run(context.Background(), Options{
			URL: url, Token: "secret",
			Stdio: &mcp.IOTransport{Reader: inR, Writer: outW},
			Log:   io.Discard,
		})
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return b
}

func (b *bridge) send(format string, a ...any) {
	b.t.Helper()
	if _, err := fmt.Fprintf(b.in, format+"\n", a...); err != nil {
		b.t.Fatalf("write stdin: %v", err)
	}
}

func (b *bridge) next() rpc {
	b.t.Helper()
	select {
	case line, ok := <-b.lines:
		if !ok {
			b.t.Fatal("stdout closed: the bridge stopped")
		}
		var m rpc
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			b.t.Fatalf("stdout line is not one JSON message: %v: %q", err, line)
		}
		return m
	case <-time.After(10 * time.Second):
		b.t.Fatal("no message on stdout")
	}
	return rpc{}
}

// stop closes stdin and expects a clean exit.
func (b *bridge) stop() {
	b.t.Helper()
	_ = b.in.Close()
	select {
	case err := <-b.done:
		if err != nil {
			b.t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		b.t.Fatal("bridge did not stop after EOF")
	}
}

// gate holds the "slow" call of fakeService: it reports the call on arrived, then answers
// once release is closed.
type gate struct{ arrived, release chan struct{} }

func newGate() *gate { return &gate{arrived: make(chan struct{}, 1), release: make(chan struct{})} }

// fakeService answers every call with a JSON result naming its method; "slow" waits for
// slow (nil: answers at once), "hang" never answers, and status (if set) refuses a request.
func fakeService(t *testing.T, status func(n int64) int, slow *gate) *httptest.Server {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "no token", http.StatusBadRequest)
			return
		}
		var m rpc
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if status != nil {
			if code := status(n.Add(1)); code != 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				_, _ = io.WriteString(w, `{"error":"authentication required"}`)
				return
			}
		}
		if m.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch m.Method {
		case "slow":
			if slow != nil {
				slow.arrived <- struct{}{}
				<-slow.release
			}
		case "hang":
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"method":%q,"pad":%q}}`, m.ID, m.Method, strings.Repeat("x", 8<<10))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRefusedRequestKeepsBridgeRunning(t *testing.T) {
	srv := fakeService(t, func(n int64) int {
		if n >= 2 {
			return http.StatusUnauthorized
		}
		return 0
	}, nil)
	b := startBridge(t, srv.URL)
	b.send(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	if m := b.next(); m.Error != nil || string(m.ID) != "1" {
		t.Fatalf("first call: %+v", m)
	}
	for _, id := range []string{"2", "3"} {
		b.send(`{"jsonrpc":"2.0","id":%s,"method":"tools/list"}`, id)
		m := b.next()
		if string(m.ID) != id || m.Error == nil || !strings.Contains(m.Error.Message, "401") {
			t.Fatalf("call %s: want a 401 error response, got %+v", id, m)
		}
	}
	// A refused notification is dropped, the bridge keeps running.
	b.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)
	b.send(`{"jsonrpc":"2.0","id":4,"method":"ping"}`)
	if m := b.next(); string(m.ID) != "4" || m.Error == nil {
		t.Fatalf("call 4: %+v", m)
	}
	b.stop()
}

func TestSlowCallDoesNotBlockPing(t *testing.T) {
	slow := newGate()
	b := startBridge(t, fakeService(t, nil, slow).URL)
	b.send(`{"jsonrpc":"2.0","id":1,"method":"slow"}`)
	<-slow.arrived
	b.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if m := b.next(); string(m.ID) != "2" {
		t.Fatalf("first response: want the ping (id 2), got %+v", m)
	}
	close(slow.release)
	if m := b.next(); string(m.ID) != "1" || m.Error != nil {
		t.Fatalf("second response: want the slow call (id 1), got %+v", m)
	}
	b.stop()
}

func TestHungCallTimesOut(t *testing.T) {
	old := requestTimeout
	requestTimeout = 300 * time.Millisecond
	t.Cleanup(func() { requestTimeout = old })

	b := startBridge(t, fakeService(t, nil, nil).URL)
	b.send(`{"jsonrpc":"2.0","id":1,"method":"hang"}`)
	if m := b.next(); string(m.ID) != "1" || m.Error == nil {
		t.Fatalf("hung call: want an error response, got %+v", m)
	}
	b.send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`)
	if m := b.next(); string(m.ID) != "2" || m.Error != nil {
		t.Fatalf("later call: %+v", m)
	}
	b.stop()
}

func TestEOFWaitsForInFlightCalls(t *testing.T) {
	slow := newGate()
	b := startBridge(t, fakeService(t, nil, slow).URL)
	b.send(`{"jsonrpc":"2.0","id":1,"method":"slow"}`)
	<-slow.arrived
	_ = b.in.Close()
	close(slow.release) // answered only after the EOF
	if m := b.next(); string(m.ID) != "1" || m.Error != nil {
		t.Fatalf("in-flight call after EOF: %+v", m)
	}
	b.stop()
}

func TestConcurrentResponsesAreWholeLines(t *testing.T) {
	b := startBridge(t, fakeService(t, nil, nil).URL)
	const calls = 50
	go func() {
		for i := 1; i <= calls; i++ {
			b.send(`{"jsonrpc":"2.0","id":%d,"method":"ping"}`, i)
		}
	}()
	seen := map[string]bool{}
	for range calls {
		m := b.next() // fails on a line that is not one JSON message
		if m.Error != nil || seen[string(m.ID)] {
			t.Fatalf("response %+v (seen before: %v)", m, seen[string(m.ID)])
		}
		seen[string(m.ID)] = true
	}
	b.stop()
}

// realServer is the SDK's stateless streamable server with an "echo" tool.
func realServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "v0"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, in struct {
		Text string `json:"text"`
	}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo " + in.Text}}}, nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{Stateless: true})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// TestRealServer goes through the SDK's stateless streamable server, which answers calls
// with an event stream.
func TestRealServer(t *testing.T) {
	b := startBridge(t, realServer(t).URL)
	b.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	if m := b.next(); string(m.ID) != "1" || m.Error != nil {
		t.Fatalf("initialize: %+v", m)
	}
	b.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	b.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`)
	m := b.next()
	if string(m.ID) != "2" || m.Error != nil || !strings.Contains(string(m.Result), "echo hi") {
		t.Fatalf("tools/call: %+v %s", m, m.Result)
	}
	b.stop()
}

// TestRealServerMetaProtocol sends calls of protocol 2026-07-28, which carry their version
// in _meta: the server refuses them without the matching Mcp-Protocol-Version, Mcp-Method
// and Mcp-Name headers.
func TestRealServerMetaProtocol(t *testing.T) {
	b := startBridge(t, realServer(t).URL)
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	b.send(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{%s}}`, meta)
	if m := b.next(); string(m.ID) != "1" || m.Error != nil || !strings.Contains(string(m.Result), `"echo"`) {
		t.Fatalf("tools/list: %+v %s", m, m.Result)
	}
	b.send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"},%s}}`, meta)
	if m := b.next(); string(m.ID) != "2" || m.Error != nil || !strings.Contains(string(m.Result), "echo hi") {
		t.Fatalf("tools/call: %+v %s", m, m.Result)
	}
	b.stop()
}
