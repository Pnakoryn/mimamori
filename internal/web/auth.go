// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/Pnakoryn/mimamori/internal/approval"
	"github.com/Pnakoryn/mimamori/internal/config"
	"github.com/Pnakoryn/mimamori/internal/store"
	"github.com/Pnakoryn/mimamori/internal/web/api"
	"github.com/Pnakoryn/mimamori/internal/web/route"
)

// Authentication (docs/API.md, "Authentication"). Every route except /healthz and the
// login endpoint needs a principal: an API token (Authorization: Bearer), a login session
// (cookie), or, in mode "none" on a loopback listen, nothing. Requests
// that change state and are authenticated by cookie also need the session's CSRF token.

const (
	sessionCookie = "mmr_session"
	csrfHeader    = "X-CSRF-Token"
	csrfField     = "csrf_token"
	tokenPrefix   = "mmr_"

	// MinPasswordLen and maxPasswordLen bound the admin password; bcrypt ignores bytes past 72.
	MinPasswordLen = 8
	maxPasswordLen = 72

	// LoginRequiredFile is the marker in data_dir that the login was switched on in the web
	// UI: while it exists the mode is password whatever the config file says. Only
	// deleting it on the server (with auth.mode = "none" and a restart) switches the login off.
	LoginRequiredFile = "login-required"
)

// authState holds what the middleware needs beyond the store.
type authState struct {
	mode   atomic.Pointer[string] // read through Mode; changed only by requireLogin
	ttl    time.Duration
	secure string
	limit  *loginLimiter
}

// newAuthState builds the auth state of c. The mode is password when c says so (or nothing),
// or when dataDir holds LoginRequiredFile or cannot be checked for it (fail closed).
func newAuthState(c config.Auth, dataDir string, log *slog.Logger) *authState {
	d := config.Defaults().Auth
	a := &authState{ttl: c.SessionTTL.Std(), secure: c.CookieSecure}
	mode := c.Mode
	if mode == "" {
		mode = config.AuthPassword // fail closed
	}
	if mode == config.AuthNone && dataDir != "" {
		if _, err := os.Stat(filepath.Join(dataDir, LoginRequiredFile)); err == nil {
			mode = config.AuthPassword
		} else if !errors.Is(err, fs.ErrNotExist) {
			log.Error("cannot check whether the login was switched on; requiring it", "file", LoginRequiredFile, "err", err)
			mode = config.AuthPassword
		}
	}
	a.mode.Store(&mode)
	if a.ttl <= 0 {
		a.ttl = d.SessionTTL.Std()
	}
	if a.secure == "" {
		a.secure = d.CookieSecure
	}
	maxFail, window := c.LoginMaxFailures, c.LoginWindow.Std()
	if maxFail <= 0 {
		maxFail = d.LoginMaxFailures
	}
	if window <= 0 {
		window = d.LoginWindow.Std()
	}
	a.limit = &loginLimiter{max: maxFail, window: window, fails: map[string][]time.Time{}}
	return a
}

// Mode is the auth mode in effect; it can change from none to password while the server runs.
func (a *authState) Mode() string { return *a.mode.Load() }

// requireLogin switches mode none to password and reports whether it did. It is the only
// change of the mode at runtime: any other mode stays as it is.
func (a *authState) requireLogin() bool {
	cur := a.mode.Load()
	if *cur != config.AuthNone {
		return false
	}
	pw := config.AuthPassword
	return a.mode.CompareAndSwap(cur, &pw)
}

// GenerateToken returns a new API token and the hash that is stored for it.
func GenerateToken() (token, hash string, err error) {
	raw, err := randomString(32)
	if err != nil {
		return "", "", err
	}
	token = tokenPrefix + raw
	return token, HashToken(token), nil
}

// HashToken is the stored form of a session id or API token. They carry 256 bits of
// randomness, so a plain SHA-256 is enough.
func HashToken(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// passwordCost is the bcrypt cost of new password hashes. Tests lower it: hashing at the
// default cost is a large share of the web tests' run time under -race.
var passwordCost = bcrypt.DefaultCost

// HashPassword checks the admin password against the length limits and bcrypt-hashes it.
func HashPassword(pw string) (string, error) {
	if len(pw) < MinPasswordLen {
		return "", errors.New("the password must have at least 8 characters")
	}
	if len(pw) > maxPasswordLen {
		return "", errors.New("the password must have at most 72 bytes")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), passwordCost)
	return string(h), err
}

