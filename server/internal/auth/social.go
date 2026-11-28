package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/sparklingstadt/typle-go/server/internal/session"
	"github.com/sparklingstadt/typle-go/server/internal/store"
)

// GitHubEndpoints are GitHub's URLs, replaced in the tests.
type GitHubEndpoints struct{ Authorize, Token, User string }

var gitHub = GitHubEndpoints{
	Authorize: "https://github.com/login/oauth/authorize",
	Token:     "https://github.com/login/oauth/access_token",
	User:      "https://api.github.com/user",
}

func (h *Handler) gitHubEndpoints() GitHubEndpoints {
	if h.config.GitHubEndpoints != nil {
		return *h.config.GitHubEndpoints
	}
	return gitHub
}

// flow is a login on its way through the provider, kept in typle_auth_verifications under its state.
type flow struct {
	Provider     string `json:"provider"`
	CallbackURL  string `json:"callbackURL"`
	ErrorURL     string `json:"errorURL"`
	CodeVerifier string `json:"codeVerifier"`
	Nonce        string `json:"nonce,omitempty"`
}

// redirectTarget is where a login may send the browser back to (Better Auth's trustedOrigins): a path of this site, or
// a URL at AUTH_URL's origin. ok is false for anything else.
func (h *Handler) redirectTarget(target string) (string, bool) {
	if target == "" {
		return "", false
	}
	if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") && !strings.HasPrefix(target, `/\`) {
		return h.origin() + target, true
	}
	u, err := url.Parse(target)
	if err != nil || !strings.EqualFold(u.Scheme+"://"+u.Host, h.origin()) {
		return "", false
	}
	return target, true
}

