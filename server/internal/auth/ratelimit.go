package auth

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The rate limits of typle-r's Better Auth (betterAuth.ts's rateLimit), per client address and path: 100 requests in
// 10 s by default; starting a GitHub or Sparklingstadt ID login 100 a minute (it checks no secret, so a few clicks are
// never refused); the demo login 20 a minute (each makes a session row); reading the session 1000 in 10 s (every page
// load and focus reads it, and users behind one address share the limit).

type rule struct {
	window time.Duration
	max    int
}

var (
	defaultRule = rule{10 * time.Second, 100}
	rules       = map[string]rule{
		"/sign-in/social": {time.Minute, 100},
		"/sign-in/demo":   {time.Minute, 20},
		"/get-session":    {10 * time.Second, 1000},
	}
)

// maxWindows is the most address-and-path counts kept at once.
const maxWindows = 100_000

type window struct {
	start time.Time
	count int
}

// limiter counts the requests of each address and path in fixed windows, kept in memory: one server process's count,
// as Better Auth's memory storage keeps it.
type limiter struct {
	mu      sync.Mutex
	windows map[string]*window
	swept   time.Time
}

func newLimiter() *limiter { return &limiter{windows: map[string]*window{}} }

// allow counts one request of ip on route at now, and reports whether it is within the route's limit; when it is not,
// wait is how long until the window ends.
func (l *limiter) allow(ip, route string, now time.Time) (ok bool, wait time.Duration) {
	r, found := rules[route]
	if !found {
		r = defaultRule
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// Windows that ended are forgotten now and then, so the map does not grow with every address ever seen.
	if now.Sub(l.swept) > time.Minute {
		for key, w := range l.windows {
			if now.Sub(w.start) > time.Minute {
				delete(l.windows, key)
			}
		}
		l.swept = now
	}
	// A flood of addresses cannot grow the map without end: past maxWindows everything is forgotten, which only
	// restarts the counts.
	if len(l.windows) >= maxWindows {
		l.windows = map[string]*window{}
	}
	key := ip + " " + route
	w := l.windows[key]
	if w == nil || now.Sub(w.start) >= r.window {
		l.windows[key] = &window{start: now, count: 1}
		return true, 0
	}
	if w.count >= r.max {
		return false, r.window - now.Sub(w.start)
	}
	w.count++
	return true, 0
}

// tooMany answers a request past its limit as Better Auth does: 429 with X-Retry-After in seconds.
func tooMany(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("X-Retry-After", strconv.Itoa(int(wait.Seconds()+0.999)))
	reply(w, http.StatusTooManyRequests, map[string]string{"message": "Too many requests. Please try again later."})
}
