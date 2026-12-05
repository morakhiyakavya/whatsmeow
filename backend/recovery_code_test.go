package main

import (
	"database/sql"
	"strings"
	"testing"
	"time"
)

func testRecoveryCode(t *testing.T, owner, runtime *sql.DB, app *api, public testClient, delivery *fakeConfirmationSender, senderPhone, user string) {
	t.Helper()
	const recipient = "+919000002001"
	app.whatsAppRecoverySender = senderPhone
	t.Cleanup(func() { app.whatsAppRecoverySender = "" })
	if _, err := runtime.Exec(`UPDATE ipo_pos.login_attempts SET otp_failures=0`); err == nil {
		t.Fatal("runtime can reset the OTP guess limit")
	}
	start := func(phone, path, next string) string {
		t.Helper()
		status, body, headers := public.request("POST", path, map[string]string{"phone_number": phone, "device_name": "Test Android"}, "")
		expectStatus(t, 202, status, body)
		if field(t, body, "next_step") != next || headers.Get("Cache-Control") != "no-store" {
			t.Fatal("incorrect start state or caching policy")
		}
		if next == "enter_recovery_code" && len(body) != 4 {
			t.Fatal("OTP start exposed private fields")
		}
		return field(t, body, "attempt_token")
	}
	verify := func(token, code string, want int) {
		t.Helper()
		status, body, _ := public.request("POST", "/api/auth/whatsapp/verify-code", map[string]string{"attempt_token": token, "code": code}, "")
		expectStatus(t, want, status, body)
	}
	age := func(phone string) {
		t.Helper()
		if _, err := owner.Exec(`UPDATE ipo_pos.login_attempts SET created_at=now()-interval '2 minutes' WHERE phone_number=$1`, phone); err != nil {
			t.Fatal(err)
		}
	}
	awaitDelivery := func(want int) string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			delivery.mu.Lock()
			calls, phone, body := delivery.calls, delivery.phone, delivery.body
			delivery.mu.Unlock()
			if calls >= want {
				code := strings.TrimPrefix(body, "Your Venweb sign-in code is ")
				code, _, _ = strings.Cut(code, ".")
				if calls != want || phone != strings.TrimPrefix(recipient, "+") || !recoveryCodePattern.MatchString(code) {
					t.Fatal("sender sent an unexpected message or recipient")
				}
				return code
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("code was not delivered by the configured sender")
		return ""
	}
	const path = "/api/auth/whatsapp/start?recovery=code"
	start(senderPhone, path, "check_status")
	age(recipient)
	start(recipient, "/api/auth/whatsapp/start", "check_status")
	unknown := start("+919000002063", path, "enter_recovery_code")
	locked := start(recipient, path, "enter_recovery_code")
	code := awaitDelivery(1)
	status, body, headers := public.request("POST", path, map[string]string{"phone_number": recipient, "device_name": "Test Android"}, "")
	expectStatus(t, 429, status, body)
	if headers.Get("Retry-After") != "30" {
		t.Fatal("resend interval was not enforced")
	}
	app.limiter = loginLimiter{windows: make(map[string]loginWindow)}
	verify(unknown, code, 401)
	wrong := "000000"
	if wrong == code {
		wrong = "000001"
	}
	for range 5 {
		verify(locked, wrong, 401)
	}
	verify(locked, code, 401)
	app.limiter = loginLimiter{windows: make(map[string]loginWindow)}
	age(recipient)
	expired := start(recipient, path, "enter_recovery_code")
	code = awaitDelivery(2)
	hash, _ := secretHash(expired)
	if _, err := owner.Exec(`UPDATE ipo_pos.login_attempts SET expires_at=now()-interval '1 second' WHERE token_hash=$1`, hash); err != nil {
		t.Fatal(err)
	}
	verify(expired, code, 401)
	age(recipient)
	attempt := start(recipient, path, "enter_recovery_code")
	code = awaitDelivery(3)
	status, body, _ = public.request("POST", "/api/auth/whatsapp/exchange", map[string]string{"attempt_token": attempt}, "")
	expectStatus(t, 401, status, body)
	verify(attempt, code, 200)
	verify(attempt, code, 200)
	status, body, _ = public.request("POST", "/api/auth/whatsapp/exchange", map[string]string{"attempt_token": attempt}, "")
	expectStatus(t, 200, status, body)
	if field(t, body, "user_id") != user {
		t.Fatal("recovery issued a session to the wrong user")
	}
	verify(attempt, code, 401)
	var sessions int
	if err := runtime.QueryRow(`SELECT count(*) FROM ipo_pos.login_sessions WHERE user_id=$1`, user).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatal("code recovery failed to replace prior sessions", err)
	}
}
