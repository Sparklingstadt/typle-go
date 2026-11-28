package auth

import (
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
