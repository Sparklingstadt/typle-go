// Command typle-web is typle-go's backend: the API the Next.js screens call (/api/health, /api/workspace,
// /api/workspace/records) and the logins (/api/auth/*, /api/account/signout-everywhere), over typle-r's PostgreSQL
// tables. Next.js passes every /api path here (next.config.mjs), as typle-r did with its Go backend until v2.46.10.
//
// It reads typle-r's environment variables: DATABASE_URL (or POSTGRES_URL), BETTER_AUTH_SECRET, AUTH_URL, DEMO_LOGIN,
// LOCAL_DEVELOPMENT_LOGIN and LOCAL_DEVELOPMENT_LAN_HOST, AUTH_GITHUB_ID and AUTH_GITHUB_SECRET, and AUTH_SID_ISSUER,
// AUTH_SID_ID and AUTH_SID_SECRET. It does not load .env files.
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sparklingstadt/typle-go/server/internal/auth"
	"github.com/sparklingstadt/typle-go/server/internal/serve"
	"github.com/sparklingstadt/typle-go/server/internal/store"
	"github.com/sparklingstadt/typle-go/server/internal/web"
)

func main() {
	addr := flag.String("addr", defaultAddr(), "address to listen on")
	flag.Parse()

	login := web.LoginFromEnv(os.Getenv)
	var database *store.Store
	if connection := envOr("DATABASE_URL", os.Getenv("POSTGRES_URL")); connection != "" {
		opened, err := store.OpenApp(context.Background(), connection)
		if err != nil {
			log.Printf("open the database: %v (the API answers 503 until it is fixed)", err)
		} else {
			database = opened
			defer database.Close()
		}
	} else {
		log.Print("DATABASE_URL is not set: the API answers 503 databaseUnavailable")
	}

	authConfig := auth.Config{
		Secret: login.Secret, BaseURL: login.BaseURL, DemoLogin: login.DemoLogin, LocalLogin: localLoginAllowed(os.Getenv),
		GitHubID: os.Getenv("AUTH_GITHUB_ID"), GitHubSecret: os.Getenv("AUTH_GITHUB_SECRET"),
		SIDIssuer: os.Getenv("AUTH_SID_ISSUER"), SIDID: os.Getenv("AUTH_SID_ID"), SIDSecret: os.Getenv("AUTH_SID_SECRET"),
		CookieCache: time.Duration(cookieCacheSeconds(os.Getenv("COOKIE_CACHE_SECONDS"))) * time.Second,
	}
	apiConfig := web.Config{Secret: login.Secret, BaseURL: login.BaseURL, DemoLogin: login.DemoLogin, CronSecret: os.Getenv("CRON_SECRET")}
	if database != nil {
		authConfig.Store, apiConfig.Store = database, database
		authConfig.DemoCreated = func(ctx context.Context) error {
			_, err := web.ResetDemo(ctx, database, time.Now())
			return err
		}
	}

	mux := http.NewServeMux()
	logins := web.WithSecurityHeaders(auth.New(authConfig))
	mux.Handle("/api/auth/", logins)
	mux.Handle("/api/account/", logins)
	mux.Handle("/api/", web.New(apiConfig))
	// Anything outside /api is the Next.js server's; a request that reaches here for it is not found.
	mux.Handle("/", web.NotFound())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A client that sends or reads slowly, or keeps an idle connection open, does not hold it for ever.
	server := &http.Server{Handler: logged(mux), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 2 * time.Minute}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("typle-go on http://%s", *addr)
	// On SIGINT or SIGTERM, requests in flight get 5 seconds to finish before the deferred Close releases the database.
	if err := serve.Serve(ctx, server, listener, 5*time.Second); err != nil {
		log.Fatal(err)
	}
}

// defaultAddr is PORT on every address (a container), or 127.0.0.1:8081 on a development machine.
func defaultAddr() string {
	if port := os.Getenv("PORT"); port != "" {
		return ":" + port
	}
	return "127.0.0.1:8081"
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// cookieCacheSeconds is cookieCacheSeconds of typle-r's src/server/betterAuth.ts: 300, or a whole number of seconds from
// 1 to 300 that COOKIE_CACHE_SECONDS gives (the end-to-end tests use 3).
func cookieCacheSeconds(value string) int {
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 1 && seconds <= 300 && strconv.Itoa(seconds) == value {
		return seconds
	}
	return 300
}

// localLoginAllowed is localLoginAllowed of typle-r's src/server/settings.ts: LOCAL_DEVELOPMENT_LOGIN is 1 and AUTH_URL
// is plain http to this machine, or to a private IPv4 address that LOCAL_DEVELOPMENT_LAN_HOST names exactly.
func localLoginAllowed(getenv func(string) string) bool {
	if getenv("LOCAL_DEVELOPMENT_LOGIN") != "1" || getenv("VERCEL") == "1" {
		return false
	}
	base, err := url.Parse(getenv("AUTH_URL"))
	if err != nil || base.Scheme != "http" {
		return false
	}
	host := strings.ToLower(base.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return true
	}
	octets := strings.Split(host, ".")
	if len(octets) != 4 {
		return false
	}
	n := make([]int, 4)
	for i, octet := range octets {
		v, err := strconv.Atoi(octet)
		if err != nil || v < 0 || v > 255 || (len(octet) > 1 && octet[0] == '0') {
			return false
		}
		n[i] = v
	}
	private := n[0] == 10 || (n[0] == 172 && n[1] >= 16 && n[1] <= 31) || (n[0] == 192 && n[1] == 168)
	return private && getenv("LOCAL_DEVELOPMENT_LAN_HOST") == host
}

// logged writes one line per request, without its query (it may carry a login's code).
func logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &status{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(recorder, r)
		log.Printf("%s %s %d %s", r.Method, r.URL.Path, recorder.code, time.Since(start).Round(time.Millisecond))
	})
}

type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}