// signInSocial is POST /api/auth/sign-in/social: starts a GitHub or Sparklingstadt ID login and answers the URL of the
// provider to go to ({url, redirect}). A login started with an ID token is refused (src/server/authPaths.ts).
func (h *Handler) signInSocial(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider         string            `json:"provider"`
		CallbackURL      string            `json:"callbackURL"`
		ErrorCallbackURL string            `json:"errorCallbackURL"`
		DisableRedirect  bool              `json:"disableRedirect"`
		IDToken          json.RawMessage   `json:"idToken"`
		Additional       map[string]string `json:"additionalParams"`
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil || json.Unmarshal(data, &body) != nil {
		betterAuthError(w, http.StatusBadRequest, "VALIDATION_ERROR", "Invalid body")
		return
	}
	if body.IDToken != nil {
		betterAuthError(w, http.StatusBadRequest, "BAD_REQUEST", "A login starts at the provider")
		return
	}
	if (body.Provider == "github" && !h.config.GitHubConfigured()) || (body.Provider == "sid" && !h.config.SIDConfigured()) ||
		(body.Provider != "github" && body.Provider != "sid") {
		betterAuthError(w, http.StatusNotFound, "PROVIDER_NOT_FOUND", "Provider not found")
		return
	}
	callback, ok := h.redirectTarget(orDefault(body.CallbackURL, "/"))
	errorURL, okError := h.redirectTarget(orDefault(body.ErrorCallbackURL, "/signin"))
	if !ok || !okError {
		betterAuthError(w, http.StatusForbidden, "INVALID_CALLBACK_URL", "Invalid callbackURL")
		return
	}
	f := flow{Provider: body.Provider, CallbackURL: callback, ErrorURL: errorURL, CodeVerifier: oauth2.GenerateVerifier()}
	state := store.NewID()
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(f.CodeVerifier)}
	var config *oauth2.Config
	if body.Provider == "github" {
		config = h.gitHubConfig()
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		provider, err := h.sidProvider(ctx)
		if err != nil {
			log.Printf("sign-in sid: discovery: %v", err)
			betterAuthError(w, http.StatusInternalServerError, "FAILED_TO_START_LOGIN", "The provider is unavailable")
			return
		}
		config = h.sidConfig(provider)
		f.Nonce = store.NewID()
		opts = append(opts, oidc.Nonce(f.Nonce))
		// After a sign-out the ID server asks for the password again (src/server/sidLogin.ts's sidRelogin).
		if _, err := r.Cookie(reloginCookie); err == nil {
			opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"))
		}
	}
	value, _ := json.Marshal(f)
	now := h.now()
	if err := h.config.Store.SaveVerification(r.Context(), state, string(value), now, now.Add(stateLength)); err != nil {
		log.Printf("sign-in %s: %v", body.Provider, err)
		betterAuthError(w, http.StatusInternalServerError, "FAILED_TO_START_LOGIN", "Failed to start the login")
		return
	}
	// The state is also bound to this browser, so that a callback opened in another one is refused.
	http.SetCookie(w, &http.Cookie{Name: h.cookieName("state"), Value: session.Sign(state, h.config.Secret), Path: "/",
		MaxAge: int(stateLength.Seconds()), HttpOnly: true, Secure: h.secure(), SameSite: http.SameSiteLaxMode})
	target := config.AuthCodeURL(state, opts...)
	if !body.DisableRedirect {
		w.Header().Set("Location", target)
	}
	reply(w, http.StatusOK, map[string]any{"url": target, "redirect": !body.DisableRedirect})
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// callback is GET /api/auth/callback/github and /callback/sid: the provider sends the browser back here with a code,
// which becomes the login's user and a session. A login that fails goes to its error URL with ?error=<code>.
func (h *Handler) callback(w http.ResponseWriter, r *http.Request, provider string) {
	query := r.URL.Query()
	state := query.Get("state")
	// The answer sets the login's cookie: no cache may keep it.
	w.Header().Set("Cache-Control", "private, no-store")
	fail := func(errorURL, code string, err error) {
		if err != nil {
			log.Printf("callback %s: %s: %v", provider, code, err)
		}
		if errorURL == "" {
			errorURL = h.origin() + "/signin"
		}
		u, _ := url.Parse(errorURL)
		q := u.Query()
		q.Set("error", code)
		u.RawQuery = q.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	c, err := r.Cookie(h.cookieName("state"))
	http.SetCookie(w, &http.Cookie{Name: h.cookieName("state"), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: h.secure(), SameSite: http.SameSiteLaxMode})
	if err != nil || state == "" {
		fail("", "state_mismatch", err)
		return
	}
	if bound, ok := session.Token(c.Value, h.config.Secret); !ok || bound != state {
		fail("", "state_mismatch", nil)
		return
	}
	value, found, err := h.config.Store.TakeVerification(r.Context(), state, h.now())
	var f flow
	if err != nil || !found || json.Unmarshal([]byte(value), &f) != nil || f.Provider != provider {
		fail("", "please_restart_the_process", err)
		return
	}
	if e := query.Get("error"); e != "" {
		fail(f.ErrorURL, e, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var identity store.LoginIdentity
	if provider == "github" {
		identity, err = h.gitHubIdentity(ctx, query.Get("code"), f)
	} else {
		identity, err = h.sidIdentity(ctx, query.Get("code"), f)
	}
	if err != nil {
		fail(f.ErrorURL, "unable_to_get_user_info", err)
		return
	}
	user, err := h.config.Store.SignInUser(ctx, identity, h.now())
	if err == nil {
		err = h.startSession(ctx, w, r, user.ID, sessionLength)
	}
	if err != nil {
		fail(f.ErrorURL, "unable_to_create_session", err)
		return
	}
	if provider == "sid" {
		h.setRelogin(w, false)
	}
	http.Redirect(w, r, f.CallbackURL, http.StatusFound)
}

// --- GitHub ---

func (h *Handler) gitHubConfig() *oauth2.Config {
	e := h.gitHubEndpoints()
	// No scope: the app only needs to know who the user is (betterAuth.ts's disableDefaultScope).
	return &oauth2.Config{ClientID: h.config.GitHubID, ClientSecret: h.config.GitHubSecret, RedirectURL: h.origin() + "/api/auth/callback/github",
		Endpoint: oauth2.Endpoint{AuthURL: e.Authorize, TokenURL: e.Token, AuthStyle: oauth2.AuthStyleInParams}}
}

// gitHubIdentity is the login of a GitHub code: github:<numeric id>, named by the profile's name, or its login when the
// name is blank (githubUser of src/server/authUser.ts). GitHub's own address is never read.
func (h *Handler) gitHubIdentity(ctx context.Context, code string, f flow) (store.LoginIdentity, error) {
	config := h.gitHubConfig()
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(f.CodeVerifier))
	if err != nil {
		return store.LoginIdentity{}, err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.gitHubEndpoints().User, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "typle-go")
	res, err := config.Client(ctx, token).Do(req)
	if err != nil {
		return store.LoginIdentity{}, err
	}
	defer res.Body.Close()
	var profile struct {
		ID        json.Number `json:"id"`
		Login     string      `json:"login"`
		Name      *string     `json:"name"`
		AvatarURL string      `json:"avatar_url"`
	}
	if res.StatusCode != http.StatusOK {
		return store.LoginIdentity{}, fmt.Errorf("GitHub user: %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(&profile); err != nil {
		return store.LoginIdentity{}, err
	}
	if _, err := strconv.ParseUint(profile.ID.String(), 10, 64); err != nil {
		return store.LoginIdentity{}, fmt.Errorf("GitHub user id %q", profile.ID)
	}
	id := "github:" + profile.ID.String()
	name := strings.TrimSpace(profile.Login)
	if profile.Name != nil && strings.TrimSpace(*profile.Name) != "" {
		name = strings.TrimSpace(*profile.Name)
	}
	return store.LoginIdentity{Provider: "github", AccountID: profile.ID.String(),
		User: store.AuthUser{ID: id, Name: name, Email: accountEmail(id), Image: profile.AvatarURL}}, nil
}

// --- Sparklingstadt ID ---

// sidProvider is Sparklingstadt ID's discovery document, read once.
func (h *Handler) sidProvider(ctx context.Context) (*oidc.Provider, error) {
	h.sidMu.Lock()
	defer h.sidMu.Unlock()
	if h.sid != nil {
		return h.sid, nil
	}
	p, err := oidc.NewProvider(ctx, strings.TrimRight(h.config.SIDIssuer, "/"))
	if err == nil {
		h.sid = p
	}
	return p, err
}

func (h *Handler) sidConfig(p *oidc.Provider) *oauth2.Config {
	endpoint := p.Endpoint()
	// The client authenticates with HTTP Basic (betterAuth.ts's authentication: 'basic').
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	return &oauth2.Config{ClientID: h.config.SIDID, ClientSecret: h.config.SIDSecret, RedirectURL: h.origin() + "/api/auth/callback/sid",
		Endpoint: endpoint, Scopes: []string{oidc.ScopeOpenID, "email", "profile"}}
}

var sidSub = regexp.MustCompile(`^[a-z0-9]{1,64}$`)

// sidIdentity is the login of a Sparklingstadt ID code: sid:<sub>, from an ID token checked against the ID server's keys,
// issuer, audience, expiry and the flow's nonce. An address that is not confirmed, or a sub not of its form, is refused
// (sidUser of src/server/sidLogin.ts); the name is the ID's, or its address before @ when blank.
func (h *Handler) sidIdentity(ctx context.Context, code string, f flow) (store.LoginIdentity, error) {
	p, err := h.sidProvider(ctx)
	if err != nil {
		return store.LoginIdentity{}, err
	}
	token, err := h.sidConfig(p).Exchange(ctx, code, oauth2.VerifierOption(f.CodeVerifier))
	if err != nil {
		return store.LoginIdentity{}, err
	}
	raw, _ := token.Extra("id_token").(string)
	if raw == "" {
		return store.LoginIdentity{}, errors.New("no ID token")
	}
	idToken, err := p.Verifier(&oidc.Config{ClientID: h.config.SIDID}).Verify(ctx, raw)
	if err != nil {
		return store.LoginIdentity{}, err
	}
	if idToken.Nonce != f.Nonce {
		return store.LoginIdentity{}, errors.New("nonce mismatch")
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return store.LoginIdentity{}, err
	}
	if !claims.EmailVerified {
		return store.LoginIdentity{}, fmt.Errorf("%w: the address is not confirmed", errRefused)
	}
	if !sidSub.MatchString(idToken.Subject) {
		return store.LoginIdentity{}, fmt.Errorf("%w: the sub %q is not of its form", errRefused, idToken.Subject)
	}
	id := "sid:" + idToken.Subject
	name := strings.TrimSpace(claims.Name)
	if name == "" {
		name, _, _ = strings.Cut(claims.Email, "@")
	}
	return store.LoginIdentity{Provider: "sid", AccountID: idToken.Subject, KeepImage: true,
		User: store.AuthUser{ID: id, Name: name, Email: accountEmail(id)}}, nil
}
