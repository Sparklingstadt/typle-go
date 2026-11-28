// Package auth answers /api/auth/* and /api/account/signout-everywhere as typle-r's Better Auth does
// (src/server/betterAuth.ts and its plugins): the GitHub and Sparklingstadt ID logins, the development and demo logins,
// the session the screens read, and signing out. It writes Better Auth's own tables and cookie (signed with
// BETTER_AUTH_SECRET), so a login made here and one made by typle-r's Next.js are interchangeable, and the screens keep
// using Better Auth's client (src/lib/session.tsx) unchanged.
package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

	"github.com/sparklingstadt/typle-go/server/internal/session"
	"github.com/sparklingstadt/typle-go/server/internal/store"
)

// Store is what the logins need of the database (store.Store).
type Store interface {
	SignInUser(ctx context.Context, id store.LoginIdentity, now time.Time) (store.AuthUser, error)
	EnsureUser(ctx context.Context, u store.AuthUser, now time.Time) (store.AuthUser, bool, error)
	CreateSession(ctx context.Context, userID string, now, expires time.Time, ip, userAgent string) (store.AuthSession, error)
	Session(ctx context.Context, token string, now time.Time) (store.AuthSession, store.AuthUser, bool, error)
	DeleteSession(ctx context.Context, token string) error
	DeleteUserSessions(ctx context.Context, userID string) error
	SaveVerification(ctx context.Context, identifier, value string, now, expires time.Time) error
	TakeVerification(ctx context.Context, identifier string, now time.Time) (string, bool, error)
}

// Config is the logins' settings, read from the same environment variables as typle-r.
type Config struct {
	Store Store
	// Secret is BETTER_AUTH_SECRET; BaseURL is AUTH_URL's origin. Without either no login is answered (503).
	Secret  string
	BaseURL *url.URL
	// LocalLogin is the development login (LOCAL_DEVELOPMENT_LOGIN=1 at an http AUTH_URL of this machine);
	// DemoLogin is the shared demo account's (DEMO_LOGIN=1).
	LocalLogin, DemoLogin bool
	// GitHubID and GitHubSecret are AUTH_GITHUB_ID and AUTH_GITHUB_SECRET.
	GitHubID, GitHubSecret string
	// SIDIssuer, SIDID and SIDSecret are AUTH_SID_ISSUER, AUTH_SID_ID and AUTH_SID_SECRET.
	SIDIssuer, SIDID, SIDSecret string
	// GitHubEndpoints replaces GitHub's URLs in the tests.
	GitHubEndpoints *GitHubEndpoints
	// DemoCreated fills the demo account with its sample when its first login makes it, without waiting for the day's
	// reset (betterAuth.ts's demoLogin).
	DemoCreated func(ctx context.Context) error
	// CookieCache is how long the session_data cookie lets the API answer without reading the session row (300 s in
	// typle-r, COOKIE_CACHE_SECONDS may shorten it); 0 sets none.
	CookieCache time.Duration
	Now         func() time.Time
}

// GitHubConfigured and SIDConfigured are githubConfigured and sidConfigured of typle-r: whether each login is offered.
func (c Config) GitHubConfigured() bool { return c.GitHubID != "" && c.GitHubSecret != "" }
func (c Config) SIDConfigured() bool {
	return c.SIDIssuer != "" && c.SIDID != "" && c.SIDSecret != ""
}

// Handler answers the login paths.
type Handler struct {
	config  Config
	limiter *limiter
	sidMu   sync.Mutex
	sid     *oidc.Provider
}

func New(c Config) *Handler { return &Handler{config: c, limiter: newLimiter()} }

const (
	// sessionDays is how long a login lasts: 30 days from its start, never extended (betterAuth.ts's session).
	sessionLength = 30 * 24 * time.Hour
	// demoSessionLength is the demo login's: 2 days (src/server/demoLogin.ts).
	demoSessionLength = 2 * 24 * time.Hour
	// stateLength is how long a login may take at the provider.
	stateLength = 10 * time.Minute

	reloginCookie = "typle-sid-relogin"
	demoUserID    = "demo:shared"
)

// The made-up users of the development and demo logins, with the names typle-r gives them.
var (
	localUser = store.AuthUser{ID: "github:0", Name: "ローカル練習用"}
	demoUser  = store.AuthUser{ID: demoUserID, Name: "デモアカウント"}
)

