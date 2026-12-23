package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

type configuration struct {
	DatabaseURL, Addr, BusinessName, AdminName, AdminPhone, AdminPassword, WhatsAppDatabaseURL string
	PlayEdition                                                                                bool
	CombinedEdition                                                                            bool
	PasswordLogin                                                                              bool
	DevelopmentSignup                                                                          bool
	WhatsAppRecoverySender                                                                     string
	SentryDSN, SentryEnvironment, SentryRelease                                                string
	FCMProjectID, FCMCredentialsFile                                                           string
	IPOJobToken, IPODatabaseURL                                                                string
	AndroidUpdateDir, AndroidUpdateBusinessID                                                  string
	AzureVM                                                                                    *azureVMConfig
}

func loadConfig(path string) (configuration, error) {
	file, err := os.Open(path)
	if err != nil && !(errors.Is(err, os.ErrNotExist) && os.Getenv("DATABASE_URL") != "") {
		return configuration{}, errors.New("cannot open configuration file; create .env or run scripts/Setup-LocalDatabase.ps1")
	}
	values := map[string]string{}
	if err == nil {
		defer file.Close()
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(key) == "" {
				return configuration{}, errors.New("invalid .env line; expected KEY=value")
			}
			value = strings.TrimSpace(value)
			if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
				value = value[1 : len(value)-1]
			}
			values[strings.TrimSpace(key)] = value
		}
		if scanner.Err() != nil {
			return configuration{}, errors.New("could not read .env")
		}
	}
	get := func(key string) string {
		if value, ok := os.LookupEnv(key); ok {
			return value
		}
		return values[key]
	}
	c := configuration{DatabaseURL: get("DATABASE_URL"), Addr: get("API_ADDR"), BusinessName: get("BOOTSTRAP_BUSINESS_NAME"), AdminName: get("BOOTSTRAP_ADMIN_NAME"), AdminPhone: get("BOOTSTRAP_ADMIN_PHONE"), AdminPassword: get("BOOTSTRAP_ADMIN_PASSWORD"), WhatsAppDatabaseURL: get("WHATSAPP_DATABASE_URL")}
	setting := get("ALLOW_PASSWORD_LOGIN")
	if setting != "" && setting != "true" && setting != "false" {
		return c, errors.New("ALLOW_PASSWORD_LOGIN must be true or false")
	}
	c.PasswordLogin = setting == "true"
	environment := get("APP_ENV")
	if environment != "" && environment != "production" && environment != "development" {
		return c, errors.New("APP_ENV must be development or production")
	}
	c.DevelopmentSignup = environment == "development"
	edition := get("VENWEB_EDITION")
	if edition == "" && get("RENDER") == "true" && environment == "production" {
		edition = "combined"
	}
	switch edition {
	case "", "private":
		if c.AzureVM, err = loadAzureVMConfig(get); err != nil {
			return c, err
		}
	case "play":
		c.PlayEdition = true
	case "combined":
		if environment != "production" || c.PasswordLogin {
			return c, errors.New("combined hosting requires APP_ENV=production and private password login disabled")
		}
		c.CombinedEdition = true
	default:
		return c, errors.New("VENWEB_EDITION must be private, play or combined")
	}
	c.WhatsAppRecoverySender = get("WHATSAPP_RECOVERY_SENDER_PHONE")
	if c.WhatsAppRecoverySender != "" && (!phonePattern.MatchString(c.WhatsAppRecoverySender) || c.WhatsAppDatabaseURL == "") {
		return c, errors.New("WHATSAPP_RECOVERY_SENDER_PHONE requires an international phone number and WHATSAPP_DATABASE_URL")
	}
	c.AndroidUpdateDir, c.AndroidUpdateBusinessID = get("ANDROID_UPDATE_DIR"), get("ANDROID_UPDATE_BUSINESS_ID")
	if c.AndroidUpdateBusinessID != "" && (c.AndroidUpdateDir == "" || !validUUID(c.AndroidUpdateBusinessID)) {
		return c, errors.New("ANDROID_UPDATE_BUSINESS_ID must be a UUID and requires ANDROID_UPDATE_DIR")
	}
	c.FCMProjectID, c.FCMCredentialsFile = get("FCM_PROJECT_ID"), get("GOOGLE_APPLICATION_CREDENTIALS")
	c.IPOJobToken = get("IPO_JOB_TOKEN")
	c.IPODatabaseURL = get("IPO_DATABASE_URL")
	if c.IPODatabaseURL == "" {
		c.IPODatabaseURL = c.WhatsAppDatabaseURL
	}
	if c.IPOJobToken != "" && (len(c.IPOJobToken) < 43 || len(c.IPOJobToken) > 128 || strings.ContainsAny(c.IPOJobToken, " \r\n\t") || c.IPODatabaseURL == "") {
		return c, errors.New("IPO_JOB_TOKEN requires 43-128 non-whitespace characters and IPO_DATABASE_URL or WHATSAPP_DATABASE_URL for trusted import writes")
	}
	if c.FCMProjectID != "" && (!firebaseProjectPattern.MatchString(c.FCMProjectID) || c.FCMCredentialsFile == "" || c.WhatsAppDatabaseURL == "") {
		return c, errors.New("FCM_PROJECT_ID requires a valid Firebase project ID, GOOGLE_APPLICATION_CREDENTIALS and WHATSAPP_DATABASE_URL")
	}
	if c.PlayEdition && (c.PasswordLogin || c.DevelopmentSignup || c.WhatsAppDatabaseURL != "" ||
		c.AndroidUpdateDir != "" || c.IPOJobToken != "" || c.FCMProjectID != "") {
		return c, errors.New("the Play API requires production configuration without private services or jobs")
	}
	c.SentryDSN, c.SentryEnvironment, c.SentryRelease = get("SENTRY_DSN"), get("SENTRY_ENVIRONMENT"), get("SENTRY_RELEASE")
	if c.SentryEnvironment == "" {
		c.SentryEnvironment = environment
		if c.SentryEnvironment == "" {
			c.SentryEnvironment = "production"
		}
	}
	if c.SentryRelease == "" {
		c.SentryRelease = get("RENDER_GIT_COMMIT")
	}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL is required")
	}
	if c.Addr == "" {
		c.Addr = "127.0.0.1:8180"
		if port := get("PORT"); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return c, errors.New("PORT must be between 1 and 65535")
			}
			c.Addr = "0.0.0.0:" + port
		}
	}
	return c, nil
}

