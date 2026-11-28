package web

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"github.com/sparklingstadt/typle-go/server/internal/store"
	"github.com/sparklingstadt/typle-go/server/internal/workspace"
)

// Putting the shared demo account back to its sample, every day (src/server/demoReset.ts): GET /api/demo/reset, which a
// scheduler calls with `Authorization: Bearer <CRON_SECRET>` (typle-r's vercel.json calls it at 19:00 UTC, 4:00 in Japan).

// resetAttempts is how many times a reset is tried when a visitor's save comes between its read and its write.
const resetAttempts = 3

// endedSessions is what the reset needs of the database besides the workspace (store.Store.DeleteEndedSessions).
type endedSessions interface {
	DeleteEndedSessions(ctx context.Context, userID string, now time.Time) error
}

// cronAuthorized reports whether authorization is `Bearer <secret>`, compared in constant time. A blank secret matches
// nothing.
func cronAuthorized(authorization, secret string) bool {
	if secret == "" || authorization == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(authorization), []byte("Bearer "+secret)) == 1
}

// demoReset is answerDemoReset: 401 without the secret, 404 while the demo login is off, else the reset and the revision
// it saved.
func (s *server) demoReset(w http.ResponseWriter, r *http.Request) {
	if !cronAuthorized(header(r, "Authorization"), s.config.CronSecret) {
		refuse(w, http.StatusUnauthorized, "loginRequired")
		return
	}
	if !s.config.DemoLogin {
		refuse(w, http.StatusNotFound, "notFound")
		return
	}
	if s.config.Store == nil {
		s.report(r, errNoSessions, "demo.reset")
		refuse(w, http.StatusServiceUnavailable, "databaseUnavailable")
		return
	}
	revision, err := ResetDemo(r.Context(), s.config.Store, s.now())
	if err != nil {
		s.report(r, err, "demo.reset")
		refuse(w, http.StatusServiceUnavailable, "databaseUnavailable")
		return
	}
	reply(w, http.StatusOK, map[string]int{"revision": revision})
}

// ResetDemo writes the sample over the demo account's workspace as a save would: its records become the sample's, and
// the revision goes up, never back to 1, so that a screen still open on the old data gets a conflict and reads it again.
// Live sessions are left alone (a visitor stays signed in and sees the sample on the next read); ended ones are deleted.
func ResetDemo(ctx context.Context, db Store, now time.Time) (int, error) {
	if ended, ok := db.(endedSessions); ok {
		if err := ended.DeleteEndedSessions(ctx, demoAccountID, now); err != nil {
			return 0, err
		}
	}
	sample, err := workspace.DemoWorkspace(now, workspace.DemoFollowed)
	if err != nil {
		return 0, err
	}
	change := store.Change{Lists: sample.Lists, Packs: sample.Packs, Devices: sample.Devices, Interests: sample.Interests,
		HasLists: true, HasPacks: true, HasDevices: true, HasInterests: true}
	for attempt := 1; ; attempt++ {
		saved, err := db.ReadRevision(ctx, demoAccountID)
		if err != nil {
			return 0, err
		}
		revision := 0
		if saved != nil {
			revision = saved.Revision
		}
		written, err := db.WriteRevision(ctx, demoAccountID, revision, change)
		if err == nil {
			return written.Revision, nil
		}
		if !errors.Is(err, store.ErrConflict) || attempt >= resetAttempts {
			return 0, err
		}
	}
}