// withAuth guards next.
func (s *Server) withAuth(next http.Handler) http.Handler {
	cop := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if publicPath(r.URL.Path) || (setupPath(r) && s.needsPassword(r.Context())) {
			next.ServeHTTP(w, r)
			return
		}
		p, status := s.identify(r)
		if p == nil {
			s.deny(w, r, status)
			return
		}
		// Mode none has no credential a foreign page lacks: refuse a Host that is not
		// this instance (DNS rebinding) and an unsafe request a browser marks cross-origin.
		if p.Via == "none" {
			if !s.hostAllowed(r) {
				route.WriteJSON(w, http.StatusForbidden, route.ErrBody{Error: "Host " + strconv.Quote(r.Host) +
					" is not an address of this instance; set base_url to the address you open it at"})
				return
			}
			if cop.Check(r) != nil {
				route.WriteJSON(w, http.StatusForbidden, route.ErrBody{Error: "cross-origin request refused"})
				return
			}
		}
		// Pages and forms (every path outside /api/ that is not public)
		// need admin for a token (ADR 0005 §3.2). The /api routes check their own scope.
		// Sessions and mode none are admin and pass.
		if p.Via == "token" && !p.Scope.Includes(store.ScopeAdmin) &&
			!publicPath(r.URL.Path) && !strings.HasPrefix(r.URL.Path, "/api/") {
			s.auditUIDenied(r, p)
			route.WriteJSON(w, http.StatusForbidden, route.ErrBody{Error: "this token's scope is " +
				string(p.Scope) + "; " + r.Method + " " + r.URL.Path + " needs admin"})
			return
		}
		if p.Via == "session" && unsafeMethod(r.Method) {
			if !sameOrigin(r) {
				route.WriteJSON(w, http.StatusForbidden, route.ErrBody{Error: "cross-origin request refused"})
				return
			}
			if !csrfOK(r, p.CSRF) {
				route.WriteJSON(w, http.StatusForbidden, route.ErrBody{Error: "missing or invalid CSRF token (header " + csrfHeader + ")"})
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(route.WithPrincipal(r.Context(), p)))
	})
}

// publicPath reports whether path needs no authentication: the health check, the login
// endpoints and page, the password reset (reset.go), and the static assets the login page uses.
func publicPath(path string) bool {
	return path == "/healthz" || path == "/favicon.ico" || path == "/api/auth/login" || path == "/login" ||
		path == "/login/reset" || path == "/login/reset/code" || strings.HasPrefix(path, "/static/") ||
		strings.HasPrefix(path, approval.LinkPath)
}

// identify returns the principal of the request, or nil and the status to answer with.
func (s *Server) identify(r *http.Request) (*route.Principal, int) {
	a := s.auth
	if a.Mode() == config.AuthNone {
		return &route.Principal{Via: "none", Scope: store.ScopeAdmin}, 0
	}
	if h := r.Header.Get("Authorization"); h != "" {
		scheme, tok, _ := strings.Cut(h, " ")
		if !strings.EqualFold(scheme, "Bearer") {
			return nil, http.StatusUnauthorized
		}
		t, err := s.o.Store.APITokenByHash(r.Context(), HashToken(strings.TrimSpace(tok)), s.now())
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				s.log.Error("token lookup failed", "err", err)
				return nil, http.StatusInternalServerError
			}
			return nil, http.StatusUnauthorized
		}
		return &route.Principal{Via: "token", User: "token:" + t.Name, Scope: t.Scope}, 0
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, http.StatusUnauthorized
	}
	sess, err := s.o.Store.GetSession(r.Context(), HashToken(c.Value), s.now())
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("session lookup failed", "err", err)
			return nil, http.StatusInternalServerError
		}
		return nil, http.StatusUnauthorized
	}
	return &route.Principal{Via: "session", User: "admin", CSRF: sess.CSRFToken, Scope: store.ScopeAdmin}, 0
}