func bootstrapAdmin(ctx context.Context, db *sql.DB, c configuration) error {
	if !validText(c.BusinessName, 256) || !validText(c.AdminName, 256) || !phonePattern.MatchString(c.AdminPhone) || !validPassword(c.AdminPassword) {
		return errors.New("bootstrap requires business/admin names, an international phone, and a password of 12–72 bytes")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("could not start bootstrap transaction")
	}
	defer tx.Rollback()
	// A transaction-scoped lock also makes concurrent bootstrap invocations safe.
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(73195620)"); err != nil {
		return errors.New("could not lock bootstrap")
	}
	var userID, businessID string
	err = tx.QueryRowContext(ctx, `SELECT u.id,b.id FROM ipo_pos.users u
        JOIN ipo_pos.business_memberships m ON m.user_id=u.id
        JOIN ipo_pos.businesses b ON b.id=m.business_id
        JOIN ipo_pos.user_credentials c ON c.user_id=u.id
        WHERE u.phone_number=$1 AND b.name=$2 AND m.role='admin'
        AND m.disabled_at IS NULL AND u.disabled_at IS NULL AND b.archived_at IS NULL`, c.AdminPhone, c.BusinessName).Scan(&userID, &businessID)
	if err == nil {
		fmt.Printf("Initial admin already exists: user=%s business=%s. Password preserved.\n", userID, businessID)
		return tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return errors.New("could not check existing admin")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(c.AdminPassword), bcrypt.DefaultCost)
	if err != nil {
		return errors.New("could not hash bootstrap password")
	}
	err = tx.QueryRowContext(ctx, "INSERT INTO ipo_pos.users(name,phone_number) VALUES($1,$2) RETURNING id", c.AdminName, c.AdminPhone).Scan(&userID)
	if err != nil {
		return errors.New("could not create initial admin; phone may already belong to another user")
	}
	err = tx.QueryRowContext(ctx, "INSERT INTO ipo_pos.businesses(name) VALUES($1) RETURNING id", c.BusinessName).Scan(&businessID)
	if err != nil {
		return errors.New("could not create initial business")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO ipo_pos.business_memberships(business_id,user_id,role) VALUES($1,$2,'admin')", businessID, userID); err != nil {
		return errors.New("could not create admin membership")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO ipo_pos.user_credentials(user_id,password_hash) VALUES($1,$2)", userID, string(hash)); err != nil {
		return errors.New("could not save admin credentials")
	}
	if err = tx.Commit(); err != nil {
		return errors.New("could not commit bootstrap")
	}
	fmt.Printf("Created initial admin: user=%s business=%s. Sign in with the BOOTSTRAP_ADMIN_PHONE/PASSWORD in .env.\n", userID, businessID)
	return nil
}
