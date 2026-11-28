package store

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLinkSid(t *testing.T) {
	connection := os.Getenv("TYPLE_TEST_DATABASE_URL")
	if connection == "" {
		t.Skip("TYPLE_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	s, err := OpenApp(ctx, connection)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	n := NewID()[:8]
	target := "github:77" + digitsOf(n)
	sub := "linktest" + lower(n)
	cleanup := func() {
		s.pool.Exec(ctx, `DELETE FROM typle_auth_users WHERE id IN ($1, $2)`, target, "sid:"+sub)
		s.pool.Exec(ctx, `DELETE FROM typle_workspaces WHERE owner_id IN ($1, $2)`, target, "sid:"+sub)
	}
	cleanup()
	defer cleanup()

	if answer, _ := s.LinkSid(ctx, sub, "someone"); answer != "accountInvalid" {
		t.Fatalf("invalid account: %s", answer)
	}
	if answer, _ := s.LinkSid(ctx, sub, target); answer != "accountMissing" {
		t.Fatalf("missing account: %s", answer)
	}
	s.EnsureUser(ctx, AuthUser{ID: target, Name: "t", Email: target + "@users.invalid"}, now)
	if answer, _ := s.LinkSid(ctx, sub, target); answer != "accountEmpty" {
		t.Fatalf("empty account: %s", answer)
	}
	s.pool.Exec(ctx, `INSERT INTO typle_workspaces (owner_id, lists, devices, revision, updated_at) VALUES ($1, '[]', '[]', 1, now())`, target)
	// The ID signed in once on its own and saved nothing: the link replaces that user.
	s.SignInUser(ctx, LoginIdentity{Provider: "sid", AccountID: sub, KeepImage: true, User: AuthUser{ID: "sid:" + sub, Name: "s", Email: "sid:" + sub + "@users.invalid"}}, now)
	if answer, err := s.LinkSid(ctx, sub, target); answer != "linked" || err != nil {
		t.Fatalf("link: %s %v", answer, err)
	}
	user, err := s.SignInUser(ctx, LoginIdentity{Provider: "sid", AccountID: sub, KeepImage: true, User: AuthUser{ID: "sid:" + sub, Name: "s", Email: "sid:" + sub + "@users.invalid"}}, now)
	if err != nil || user.ID != target {
		t.Fatalf("a login with the linked ID opened %q (%v), want %s", user.ID, err, target)
	}
	// The same ID again is linked already (scripts/sid-link.cjs checks the ID first); another ID to the account is refused.
	if answer, _ := s.LinkSid(ctx, sub, target); answer != "subLinked" {
		t.Fatalf("second link: %s", answer)
	}
	if answer, _ := s.LinkSid(ctx, sub+"x", target); answer != "accountLinked" {
		t.Fatalf("another ID to the linked account: %s", answer)
	}
}

func digitsOf(s string) string {
	b := []byte(s)
	for i := range b {
		b[i] = '0' + b[i]%10
	}
	return string(b)
}

func lower(s string) string {
	b := []byte(s)
	for i := range b {
		b[i] = 'a' + b[i]%26
	}
	return string(b)
}