func accountEmail(id string) string { return id + "@users.invalid" }

func (h *Handler) now() time.Time {
	if h.config.Now != nil {
		return h.config.Now()
	}
	return time.Now()
}

func (h *Handler) secure() bool { return h.config.BaseURL != nil && h.config.BaseURL.Scheme == "https" }

func (h *Handler) origin() string {
	if h.config.BaseURL == nil {
		return ""
	}
	return h.config.BaseURL.Scheme + "://" + h.config.BaseURL.Host
}

// cookieName is a Better Auth cookie's name: better-auth.<name>, with the __Secure- prefix at an HTTPS AUTH_URL.
func (h *Handler) cookieName(name string) string {
	if h.secure() {
		return "__Secure-better-auth." + name
	}
	return "better-auth." + name
}

// ServeHTTP answers /api/auth/* and /api/account/signout-everywhere. Every other path under /api/auth is a 404, as
// src/server/authPaths.ts answers the paths Better Auth serves but the app does not use.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/api/account/signout-everywhere" {
		if r.Method != http.MethodPost {
			methodNotAllowed(w, http.MethodPost)
			return
		}
		h.signOutEverywhere(w, r)
		return
	}
	route := strings.TrimPrefix(path, "/api/auth")
	type endpoint struct {
		method string
		serve  func(http.ResponseWriter, *http.Request)
	}
	endpoints := map[string]endpoint{
		"/get-session":     {http.MethodGet, h.getSession},
		"/sign-out":        {http.MethodPost, h.signOut},
		"/sign-in/social":  {http.MethodPost, h.signInSocial},
		"/callback/github": {http.MethodGet, func(w http.ResponseWriter, r *http.Request) { h.callback(w, r, "github") }},
		"/callback/sid":    {http.MethodGet, func(w http.ResponseWriter, r *http.Request) { h.callback(w, r, "sid") }},
	}
	if h.config.LocalLogin {
		endpoints["/sign-in/local"] = endpoint{http.MethodPost, func(w http.ResponseWriter, r *http.Request) { h.madeUpLogin(w, r, localUser, sessionLength) }}
	}
	if h.config.DemoLogin {
		endpoints["/sign-in/demo"] = endpoint{http.MethodPost, func(w http.ResponseWriter, r *http.Request) { h.madeUpLogin(w, r, demoUser, demoSessionLength) }}
	}
	e, ok := endpoints[route]
	if !ok || r.Method != e.method {
		refuse(w, http.StatusNotFound, "notFound")
		return
	}
	if allowed, wait := h.limiter.allow(clientIP(r), route, h.now()); !allowed {
		tooMany(w, wait)
		return
	}
	if h.config.Secret == "" || h.config.BaseURL == nil || h.config.Store == nil {
		refuse(w, http.StatusServiceUnavailable, "authUnavailable")
		return
	}
	// Better Auth refuses a write from another origin (trustedOrigins is AUTH_URL's only).
	if r.Method == http.MethodPost && !h.sameOrigin(r) {
		betterAuthError(w, http.StatusForbidden, "INVALID_ORIGIN", "Invalid origin")
		return
	}
	e.serve(w, r)
}

func (h *Handler) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		if referer, err := url.Parse(r.Header.Get("Referer")); err == nil && referer.Host != "" {
			origin = referer.Scheme + "://" + referer.Host
		}
	}
	return strings.EqualFold(origin, h.origin())
}

// --- the session ---

// sessionToken is the token of the request's session cookie when its signature checks out.
func (h *Handler) sessionToken(r *http.Request) (string, bool) {
	c, err := r.Cookie(h.cookieName("session_token"))
	if err != nil {
		return "", false
	}
	return session.Token(c.Value, h.config.Secret)
}

type sessionJSON struct {
	Session sessionBody `json:"session"`
	User    userBody    `json:"user"`
}

type sessionBody struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expiresAt"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	IPAddress *string   `json:"ipAddress"`
	UserAgent *string   `json:"userAgent"`
	UserID    string    `json:"userId"`
}

