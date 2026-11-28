package store

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The logins, written to Better Auth's tables (typle_auth_users, typle_auth_accounts, typle_auth_sessions and
// typle_auth_verifications, migration 0042 of typle-r) as Better Auth writes them, so that a login made by this server
// and one made by typle-r's Next.js are the same rows: a browser signed in on either stays signed in on the other.

// AuthUser is a row of typle_auth_users: ID is the account ID (github:<n>, sid:<sub>, github:0, demo:shared), the
// owner_id of the account's data.
type AuthUser struct {
	ID, Name, Email, Image string
	EmailVerified          bool
	CreatedAt, UpdatedAt   time.Time
}

// AuthSession is a row of typle_auth_sessions.
type AuthSession struct {
	ID, Token, UserID, IPAddress, UserAgent string
	ExpiresAt, CreatedAt, UpdatedAt         time.Time
}

// LoginIdentity is who a provider says signed in, and the user to make for them on their first login.
type LoginIdentity struct {
	// Provider and AccountID are the account row's provider_id and account_id: "github" and the numeric GitHub id,
	// "sid" and the sub.
	Provider, AccountID string
	// User is the user to make when no account row has this login yet: its ID, name, address and picture. On a later
	// login the name (when not blank) and the picture follow the provider's, as Better Auth's overrideUserInfo does; the
	// address never changes.
	User AuthUser
	// KeepImage leaves the user's picture alone on a later login (Sparklingstadt ID gives none).
	KeepImage bool
}

// alphabet is Better Auth's generateId's: 32 characters of a-z, A-Z and 0-9.
const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// NewID is an id or a session token as Better Auth makes them: 32 random characters of alphabet.
func NewID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(b)
}

func scanAuthUser(row pgx.Row) (AuthUser, error) {
	var u AuthUser
	var image *string
	err := row.Scan(&u.ID, &u.Name, &u.Email, &u.EmailVerified, &image, &u.CreatedAt, &u.UpdatedAt)
	if image != nil {
		u.Image = *image
	}
	return u, err
}

const authUserColumns = "id, name, email, email_verified, image, created_at, updated_at"