// deny answers a request without a principal: a redirect to /login for browsers asking for
// a page, a JSON error for everything else.
func (s *Server) deny(w http.ResponseWriter, r *http.Request, status int) {
	if status == http.StatusInternalServerError {
		route.WriteJSON(w, status, route.ErrBody{Error: "authentication failed"})
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !strings.HasPrefix(r.URL.Path, "/api/") &&
		strings.Contains(r.Header.Get("Accept"), "text/html") {
		if s.needsPassword(r.Context()) {
			http.Redirect(w, r, "/setup", http.StatusSeeOther) // nobody can log in yet
			return
		}
		target := "/login"
		if p := r.URL.RequestURI(); p != "/" && localPath(p) { // the login returns there
			target += "?" + url.Values{"next": {p}}.Encode()
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	if s.auth.Mode() == config.AuthPassword && r.Method == http.MethodPost && r.URL.Path == "/setup/1" {
		// The setup code is spent once a password exists (ADR 0006 §2): say so, not "log in".
		route.WriteJSON(w, http.StatusConflict, route.ErrBody{Error: "an admin password is set; the setup code no longer works, log in instead"})
		return
	}
	if s.auth.Mode() == config.AuthPassword {
		w.Header().Set("WWW-Authenticate", `Bearer realm="mimamori"`)
	}
	route.WriteJSON(w, http.StatusUnauthorized, route.ErrBody{Error: "authentication required"})
}

func unsafeMethod(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return false
	}
	return true
}

// sameOrigin refuses requests whose Origin names another host. Requests without an Origin
// header (curl, same-origin navigations in old browsers) pass; the CSRF token still applies.
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// hostAllowed reports whether the Host of r names this instance: a loopback name or address,
// the host of base_url, the listen address, or the address the request arrived on. A page
// on a rebound DNS name reaches the instance under its own name and is refused. A request
// that came over no connection (no local address: an in-process call) is no browser's.
func (s *Server) hostAllowed(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return true
	}
	h := hostOnly(r.Host)
	if h == "" {
		return false
	}
	if l := strings.ToLower(h); l == "localhost" || strings.HasSuffix(l, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil && ip.IsLoopback() {
		return true
	}
	var base string
	if u, err := url.Parse(s.baseURL(r.Context())); err == nil {
		base = u.Hostname()
	}
	for _, own := range []string{base, hostOnly(s.o.Config.Listen), hostOnly(local.String())} {
		if own != "" && sameHost(h, own) {
			return true
		}
	}
	return false
}

// hostOnly drops the port and the IPv6 brackets of a host[:port].
func hostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]")
}

// sameHost compares two hosts: addresses by value (an IPv4-mapped IPv6 equals its IPv4),
// names case-insensitively.
func sameHost(a, b string) bool {
	ia, errA := netip.ParseAddr(a)
	ib, errB := netip.ParseAddr(b)
	if errA == nil && errB == nil {
		return ia.Unmap() == ib.Unmap()
	}
	return strings.EqualFold(a, b)
}

func csrfOK(r *http.Request, want string) bool {
	got := r.Header.Get(csrfHeader)
	if got == "" {
		got = r.PostFormValue(csrfField)
	}
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// --- client addresses ---

func peerAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip, _ := netip.ParseAddr(host)
	return ip.Unmap()
}

// clientIP is the address of the user: the connection peer. Forwarded headers are not read, so
// behind a reverse proxy every client shares the proxy's address (and its login lockout).
func clientIP(r *http.Request) string { return peerAddr(r).String() }

// cookieSecure reports whether the session cookie gets Secure: in mode "auto" when the
// request came in over TLS or base_url is https://. Forwarded headers are not read.
func (s *Server) cookieSecure(r *http.Request) bool {
	switch s.auth.secure {
	case "always":
		return true
	case "never":
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.HasPrefix(strings.ToLower(s.baseURL(r.Context())), "https://")
}

// --- login rate limit ---

// loginLimiter locks an address out after max failed logins within window. It is kept in
// memory: a restart forgives, which is acceptable for a single-user service.
type loginLimiter struct {
	max    int
	window time.Duration
	mu     sync.Mutex
	fails  map[string][]time.Time
}

// retryAfter returns how long ip must wait; 0 means it may try.
func (l *loginLimiter) retryAfter(ip string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	f := l.prune(ip, now)
	if len(f) < l.max {
		return 0
	}
	return f[0].Add(l.window).Sub(now)
}

func (l *loginLimiter) fail(ip string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.fails) > 10000 { // bound the memory a spray of addresses can take
		for k := range l.fails {
			l.prune(k, now)
		}
	}
	l.fails[ip] = append(l.prune(ip, now), now)
}