type userBody struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Email         string    `json:"email"`
	EmailVerified bool      `json:"emailVerified"`
	Image         *string   `json:"image"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func userJSON(u store.AuthUser) userBody {
	return userBody{ID: u.ID, Name: u.Name, Email: u.Email, EmailVerified: u.EmailVerified, Image: optional(u.Image), CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt}
}

// getSession is GET /api/auth/get-session: the session and its user, or null for a browser that is not signed in. The
// row is read every time (no cookie cache), so a session ended on another device stops at once. The demo account's
// sessions stop when its login is turned off.
func (h *Handler) getSession(w http.ResponseWriter, r *http.Request) {
	token, ok := h.sessionToken(r)
	if !ok {
		reply(w, http.StatusOK, nil)
		return
	}
	s, u, found, err := h.config.Store.Session(r.Context(), token, h.now())
	if err != nil {
		log.Printf("get-session: %v", err)
		betterAuthError(w, http.StatusInternalServerError, "FAILED_TO_GET_SESSION", "Failed to get session")
		return
	}
	if !found || (u.ID == demoUserID && !h.config.DemoLogin) {
		reply(w, http.StatusOK, nil)
		return
	}
	h.setCache(w, token, u)
	reply(w, http.StatusOK, sessionJSON{
		// Better Auth also answers the session's token here. The screens do not read it, and the cookie that holds it is
		// HttpOnly so that a script cannot: it is left out.
		Session: sessionBody{ID: s.ID, ExpiresAt: s.ExpiresAt, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
			IPAddress: optional(s.IPAddress), UserAgent: optional(s.UserAgent), UserID: s.UserID},
		User: userJSON(u),
	})
}

// startSession makes a session of the user and sets its cookie.
func (h *Handler) startSession(ctx context.Context, w http.ResponseWriter, r *http.Request, userID string, length time.Duration) error {
	now := h.now()
	s, err := h.config.Store.CreateSession(ctx, userID, now, now.Add(length), clientIP(r), r.UserAgent())
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: h.cookieName("session_token"), Value: session.Sign(s.Token, h.config.Secret),
		Path: "/", MaxAge: int(length.Seconds()), HttpOnly: true, Secure: h.secure(), SameSite: http.SameSiteLaxMode})
	return nil
}

// setCache gives the browser the cookie cache of the session of token (Better Auth sets it at each login and read).
func (h *Handler) setCache(w http.ResponseWriter, token string, u store.AuthUser) {
	if h.config.CookieCache <= 0 {
		return
	}
	value := session.CacheValue(token, session.Session{Sub: u.ID, Name: u.Name, Image: u.Image}, h.now().Add(h.config.CookieCache), h.config.Secret)
	http.SetCookie(w, &http.Cookie{Name: h.cookieName("session_data"), Value: value, Path: "/", MaxAge: int(h.config.CookieCache.Seconds()),
		HttpOnly: true, Secure: h.secure(), SameSite: http.SameSiteLaxMode})
}

// clearLogin removes this browser's login cookies: the session token and the cookie cache typle-r's Next.js may have set.
func (h *Handler) clearLogin(w http.ResponseWriter) {
	for _, name := range []string{"session_token", "session_data"} {
		http.SetCookie(w, &http.Cookie{Name: h.cookieName(name), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: h.secure(), SameSite: http.SameSiteLaxMode})
	}
}

// setRelogin leaves the cookie that makes the next Sparklingstadt ID login ask for the password (src/server/sidLogin.ts).
func (h *Handler) setRelogin(w http.ResponseWriter, on bool) {
	c := &http.Cookie{Name: reloginCookie, Value: "1", Path: "/", MaxAge: int(sessionLength.Seconds()), HttpOnly: true, Secure: h.secure(), SameSite: http.SameSiteLaxMode}
	if !on {
		c.Value, c.MaxAge = "", -1
	}
	http.SetCookie(w, c)
}

// signOut is POST /api/auth/sign-out: ends this browser's session and removes its cookies.
func (h *Handler) signOut(w http.ResponseWriter, r *http.Request) {
	if token, ok := h.sessionToken(r); ok {
		if err := h.config.Store.DeleteSession(r.Context(), token); err != nil {
			log.Printf("sign-out: %v", err)
			betterAuthError(w, http.StatusInternalServerError, "FAILED_TO_SIGN_OUT", "Failed to sign out")
			return
		}
	}
	h.clearLogin(w)
	h.setRelogin(w, true)
	reply(w, http.StatusOK, map[string]bool{"success": true})
}

// signOutEverywhere is POST /api/account/signout-everywhere (src/server/accountApi.ts): every session of the account
// ends and this browser's cookies go. The shared demo account cannot: that would sign every other visitor out.
func (h *Handler) signOutEverywhere(w http.ResponseWriter, r *http.Request) {
	if h.config.Secret == "" || h.config.BaseURL == nil || h.config.Store == nil {
		refuse(w, http.StatusServiceUnavailable, "authUnavailable")
		return
	}
	if !h.sameOrigin(r) {
		refuse(w, http.StatusForbidden, "forbiddenRequest")
		return
	}
	token, ok := h.sessionToken(r)
	if !ok {
		refuse(w, http.StatusUnauthorized, "loginRequired")
		return
	}
	_, u, found, err := h.config.Store.Session(r.Context(), token, h.now())
	switch {
	case err != nil:
		log.Printf("signout-everywhere: %v", err)
		refuse(w, http.StatusServiceUnavailable, "databaseUnavailable")
		return
	case !found || (u.ID == demoUserID && !h.config.DemoLogin):
		refuse(w, http.StatusUnauthorized, "loginRequired")
		return
	case u.ID == demoUserID:
		refuse(w, http.StatusForbidden, "demoAccount")
		return
	}
	if err := h.config.Store.DeleteUserSessions(r.Context(), u.ID); err != nil {
		log.Printf("signout-everywhere: %v", err)
		refuse(w, http.StatusServiceUnavailable, "databaseUnavailable")
		return
	}
	h.clearLogin(w)
	h.setRelogin(w, true)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Vary", "Cookie")
	w.WriteHeader(http.StatusNoContent)
}

// madeUpLogin is POST /api/auth/sign-in/local and /sign-in/demo: signs in as a user of no provider, made on first use.
func (h *Handler) madeUpLogin(w http.ResponseWriter, r *http.Request, made store.AuthUser, length time.Duration) {
	made.Email = accountEmail(made.ID)
	u, created, err := h.config.Store.EnsureUser(r.Context(), made, h.now())
	if err == nil && created && made.ID == demoUserID && h.config.DemoCreated != nil {
		err = h.config.DemoCreated(r.Context())
	}
	if err == nil {
		err = h.startSession(r.Context(), w, r, u.ID, length)
	}
	if err != nil {
		log.Printf("sign-in %s: %v", made.ID, err)
		betterAuthError(w, http.StatusInternalServerError, "FAILED_TO_CREATE_SESSION", "Failed to create session")
		return
	}
	reply(w, http.StatusOK, map[string]any{"user": map[string]string{"id": u.ID, "name": u.Name, "image": u.Image}})
}

// --- answers ---

// reply writes JSON as the app's Route Handlers do (no HTML escaping, a newline, never cached).
func reply(w http.ResponseWriter, status int, value any) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}

// refuse is the app's own refusal ({"error": key}).
func refuse(w http.ResponseWriter, status int, key string) {
	reply(w, status, map[string]string{"error": key})
}

// betterAuthError is a refusal in Better Auth's form, which its client reads as `error`.
func betterAuthError(w http.ResponseWriter, status int, code, message string) {
	reply(w, status, map[string]string{"code": code, "message": message})
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	refuse(w, http.StatusMethodNotAllowed, "methodNotAllowed")
}

// clientIP is the client's address, for the rate limit and the session row: the last X-Forwarded-For entry, which is
// the one the nearest proxy added (a load balancer that appends, or one that overwrites the header), else the peer's.
// The first entry is whatever the client sent, so it is never used: taking it would let anyone pick their own address
// and step around the limits. An entry that is not an IP address is ignored. Next.js passes a client's own header on
// unchanged, so in production a proxy that sets the header must stand in front of it (README).
func clientIP(r *http.Request) string {
	if values := r.Header.Values("X-Forwarded-For"); len(values) > 0 {
		entries := strings.Split(values[len(values)-1], ",")
		if ip := net.ParseIP(strings.TrimSpace(entries[len(entries)-1])); ip != nil {
			return ip.String()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

var errRefused = errors.New("login refused")
