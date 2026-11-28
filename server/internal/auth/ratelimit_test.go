package auth

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := newLimiter()
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 20; i++ {
		if ok, _ := l.allow("1.2.3.4", "/sign-in/demo", now); !ok {
			t.Fatalf("demo login %d refused", i+1)
		}
	}
	ok, wait := l.allow("1.2.3.4", "/sign-in/demo", now.Add(30*time.Second))
	if ok || wait != 30*time.Second {
		t.Fatalf("21st demo login in a minute: ok %v, wait %v", ok, wait)
	}
	if ok, _ := l.allow("5.6.7.8", "/sign-in/demo", now); !ok {
		t.Fatal("another address shares the limit")
	}
	if ok, _ := l.allow("1.2.3.4", "/get-session", now); !ok {
		t.Fatal("another path shares the limit")
	}
	if ok, _ := l.allow("1.2.3.4", "/sign-in/demo", now.Add(time.Minute)); !ok {
		t.Fatal("still refused after the window")
	}
}

func TestClientIP(t *testing.T) {
	for _, c := range []struct {
		name      string
		forwarded []string
		want      string
	}{
		{"no header: the peer", nil, "10.0.0.9"},
		{"the entry the proxy appended, not the client's own", []string{"6.6.6.6, 203.0.113.7"}, "203.0.113.7"},
		{"the last header line", []string{"6.6.6.6", "203.0.113.8"}, "203.0.113.8"},
		{"not an address: the peer", []string{"x' OR 1=1 --"}, "10.0.0.9"},
		{"an IPv6 address", []string{"2001:db8::1"}, "2001:db8::1"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/auth/get-session", nil)
		r.RemoteAddr = "10.0.0.9:5000"
		for _, value := range c.forwarded {
			r.Header.Add("X-Forwarded-For", value)
		}
		if got := clientIP(r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLimiterForgetsWhenFull(t *testing.T) {
	l := newLimiter()
	now := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	for i := 0; i < maxWindows+10; i++ {
		l.allow(strconv.Itoa(i), "/get-session", now)
	}
	if len(l.windows) > maxWindows {
		t.Fatalf("%d counts kept, more than %d", len(l.windows), maxWindows)
	}
}
