package store

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Linking a Sparklingstadt ID to the account of another login (typle-r's npm run sid:link, scripts/sid-link.cjs): a row
// ('sid', sub) in typle_auth_accounts for the target user, so that signing in with that ID opens the account.

var (
	sidSub       = regexp.MustCompile(`^[a-z0-9]{1,64}$`)
	otherAccount = regexp.MustCompile(`^(github:\d+|password:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|ffpf:[a-z0-9]{1,64})$`)
)

// ParseSub is the sub of text, with or without sid:; ok is false when it is not one.
func ParseSub(text string) (string, bool) {
	sub := strings.TrimPrefix(text, "sid:")
	return sub, sidSub.MatchString(sub)
}

// hasData reports whether owner has a saved workspace or a practice record.
func hasData(ctx context.Context, tx pgx.Tx, owner string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM typle_workspaces WHERE owner_id = $1) OR EXISTS (SELECT 1 FROM typle_records WHERE owner_id = $1)`, owner).Scan(&found)
	return found, err
}

// LinkSid links sub to accountID in one transaction, and answers "linked", or why not: "subLinked", "accountLinked",
// "accountInvalid", "accountMissing", "accountEmpty" or "sidHasData". A user sid:<sub> that signed in before but has
// nothing saved is replaced by the link (its sessions with it).
func (s *Store) LinkSid(ctx context.Context, sub, accountID string) (string, error) {
	if !otherAccount.MatchString(accountID) {
		return "accountInvalid", nil
	}
	var answer string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM typle_auth_users WHERE id = $1)`, accountID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			answer = "accountMissing"
			return nil
		}
		sidOwn := "sid:" + sub
		var existing string
		err := tx.QueryRow(ctx, `SELECT user_id FROM typle_auth_accounts WHERE provider_id = 'sid' AND account_id = $1`, sub).Scan(&existing)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		found := err == nil
		if found && existing != sidOwn {
			answer = "subLinked"
			return nil
		}
		var linked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM typle_auth_accounts WHERE user_id = $1 AND provider_id = 'sid')`, accountID).Scan(&linked); err != nil {
			return err
		}
		if linked {
			answer = "accountLinked"
			return nil
		}
		if data, err := hasData(ctx, tx, accountID); err != nil || !data {
			answer = "accountEmpty"
			return err
		}
		if data, err := hasData(ctx, tx, sidOwn); err != nil || data {
			answer = "sidHasData"
			return err
		}
		if found {
			if _, err := tx.Exec(ctx, `DELETE FROM typle_auth_users WHERE id = $1`, sidOwn); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO typle_auth_accounts (id, provider_id, account_id, user_id, created_at, updated_at) VALUES ($1, 'sid', $2, $3, now(), now())`,
			NewID(), sub, accountID); err != nil {
			return err
		}
		answer = "linked"
		return nil
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		// Another run linked one of them between the check and the insert: say which.
		var taken bool
		s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM typle_auth_accounts WHERE provider_id = 'sid' AND account_id = $1)`, sub).Scan(&taken)
		if taken {
			return "subLinked", nil
		}
		return "accountLinked", nil
	}
	return answer, err
}