// SignInUser is the user a provider's login opens, making it on the first login: the user of the account row of the
// login when there is one (which may be another user, linked by hand with typle-r's npm run sid:link), else a new user
// with an account row. Better Auth's account linking is off, so a login never joins an existing user by its address.
func (s *Store) SignInUser(ctx context.Context, id LoginIdentity, now time.Time) (AuthUser, error) {
	var user AuthUser
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var userID string
		err := tx.QueryRow(ctx, `SELECT user_id FROM typle_auth_accounts WHERE provider_id = $1 AND account_id = $2`,
			id.Provider, id.AccountID).Scan(&userID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			user, err = scanAuthUser(tx.QueryRow(ctx, `INSERT INTO typle_auth_users (id, name, email, email_verified, image, created_at, updated_at)
				VALUES ($1, $2, $3, true, $4, $5, $5) RETURNING `+authUserColumns, id.User.ID, id.User.Name, id.User.Email, nullText(id.User.Image), now))
			if err != nil {
				return err
			}
			// The provider's tokens are not kept (betterAuth.ts's account hooks): the row says only whose login it is.
			_, err = tx.Exec(ctx, `INSERT INTO typle_auth_accounts (id, account_id, provider_id, user_id, created_at, updated_at)
				VALUES ($1, $2, $3, $4, $5, $5)`, NewID(), id.AccountID, id.Provider, user.ID, now)
			return err
		case err != nil:
			return err
		}
		set := `UPDATE typle_auth_users SET name = CASE WHEN btrim($2) = '' THEN name ELSE $2 END, updated_at = $3`
		args := []any{userID, id.User.Name, now}
		if !id.KeepImage {
			set += `, image = $4`
			args = append(args, nullText(id.User.Image))
		}
		user, err = scanAuthUser(tx.QueryRow(ctx, set+` WHERE id = $1 RETURNING `+authUserColumns, args...))
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE typle_auth_accounts SET updated_at = $3 WHERE provider_id = $1 AND account_id = $2`, id.Provider, id.AccountID, now)
		return err
	})
	return user, err
}

// EnsureUser is the user of id, made with u's name, address and picture when it does not exist yet (the local and the
// demo logins, which have no account row). created reports whether it was made now.
func (s *Store) EnsureUser(ctx context.Context, u AuthUser, now time.Time) (user AuthUser, created bool, err error) {
	user, err = scanAuthUser(s.pool.QueryRow(ctx, `INSERT INTO typle_auth_users (id, name, email, email_verified, image, created_at, updated_at)
		VALUES ($1, $2, $3, true, $4, $5, $5) ON CONFLICT (id) DO NOTHING RETURNING `+authUserColumns, u.ID, u.Name, u.Email, nullText(u.Image), now))
	if err == nil {
		return user, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return AuthUser{}, false, err
	}
	user, err = scanAuthUser(s.pool.QueryRow(ctx, `SELECT `+authUserColumns+` FROM typle_auth_users WHERE id = $1`, u.ID))
	return user, false, err
}

// CreateSession starts a session of the user that lasts until expires, as Better Auth's createSession makes one.
func (s *Store) CreateSession(ctx context.Context, userID string, now, expires time.Time, ip, userAgent string) (AuthSession, error) {
	session := AuthSession{ID: NewID(), Token: NewID(), UserID: userID, IPAddress: ip, UserAgent: userAgent, ExpiresAt: expires, CreatedAt: now, UpdatedAt: now}
	_, err := s.pool.Exec(ctx, `INSERT INTO typle_auth_sessions (id, expires_at, token, created_at, updated_at, ip_address, user_agent, user_id)
		VALUES ($1, $2, $3, $4, $4, $5, $6, $7)`, session.ID, expires, session.Token, now, nullText(ip), nullText(userAgent), userID)
	return session, err
}

// Session is the live session of token and its user, as /api/auth/get-session reads them. ok is false for a token of
// no session and for an expired one.
func (s *Store) Session(ctx context.Context, token string, now time.Time) (AuthSession, AuthUser, bool, error) {
	var session AuthSession
	var user AuthUser
	var ip, agent, image *string
	err := s.pool.QueryRow(ctx, `SELECT s.id, s.token, s.user_id, s.ip_address, s.user_agent, s.expires_at, s.created_at, s.updated_at,
		u.id, u.name, u.email, u.email_verified, u.image, u.created_at, u.updated_at
		FROM typle_auth_sessions s JOIN typle_auth_users u ON u.id = s.user_id WHERE s.token = $1 AND s.expires_at >= $2`, token, now).
		Scan(&session.ID, &session.Token, &session.UserID, &ip, &agent, &session.ExpiresAt, &session.CreatedAt, &session.UpdatedAt,
			&user.ID, &user.Name, &user.Email, &user.EmailVerified, &image, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return AuthSession{}, AuthUser{}, false, nil
	}
	if err != nil {
		return AuthSession{}, AuthUser{}, false, err
	}
	session.IPAddress, session.UserAgent, user.Image = deref(ip), deref(agent), deref(image)
	return session, user, true, nil
}

// DeleteSession ends the session of token (signing out of this browser).
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM typle_auth_sessions WHERE token = $1`, token)
	return err
}

// DeleteUserSessions ends every session of the user (signing out of every device).
func (s *Store) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM typle_auth_sessions WHERE user_id = $1`, userID)
	return err
}

// SaveVerification keeps value under identifier until expires: a login's state, read back by its callback.
func (s *Store) SaveVerification(ctx context.Context, identifier, value string, now, expires time.Time) error {
	// Logins that were started and never came back leave their state behind: the ended ones go, so the table stays
	// as small as the logins under way.
	if _, err := s.pool.Exec(ctx, `DELETE FROM typle_auth_verifications WHERE expires_at < $1`, now); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO typle_auth_verifications (id, identifier, value, expires_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $5)`, NewID(), identifier, value, expires, now)
	return err
}

// TakeVerification is the value kept under identifier, deleted as it is read so that a state is used once. ok is false
// when there is none or it has expired.
func (s *Store) TakeVerification(ctx context.Context, identifier string, now time.Time) (value string, ok bool, err error) {
	var expires time.Time
	err = s.pool.QueryRow(ctx, `DELETE FROM typle_auth_verifications WHERE id = (
		SELECT id FROM typle_auth_verifications WHERE identifier = $1 ORDER BY created_at DESC LIMIT 1) RETURNING value, expires_at`, identifier).
		Scan(&value, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, !expires.Before(now), nil
}

func nullText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// DeleteEndedSessions deletes the user's sessions that ended before now. Better Auth deletes an ended session only when
// it is read again; the demo account's are many and short (src/server/demoReset.ts).
func (s *Store) DeleteEndedSessions(ctx context.Context, userID string, now time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM typle_auth_sessions WHERE user_id = $1 AND expires_at < $2`, userID, now)
	return err
}