func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, ip)
}

// prune drops the failures that left the window; the caller holds mu.
func (l *loginLimiter) prune(ip string, now time.Time) []time.Time {
	f := l.fails[ip]
	i := 0
	for i < len(f) && !f[i].Add(l.window).After(now) {
		i++
	}
	f = f[i:]
	if len(f) == 0 {
		delete(l.fails, ip)
		return nil
	}
	l.fails[ip] = f
	return f
}

// --- endpoints ---

// login exchanges the admin password for a session cookie. It takes a JSON body
// {"password": "..."} or a form with a "password" field.
func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	csrf, expires, err := s.startSession(w, r)
	if err != nil {
		return err
	}
	route.WriteJSON(w, http.StatusOK, map[string]any{"csrf_token": csrf, "expires_at": expires.UTC()})
	return nil
}

// startSession checks the password of the request, creates a session and sets its cookie.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request) (csrf string, expires time.Time, err error) {
	if s.auth.Mode() != config.AuthPassword {
		return "", time.Time{}, badRequest("login is only used with auth.mode %q", config.AuthPassword)
	}
	if !sameOrigin(r) {
		return "", time.Time{}, &route.HTTPError{Status: http.StatusForbidden, Msg: "cross-origin request refused"}
	}
	ip := clientIP(r)
	if wait := s.auth.limit.retryAfter(ip, s.now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
		return "", time.Time{}, &route.HTTPError{Status: http.StatusTooManyRequests, Msg: "too many failed logins; try again later"}
	}
	var pw string
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var in struct {
			Password string `json:"password"`
		}
		if err := api.Decode(r, &in); err != nil {
			return "", time.Time{}, err
		}
		pw = in.Password
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, route.MaxBody)
		pw = r.PostFormValue("password")
	}
	hash, err := s.o.Store.AdminPasswordHash(r.Context())
	if errors.Is(err, store.ErrNotFound) {
		return "", time.Time{}, &route.HTTPError{Status: http.StatusServiceUnavailable, Msg: "no admin password is set; set it at /setup"}
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if len(pw) > maxPasswordLen || bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) != nil {
		s.auth.limit.fail(ip, s.now())
		s.log.Warn("failed login", "ip", ip)
		return "", time.Time{}, &route.HTTPError{Status: http.StatusUnauthorized, Msg: "invalid password"}
	}
	s.auth.limit.reset(ip)
	return s.createSession(w, r)
}

// createSession creates a session for the request and sets its cookie.
func (s *Server) createSession(w http.ResponseWriter, r *http.Request) (csrf string, expires time.Time, err error) {
	id, err := randomString(32)
	if err != nil {
		return "", time.Time{}, err
	}
	csrf, err = randomString(32)
	if err != nil {
		return "", time.Time{}, err
	}
	now := s.now()
	sess := store.Session{IDHash: HashToken(id), CSRFToken: csrf, CreatedAt: now, ExpiresAt: now.Add(s.auth.ttl)}
	if err := s.o.Store.CreateSession(r.Context(), sess); err != nil {
		return "", time.Time{}, err
	}
	http.SetCookie(w, s.sessionCookie(r, id, int(s.auth.ttl/time.Second)))
	return csrf, sess.ExpiresAt, nil
}

func (s *Server) sessionCookie(r *http.Request, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, //nolint:gosec // G124: HttpOnly and SameSite set; Secure follows TLS or an https base_url (cookie_secure auto) so plain-HTTP LAN logins work
		Secure: s.cookieSecure(r), SameSite: http.SameSiteLaxMode}
}

// logout ends the session of the request.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sessionCookie); err == nil {
		if err := s.o.Store.DeleteSession(r.Context(), HashToken(c.Value)); err != nil {
			return err
		}
	}
	http.SetCookie(w, s.sessionCookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// authSession tells who the request is and, for a session, the CSRF token to send.
func (s *Server) authSession(w http.ResponseWriter, r *http.Request) error {
	p := route.PrincipalOf(r)
	out := map[string]any{"mode": s.auth.Mode(), "via": p.Via, "user": p.User, "scope": p.Scope}
	if p.CSRF != "" {
		out["csrf_token"] = p.CSRF
	}
	route.WriteJSON(w, http.StatusOK, out)
	return nil
}
