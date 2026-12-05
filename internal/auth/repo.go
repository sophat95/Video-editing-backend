package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type User struct {
	ID            uuid.UUID
	Email         string
	PasswordHash  string
	TokenVersion  int
	FailedLogins  int
	LockedUntil   *time.Time
	TOTPSecretEnc *string
	TOTPEnabled   bool
}

type RefreshToken struct {
	ID        uuid.UUID
	UserID    uuid.UUID
	FamilyID  uuid.UUID
	MFA       bool
	AuthTime  time.Time
	ExpiresAt time.Time
	Used      bool
}

type Repo struct{ DB *pgxpool.Pool }

const userCols = `id, email, password_hash, token_version, failed_logins, locked_until, totp_secret_enc, totp_enabled`

func scanUser(row pgx.Row) (*User, error) {
	u := &User{}
	err := row.Scan(&u.ID, &u.Email, &u.PasswordHash, &u.TokenVersion, &u.FailedLogins, &u.LockedUntil, &u.TOTPSecretEnc, &u.TOTPEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func (r Repo) UserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(r.DB.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE lower(email) = lower($1)`, email))
}

func (r Repo) UserByID(ctx context.Context, id uuid.UUID) (*User, error) {
	return scanUser(r.DB.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

func (r Repo) CreateOwner(ctx context.Context, email, hash string) (uuid.UUID, error) {
	var id uuid.UUID
	err := r.DB.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id`, email, hash).Scan(&id)
	return id, err
}

func (r Repo) RecordFailedLogin(ctx context.Context, id uuid.UUID, lockAfter int, lockFor time.Duration) error {
	_, err := r.DB.Exec(ctx, `UPDATE users SET failed_logins = failed_logins + 1,
		locked_until = CASE WHEN failed_logins + 1 >= $2 THEN NOW() + $3::interval ELSE locked_until END,
		updated_at = NOW() WHERE id = $1`, id, lockAfter, lockFor.String())
	return err
}

func (r Repo) ResetFailedLogins(ctx context.Context, id uuid.UUID) error {
	_, err := r.DB.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = NULL, updated_at = NOW() WHERE id = $1`, id)
	return err
}

func (r Repo) RecordLogin(ctx context.Context, id uuid.UUID) error {
	_, err := r.DB.Exec(ctx, `UPDATE users SET failed_logins = 0, locked_until = NULL, last_login_at = NOW(), updated_at = NOW() WHERE id = $1`, id)
	return err
}

func (r Repo) SetTOTPSecret(ctx context.Context, id uuid.UUID, enc string) error {
	_, err := r.DB.Exec(ctx, `UPDATE users SET totp_secret_enc = $2, updated_at = NOW() WHERE id = $1 AND totp_enabled = false`, id, enc)
	return err
}

// EnableTOTP flips the flag and replaces recovery codes in one transaction.
func (r Repo) EnableTOTP(ctx context.Context, id uuid.UUID, codeHashes []string) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE users SET totp_enabled = true, updated_at = NOW() WHERE id = $1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM recovery_codes WHERE user_id = $1`, id); err != nil {
		return err
	}
	for _, h := range codeHashes {
		if _, err := tx.Exec(ctx, `INSERT INTO recovery_codes (user_id, code_hash) VALUES ($1, $2)`, id, h); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ResetTOTP disables 2FA (cmd/admin reset-2fa) and revokes every session.
func (r Repo) ResetTOTP(ctx context.Context, id uuid.UUID) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, q := range []string{
		`UPDATE users SET totp_enabled = false, totp_secret_enc = NULL, token_version = token_version + 1, updated_at = NOW() WHERE id = $1`,
		`DELETE FROM recovery_codes WHERE user_id = $1`,
		`DELETE FROM refresh_tokens WHERE user_id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SetPassword replaces the password hash (cmd/admin reset-password, dev only) and revokes every session.
func (r Repo) SetPassword(ctx context.Context, id uuid.UUID, hash string) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, token_version = token_version + 1, updated_at = NOW() WHERE id = $1`, id, hash); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM refresh_tokens WHERE user_id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r Repo) UseRecoveryCode(ctx context.Context, userID uuid.UUID, hash string) (bool, error) {
	tag, err := r.DB.Exec(ctx, `UPDATE recovery_codes SET used_at = NOW() WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL`, userID, hash)
	return tag.RowsAffected() == 1, err
}

func (r Repo) InsertRefresh(ctx context.Context, userID, family, jti uuid.UUID, hash string, mfa bool, authTime, expires time.Time, ua, ip string) error {
	_, err := r.DB.Exec(ctx, `INSERT INTO refresh_tokens (user_id, token_hash, family_id, jti, mfa, auth_time, user_agent, ip, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, userID, hash, family, jti, mfa, authTime, ua, ipOrNil(ip), expires)
	return err
}

func (r Repo) RefreshByHash(ctx context.Context, hash string) (*RefreshToken, error) {
	t := &RefreshToken{}
	err := r.DB.QueryRow(ctx, `SELECT id, user_id, family_id, mfa, auth_time, expires_at, used FROM refresh_tokens WHERE token_hash = $1`, hash).
		Scan(&t.ID, &t.UserID, &t.FamilyID, &t.MFA, &t.AuthTime, &t.ExpiresAt, &t.Used)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// ConsumeRefresh marks the token used only if it was unused; false means another request won the race.
func (r Repo) ConsumeRefresh(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := r.DB.Exec(ctx, `UPDATE refresh_tokens SET used = true, used_at = NOW() WHERE id = $1 AND used = false`, id)
	return tag.RowsAffected() == 1, err
}

// FamilyJTIs lists access-token ids issued in a family since `since` (each refresh row stores the jti of
// the access token issued with it), so logout can revoke every still-live access token, not only the last.
func (r Repo) FamilyJTIs(ctx context.Context, family uuid.UUID, since time.Time) ([]uuid.UUID, error) {
	rows, err := r.DB.Query(ctx, `SELECT jti FROM refresh_tokens WHERE family_id = $1 AND created_at >= $2`, family, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

func (r Repo) DeleteFamily(ctx context.Context, family uuid.UUID) error {
	_, err := r.DB.Exec(ctx, `DELETE FROM refresh_tokens WHERE family_id = $1`, family)
	return err
}

// RevokeAll deletes every refresh token and bumps token_version (kills live access tokens).
func (r Repo) RevokeAll(ctx context.Context, userID uuid.UUID) error {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM refresh_tokens WHERE user_id = $1`, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET token_version = token_version + 1, updated_at = NOW() WHERE id = $1`, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type Session struct {
	FamilyID  uuid.UUID `json:"id"`
	UserAgent string    `json:"user_agent"`
	IP        string    `json:"ip"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (r Repo) ActiveSessions(ctx context.Context, userID uuid.UUID) ([]Session, error) {
	rows, err := r.DB.Query(ctx, `SELECT family_id, COALESCE(user_agent, ''), COALESCE(host(ip), ''), created_at, expires_at
		FROM refresh_tokens WHERE user_id = $1 AND used = false AND expires_at > NOW() ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.FamilyID, &s.UserAgent, &s.IP, &s.CreatedAt, &s.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r Repo) Audit(ctx context.Context, event string, userID *uuid.UUID, ip, ua string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	b, _ := json.Marshal(detail)
	_, err := r.DB.Exec(ctx, `INSERT INTO auth_audit (event, user_id, ip, user_agent, detail) VALUES ($1, $2, $3, $4, $5)`,
		event, userID, ipOrNil(ip), ua, b)
	return err
}

func ipOrNil(ip string) any {
	if net.ParseIP(ip) == nil {
		return nil
	}
	return ip
}
