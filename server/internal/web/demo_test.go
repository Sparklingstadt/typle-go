package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/sparklingstadt/typle-go/server/internal/store"
)

func TestDemoResetRefusals(t *testing.T) {
	handler := New(Config{CronSecret: "cron", DemoLogin: false})
	for _, c := range []struct {
		method, authorization string
		status                int
	}{
		{http.MethodPost, "Bearer cron", http.StatusMethodNotAllowed},
		{http.MethodGet, "", http.StatusUnauthorized},
		{http.MethodGet, "Bearer wrong", http.StatusUnauthorized},
		{http.MethodGet, "Bearer cron", http.StatusNotFound}, // the demo login is off
	} {
		req := httptest.NewRequest(c.method, "/api/demo/reset", nil)
		if c.authorization != "" {
			req.Header.Set("Authorization", c.authorization)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != c.status {
			t.Errorf("%s with %q: %d, want %d", c.method, c.authorization, w.Code, c.status)
		}
	}
	if cronAuthorized("Bearer ", "") {
		t.Error("a blank secret matched")
	}
}

func TestDemoReset(t *testing.T) {
	connection := os.Getenv("TYPLE_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("TYPLE_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	db, err := store.OpenApp(ctx, connection)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Date(2026, 11, 28, 19, 0, 0, 0, time.UTC)
	if _, _, err := db.EnsureUser(ctx, store.AuthUser{ID: demoAccountID, Name: "デモアカウント", Email: "demo:shared@users.invalid"}, now); err != nil {
		t.Fatal(err)
	}
	// An ended session goes; a live one stays.
	ended, _ := db.CreateSession(ctx, demoAccountID, now.Add(-72*time.Hour), now.Add(-time.Hour), "", "")
	live, _ := db.CreateSession(ctx, demoAccountID, now, now.Add(time.Hour), "", "")
	handler := New(Config{Store: db, CronSecret: "cron", DemoLogin: true, Now: func() time.Time { return now }})
	reset := func() int {
		req := httptest.NewRequest(http.MethodGet, "/api/demo/reset", nil)
		req.Header.Set("Authorization", "Bearer cron")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("reset: %d %s", w.Code, w.Body)
		}
		var answer struct{ Revision int }
		json.Unmarshal(w.Body.Bytes(), &answer)
		return answer.Revision
	}
	first := reset()
	if second := reset(); second != first+1 {
		t.Fatalf("revisions %d then %d: a reset must move the revision on", first, second)
	}
	saved, err := db.ReadRevision(ctx, demoAccountID)
	if err != nil || saved == nil {
		t.Fatalf("read: %v", err)
	}
	var lists []map[string]any
	json.Unmarshal(saved.Lists, &lists)
	records := 0
	for _, list := range lists {
		if r, ok := list["records"].([]any); ok {
			records += len(r)
		}
	}
	if records != 11 {
		t.Fatalf("the sample has %d records, want 11", records)
	}
	if _, _, found, _ := db.Session(ctx, ended.Token, now.Add(-2*time.Hour)); found {
		t.Fatal("the ended session was kept")
	}
	if _, _, found, _ := db.Session(ctx, live.Token, now); !found {
		t.Fatal("the live session was deleted")
	}
	db.DeleteUserSessions(ctx, demoAccountID)
}
