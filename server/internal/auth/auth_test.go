package auth_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sparklingstadt/typle-go/server/internal/auth"
	"github.com/sparklingstadt/typle-go/server/internal/store"
	"github.com/sparklingstadt/typle-go/server/internal/web"
)

// These tests sign in against a real database (TYPLE_TEST_DATABASE_URL, migrated with scripts/migrate-test-db.sh) and a
// made-up GitHub, and check that the API (server/internal/web) reads the sessions the logins make.

const secret = "test-secret-for-the-login-cookie-0123456789"

type harness struct {
	t        *testing.T
	server   *httptest.Server
	client   *http.Client
	store    *store.Store
	githubID string
	name     string
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	connection := os.Getenv("TYPLE_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("TYPLE_TEST_DATABASE_URL is not set")
	}
	s, err := store.OpenApp(context.Background(), connection)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// digits is a run of 12 decimal digits from a random id, so each test's GitHub user (and its rows) is its own.
func digits(s string) string {
	var b strings.Builder
	for _, c := range s[:12] {
		b.WriteByte(byte('0' + int(c)%10))
	}
	return b.String()
}

func newHarness(t *testing.T, mutate func(*auth.Config)) *harness {
	t.Helper()
	h := &harness{t: t, store: openStore(t), githubID: "9" + digits(store.NewID()), name: "Octo Cat"}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			r.ParseForm()
			if r.Form.Get("code") != "good-code" || r.Form.Get("code_verifier") == "" {
				http.Error(w, "bad code", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"access_token":"gh-token","token_type":"bearer"}`))
		case "/user":
			if r.Header.Get("Authorization") != "Bearer gh-token" {
				http.Error(w, "no token", http.StatusUnauthorized)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"id": json.Number(h.githubID), "login": "octocat", "name": h.name, "avatar_url": "https://avatars.example/1"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)

	mux := http.NewServeMux()
	h.server = httptest.NewServer(mux)
	t.Cleanup(h.server.Close)
	base, _ := url.Parse(h.server.URL)
	config := auth.Config{Store: h.store, Secret: secret, BaseURL: base, GitHubID: "client", GitHubSecret: "shh",
		GitHubEndpoints: &auth.GitHubEndpoints{Authorize: github.URL + "/login/oauth/authorize",
			Token: github.URL + "/login/oauth/access_token", User: github.URL + "/user"}}
	if mutate != nil {
		mutate(&config)
	}
	logins := auth.New(config)
	mux.Handle("/api/auth/", logins)
	mux.Handle("/api/account/", logins)
	mux.Handle("/api/", web.New(web.Config{Store: h.store, Secret: secret, BaseURL: base, DemoLogin: config.DemoLogin}))
	jar, _ := cookiejar.New(nil)
	h.client = &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(func() {
		for _, id := range []string{"github:" + h.githubID, "github:0"} {
			h.store.DeleteUserSessions(context.Background(), id)
		}
	})
	return h
}

func (h *harness) do(method, path, body string, origin bool) (*http.Response, string) {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.server.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if origin {
		req.Header.Set("Origin", h.server.URL)
	}
	res, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res, string(data)
}

func (h *harness) sessionUser() map[string]any {
	h.t.Helper()
	res, body := h.do(http.MethodGet, "/api/auth/get-session", "", false)
	if res.StatusCode != http.StatusOK {
		h.t.Fatalf("get-session: %d %s", res.StatusCode, body)
	}
	if strings.TrimSpace(body) == "null" {
		return nil
	}
	// The session's token stays in its HttpOnly cookie: the answer a script can read does not carry it.
	if strings.Contains(body, `"token"`) {
		h.t.Fatalf("get-session answers the session token: %s", body)
	}
	var answer struct {
		User map[string]any `json:"user"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		h.t.Fatalf("get-session body %q: %v", body, err)
	}
	return answer.User
}

// startGitHub starts a GitHub login back to callback and returns the state the provider would send back.
func (h *harness) startGitHub(callback string) (*url.URL, string) {
	h.t.Helper()
	res, body := h.do(http.MethodPost, "/api/auth/sign-in/social", `{"provider":"github","callbackURL":"`+callback+`","errorCallbackURL":"/signin","disableRedirect":true}`, true)
	if res.StatusCode != http.StatusOK {
		h.t.Fatalf("sign-in/social: %d %s", res.StatusCode, body)
	}
	var start struct {
		URL      string `json:"url"`
		Redirect bool   `json:"redirect"`
	}
	json.Unmarshal([]byte(body), &start)
	authorize, err := url.Parse(start.URL)
	if err != nil || start.Redirect {
		h.t.Fatalf("sign-in/social answer: %s", body)
	}
	return authorize, authorize.Query().Get("state")
}

func setsCookie(res *http.Response, prefix string) bool {
	for _, c := range res.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestGitHubLogin(t *testing.T) {
	h := newHarness(t, nil)
	if user := h.sessionUser(); user != nil {
		t.Fatalf("signed in before any login: %v", user)
	}

	authorize, state := h.startGitHub("/play")
	q := authorize.Query()
	if !strings.HasSuffix(authorize.Path, "/login/oauth/authorize") || state == "" || q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != h.server.URL+"/api/auth/callback/github" || q.Has("scope") {
		t.Fatalf("authorize URL: %s", authorize)
	}

	// A callback with another state is refused without a session.
	res, _ := h.do(http.MethodGet, "/api/auth/callback/github?code=good-code&state=other", "", false)
	if res.StatusCode != http.StatusFound || !strings.Contains(res.Header.Get("Location"), "/signin?error=state_mismatch") {
		t.Fatalf("callback with another state: %d %s", res.StatusCode, res.Header.Get("Location"))
	}

	// That attempt spent the state cookie, so start again and finish.
	_, state = h.startGitHub("/play")
	res, _ = h.do(http.MethodGet, "/api/auth/callback/github?code=good-code&state="+state, "", false)
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != h.server.URL+"/play" {
		t.Fatalf("callback: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	user := h.sessionUser()
	if user == nil || user["id"] != "github:"+h.githubID || user["name"] != "Octo Cat" || user["email"] != "github:"+h.githubID+"@users.invalid" {
		t.Fatalf("session user: %v", user)
	}

	// The API reads the login: the account's workspace answers.
	if res, body := h.do(http.MethodGet, "/api/workspace", "", false); res.StatusCode != http.StatusOK {
		t.Fatalf("workspace with the login: %d %s", res.StatusCode, body)
	}

	// A state is used once.
	res, _ = h.do(http.MethodGet, "/api/auth/callback/github?code=good-code&state="+state, "", false)
	if !strings.Contains(res.Header.Get("Location"), "error=") {
		t.Fatalf("second use of a state: %s", res.Header.Get("Location"))
	}

	// A later login follows the profile: a blank name falls back to the GitHub login.
	h.name = "  "
	_, state = h.startGitHub("/home")
	h.do(http.MethodGet, "/api/auth/callback/github?code=good-code&state="+state, "", false)
	if user := h.sessionUser(); user["name"] != "octocat" {
		t.Fatalf("name after a login with a blank profile name: %v", user["name"])
	}

	// Signing out ends the session and leaves the relogin cookie.
	res, body := h.do(http.MethodPost, "/api/auth/sign-out", "", true)
	if res.StatusCode != http.StatusOK || strings.TrimSpace(body) != `{"success":true}` || !setsCookie(res, "typle-sid-relogin=1") {
		t.Fatalf("sign-out: %d %s %v", res.StatusCode, body, res.Header.Values("Set-Cookie"))
	}
	if user := h.sessionUser(); user != nil {
		t.Fatalf("signed in after signing out: %v", user)
	}
	if res, _ := h.do(http.MethodGet, "/api/workspace", "", false); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("workspace after signing out: %d", res.StatusCode)
	}
}

func TestRefusals(t *testing.T) {
	h := newHarness(t, nil)
	cases := []struct {
		name, method, path, body string
		origin                   bool
		status                   int
	}{
		{"an unused Better Auth path", http.MethodPost, "/api/auth/sign-up/email", `{}`, true, http.StatusNotFound},
		{"the local login while it is off", http.MethodPost, "/api/auth/sign-in/local", "", true, http.StatusNotFound},
		{"the demo login while it is off", http.MethodPost, "/api/auth/sign-in/demo", "", true, http.StatusNotFound},
		{"a login from another origin", http.MethodPost, "/api/auth/sign-in/social", `{"provider":"github"}`, false, http.StatusForbidden},
		{"a login with an ID token", http.MethodPost, "/api/auth/sign-in/social", `{"provider":"github","idToken":{"token":"x"}}`, true, http.StatusBadRequest},
		{"a provider that is not set up", http.MethodPost, "/api/auth/sign-in/social", `{"provider":"sid"}`, true, http.StatusNotFound},
		{"a callback to another site", http.MethodPost, "/api/auth/sign-in/social", `{"provider":"github","callbackURL":"https://evil.example/"}`, true, http.StatusForbidden},
		{"a protocol-relative callback", http.MethodPost, "/api/auth/sign-in/social", `{"provider":"github","callbackURL":"//evil.example/"}`, true, http.StatusForbidden},
		{"signing out everywhere without a login", http.MethodPost, "/api/account/signout-everywhere", "", true, http.StatusUnauthorized},
		{"signing out everywhere with GET", http.MethodGet, "/api/account/signout-everywhere", "", false, http.StatusMethodNotAllowed},
	}
	for _, c := range cases {
		if res, body := h.do(c.method, c.path, c.body, c.origin); res.StatusCode != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, res.StatusCode, body, c.status)
		}
	}
}

func TestLocalLoginAndSignOutEverywhere(t *testing.T) {
	h := newHarness(t, func(c *auth.Config) { c.LocalLogin = true })
	res, body := h.do(http.MethodPost, "/api/auth/sign-in/local", "", true)
	if res.StatusCode != http.StatusOK || !strings.Contains(body, `"id":"github:0"`) {
		t.Fatalf("local login: %d %s", res.StatusCode, body)
	}
	if user := h.sessionUser(); user["id"] != "github:0" || user["name"] != "ローカル練習用" {
		t.Fatalf("local session: %v", user)
	}
	res, _ = h.do(http.MethodPost, "/api/account/signout-everywhere", "", true)
	if res.StatusCode != http.StatusNoContent || !setsCookie(res, "typle-sid-relogin=1") {
		t.Fatalf("signout-everywhere: %d", res.StatusCode)
	}
	if user := h.sessionUser(); user != nil {
		t.Fatalf("signed in after signing out everywhere: %v", user)
	}
}

func TestDemoAccountCannotSignOutEverywhere(t *testing.T) {
	h := newHarness(t, func(c *auth.Config) { c.DemoLogin = true })
	if res, body := h.do(http.MethodPost, "/api/auth/sign-in/demo", "", true); res.StatusCode != http.StatusOK {
		t.Fatalf("demo login: %d %s", res.StatusCode, body)
	}
	if res, body := h.do(http.MethodPost, "/api/account/signout-everywhere", "", true); res.StatusCode != http.StatusForbidden || !strings.Contains(body, "demoAccount") {
		t.Fatalf("demo signout-everywhere: %d %s", res.StatusCode, body)
	}
	h.do(http.MethodPost, "/api/auth/sign-out", "", true)
}
