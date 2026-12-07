package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"

	"golang.org/x/crypto/bcrypt"
)

const playPasswordKey = `hashtextextended('play-password/'||$1,0)`
const playPasswordLockShared = `SELECT pg_advisory_xact_lock_shared(` + playPasswordKey + `)`

func issuePlaySession(ctx context.Context, tx *sql.Tx, user, name, existingID string, expectedRefresh []byte) (appSession, error) {
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT true FROM ipo_pos.users WHERE id=$1 AND disabled_at IS NULL FOR SHARE`, user).Scan(&active); err != nil {
		return appSession{}, err
	}
	return issueAppSession(ctx, tx, user, "", "", 0, name, existingID, expectedRefresh, true)
}

// Called by an operator with a trusted database connection. No password travels in arguments or logs.
func setPlayPassword(ctx context.Context, db *sql.DB, phone string, input io.Reader) error {
	if !phonePattern.MatchString(phone) {
		return errors.New("supply the existing staff user's international phone number")
	}
	password, err := io.ReadAll(io.LimitReader(input, 76))
	password = bytes.TrimSuffix(bytes.TrimSuffix(password, []byte("\n")), []byte("\r"))
	if err != nil || !validPassword(string(password)) || bytes.ContainsAny(password, "\r\n") {
		return errors.New("supply one password of 12–72 UTF-8 bytes on stdin")
	}
	hash, err := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
	if err != nil {
		return errors.New("could not hash Play password")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("could not start password update")
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(`+playPasswordKey+`)`, phone); err != nil {
		return errors.New("could not lock password update")
	}
	var user string
	err = tx.QueryRowContext(ctx, `INSERT INTO ipo_pos.user_credentials(user_id,password_hash)
		SELECT u.id,$2 FROM ipo_pos.users u WHERE u.phone_number=$1 AND u.disabled_at IS NULL
		AND EXISTS (SELECT FROM ipo_pos.business_access b WHERE b.user_id=u.id)
		ON CONFLICT(user_id) DO UPDATE SET password_hash=EXCLUDED.password_hash RETURNING user_id`, phone, string(hash)).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("no active, provisioned account has that phone number")
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM ipo_pos.login_sessions WHERE user_id=$1 AND play_session`, user)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return errors.New("could not save Play password or revoke its previous sessions")
	}
	return nil
}
