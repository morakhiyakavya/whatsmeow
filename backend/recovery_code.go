package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

var recoveryCodePattern = regexp.MustCompile(`^[0-9]{6}$`)

func newRecoveryCode() (string, error) {
	number, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", number.Int64()), nil
}

func recoveryCodeHash(attemptToken, code string) []byte {
	// The attempt token remains with the client; the database stores only its hash.
	mac := hmac.New(sha256.New, []byte(attemptToken))
	mac.Write([]byte("venweb recovery code:" + code))
	return mac.Sum(nil)
}

func (a *api) verifyWhatsAppRecoveryCode(w http.ResponseWriter, r *http.Request) {
	if !a.limitedAuth(w, r) {
		return
	}
	var input struct {
		Token string `json:"attempt_token"`
		Code  string `json:"code"`
	}
	if !decode(w, r, &input) {
		return
	}
	if !recoveryCodePattern.MatchString(input.Code) {
		fail(w, 400, "invalid_format", "Enter a six-digit code")
		return
	}
	hash, ok := secretHash(input.Token)
	if !ok || a.whatsapp == nil {
		fail(w, 401, "invalid_recovery_code", "Code is incorrect, expired or unavailable")
		return
	}
	var state string
	// PostgreSQL serializes concurrent guesses. A successful verify can be retried
	// with the same code if its response was lost, until exchange consumes the attempt.
	err := a.whatsapp.db.QueryRowContext(r.Context(), `UPDATE ipo_pos.login_attempts
		SET state=CASE WHEN recovery_hash=$2 AND user_id IS NOT NULL THEN 'verified' ELSE state END,
		otp_failures=otp_failures+CASE WHEN recovery_hash=$2 AND user_id IS NOT NULL THEN 0 ELSE 1 END
		WHERE token_hash=$1 AND otp_failures<5 AND consumed_at IS NULL AND expires_at>clock_timestamp()
		AND (state='pending' OR (state='verified' AND recovery_hash=$2)) RETURNING state`,
		hash, recoveryCodeHash(input.Token, input.Code)).Scan(&state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		dbFailure(w, err)
		return
	}
	if state != "verified" {
		fail(w, 401, "invalid_recovery_code", "Code is incorrect, expired or unavailable")
		return
	}
	writeJSON(w, 200, map[string]string{"state": state})
}

type recoveryCodeDelivery struct {
	sender, recipient, code string
	expiresAt               time.Time
}

func (s *whatsAppService) queueRecoveryCode(ctx context.Context, sender, recipient, code string, expiresAt time.Time, eligible bool) {
	var business, account string
	err := s.db.QueryRowContext(ctx, `SELECT business_id,id FROM ipo_pos.whatsapp_accounts
		WHERE phone_number=$1 AND device_jid IS NOT NULL AND unlinked_at IS NULL`, sender).Scan(&business, &account)
	if err != nil || !eligible {
		if eligible {
			log.Print("WhatsApp recovery sender unavailable")
		}
		return
	}
	s.mu.Lock()
	connection := s.accounts[business+"/"+account]
	s.mu.Unlock()
	if connection != nil && connection.state().State == "connected" {
		// shortcut: delivery is queued in memory; add a protected durable queue if restarts frequently interrupt recovery.
		select {
		case connection.recoveryCodes <- recoveryCodeDelivery{sender, recipient, code, expiresAt}:
			return
		default:
		}
	}
	log.Print("WhatsApp recovery sender unavailable")
}

func (d recoveryCodeDelivery) send(ctx context.Context, client confirmationSender) error {
	body := "Your Venweb sign-in code is " + d.code + ". It expires in 3 minutes. Do not share it."
	_, err := client.SendMessage(ctx, types.NewJID(strings.TrimPrefix(d.recipient, "+"), types.DefaultUserServer),
		&waE2E.Message{Conversation: &body}, whatsmeow.SendRequestExtra{Timeout: 8 * time.Second})
	return err
}
