package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/getsentry/sentry-go/attribute"
	sentryhttp "github.com/getsentry/sentry-go/http"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/whatsmeow/store"
)

type api struct {
	db                                        *sql.DB
	limiter                                   loginLimiter
	dummyHash                                 []byte
	whatsapp                                  *whatsAppService
	ipoDatabase                               *sql.DB
	playEdition                               bool
	combinedEdition                           bool
	passwordLogin                             bool
	developmentSignup                         bool
	whatsAppRecoverySender                    string
	release                                   string
	ipoJobToken                               string
	azureVM                                   *azureVMRecovery
	androidUpdateDir, androidUpdateBusinessID string
}

func main() {
	store.DeviceProps.Os = proto.String("venweb")

	envPath := flag.String("env", "../.env", "local configuration file")
	bootstrap := flag.Bool("bootstrap", false, "create the initial business/admin, then exit")
	setPassword := flag.String("set-play-password", "", "set or reset an existing staff password for this international phone (read password from stdin)")
	flag.Parse()
	if err := run(*envPath, *bootstrap, *setPassword); err != nil {
		// Driver errors and connection URLs may contain credentials.
		log.Print(err)
		os.Exit(1)
	}
}

func run(envPath string, bootstrap bool, setPassword string) error {
	if setPassword != "" && bootstrap {
		return errors.New("select one operator command")
	}
	config, err := loadConfig(envPath)
	if err != nil {
		return err
	}
	if err = sentry.Init(sentryOptions(config)); err != nil {
		return errors.New("invalid Sentry configuration; check SENTRY_DSN")
	}
	defer sentry.Flush(2 * time.Second)
	databaseConfig, err := pgx.ParseConfig(config.DatabaseURL)
	if err != nil {
		return errors.New("invalid DATABASE_URL configuration")
	}
	databaseConfig.Tracer = databaseTrace{pool: "api"}
	db := stdlib.OpenDB(*databaseConfig)
	defer db.Close()
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	readyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = db.PingContext(readyCtx)
	cancel()
	if err != nil {
		return errors.New("cannot connect to PostgreSQL; check DATABASE_URL and server availability")
	}
	if bootstrap {
		return bootstrapAdmin(ctx, db, config)
	}
	if setPassword != "" {
		return setPlayPassword(ctx, db, setPassword, os.Stdin)
	}
	var schemaReady bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('ipo_pos.login_attempts') IS NOT NULL
		AND to_regclass('ipo_pos.contact_profile_revisions') IS NOT NULL AND to_regclass('ipo_pos.profile_push_outbox') IS NOT NULL
		AND to_regclass('ipo_pos.push_devices') IS NOT NULL
		AND to_regclass('ipo_pos.directory_push_outbox') IS NOT NULL
		AND to_regclass('ipo_pos.contact_directory_revisions') IS NOT NULL
		AND to_regclass('ipo_pos.business_data_revisions') IS NOT NULL
		AND to_regclass('ipo_pos.business_data_changes') IS NOT NULL
		AND to_regclass('ipo_pos.business_push_outbox') IS NOT NULL
		AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid=to_regclass('ipo_pos.transaction_confirmations') AND tgname='confirmation_wake' AND NOT tgisinternal)
		AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('ipo_pos.transaction_confirmations') AND conname='transaction_confirmations_version_pkey')
		AND to_regclass('ipo_pos.auth_events') IS NOT NULL
		AND to_regclass('ipo_pos.ipo_import_runs') IS NOT NULL
		AND to_regclass('ipo_pos.ipo_dashboard_assumption_versions') IS NOT NULL
		AND to_regclass('ipo_pos.ipo_dashboard_basis_versions') IS NOT NULL
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='ipo_subscriptions' AND column_name='source_observed_at')
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='ipo_dashboard_assumption_versions' AND column_name='calculation_basis')
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='ipo_dashboard_assumption_versions' AND column_name='shareholder_expected_bid_shares')
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='ipo_dashboard_assumption_versions' AND column_name='bid_forecasts')
		AND EXISTS (SELECT 1 FROM ipo_pos.form_types WHERE code='SHAREHOLDER')
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='login_attempts' AND column_name='recovery_hash')
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='login_attempts' AND column_name='otp_failures')
        AND to_regclass('ipo_pos.device_login_tokens') IS NOT NULL AND to_regclass('ipo_pos.whatsapp_number_checks') IS NOT NULL
		AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='ipo_pos' AND table_name='login_attempts' AND column_name='signup_account_id')
        AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('ipo_pos.transactions') AND conname='transactions_nonzero_quantity_check')
        AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('ipo_pos.transaction_versions') AND conname='transaction_versions_nonzero_quantity_check')
        AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('ipo_pos.transactions') AND conname='transactions_signed_rate_check')
        AND EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('ipo_pos.transaction_versions') AND conname='transaction_versions_signed_rate_check')`).Scan(&schemaReady); err != nil || !schemaReady {
		return errors.New("apply application migrations through database/028_whatsapp_recovery_codes.sql before starting the API")
	}
	app, err := newAPI(db)
	if err != nil {
		return errors.New("could not initialize authentication")
	}
	var editionsReady bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM information_schema.columns
		WHERE table_schema='ipo_pos' AND table_name='login_sessions' AND column_name='play_session')
		AND EXISTS (SELECT FROM information_schema.columns WHERE table_schema='ipo_pos'
		AND table_name='ipo_dashboard_assumption_versions' AND column_name='shareholder_lots')
		AND to_regclass('ipo_pos.studio_identities') IS NOT NULL
		AND has_table_privilege(current_user,'ipo_pos.studio_identities','SELECT')`).Scan(&editionsReady); err != nil || !editionsReady {
		return errors.New("apply migrations through database/031_studio_identities.sql and refresh API grants before starting the API")
	}
	app.playEdition = config.PlayEdition
	app.combinedEdition = config.CombinedEdition
	app.passwordLogin = config.PasswordLogin
	app.developmentSignup = config.DevelopmentSignup
	app.whatsAppRecoverySender = config.WhatsAppRecoverySender
	app.release = config.SentryRelease
	app.ipoJobToken = config.IPOJobToken
	app.androidUpdateDir, app.androidUpdateBusinessID = config.AndroidUpdateDir, config.AndroidUpdateBusinessID
	if config.IPOJobToken != "" {
		app.ipoDatabase, err = openIPOImportDatabase(ctx, config.IPODatabaseURL)
		if err != nil {
			return err
		}
		defer app.ipoDatabase.Close()
		stopImporter := startIPOImporter(ctx, app.ipoDatabase)
		defer stopImporter()
	}
	if config.WhatsAppDatabaseURL != "" {
		app.whatsapp, err = openWhatsAppService(ctx, config.WhatsAppDatabaseURL)
		if err != nil {
			return err
		}
		defer app.whatsapp.close()
		if config.FCMProjectID != "" {
			sender, err := newFCMSender(ctx, config.FCMProjectID, config.FCMCredentialsFile)
			if err != nil {
				return err
			}
			stopPush := startProfilePush(ctx, app.whatsapp.db, sender, app.whatsapp.pushWake)
			defer stopPush()
		}
		app.whatsapp.developmentSignup = config.DevelopmentSignup
		if err = app.whatsapp.resume(); err != nil {
			return errors.New("could not restore mapped WhatsApp accounts")
		}
	}
	if config.SentryDSN != "" {
		stopPerformance := startPerformanceMonitor(ctx, app, config)
		defer stopPerformance()
	}
	if config.AzureVM != nil {
		app.azureVM = newAzureVMRecovery(*config.AzureVM)
		stopRecovery := app.azureVM.start(ctx)
		defer stopRecovery()
	}
	handler := app.routes()
	if config.CombinedEdition {
		handler, err = withPlayRoutes(handler, db, config.SentryRelease)
		if err != nil {
			return err
		}
	}
	server := &http.Server{Addr: config.Addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	serverErr := make(chan error, 1)
	listener, err := net.Listen("tcp", config.Addr)
	if err != nil {
		return fmt.Errorf("HTTP listener: %w", err)
	}
	go func() { serverErr <- server.Serve(listener) }()
	log.Printf("IPO API listening on http://%s", config.Addr)
	sentry.NewLogger(ctx).Info().Emit("IPO API started")
	select {
	case err := <-serverErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("HTTP server: %w", err)
		}
	case <-ctx.Done():
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return errors.New("HTTP server shutdown failed")
		}
	}
	return nil
}

// Play shares only the restricted API pool. Its handler never receives the private
// worker, importer, device files, passwordless sign-in routes or login limiter.
func withPlayRoutes(private http.Handler, db *sql.DB, release string) (http.Handler, error) {
	play, err := newAPI(db)
	if err != nil {
		return nil, err
	}
	play.playEdition = true
	play.release = release
	mux := http.NewServeMux()
	mux.Handle("/play/", http.StripPrefix("/play", play.routes()))
	mux.Handle("/", private)
	return mux, nil
}

func (a *api) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", a.health)
	mux.HandleFunc("POST /api/logout", a.logout)
	mux.HandleFunc("PUT /api/push-devices/{installationID}", a.registerPushDevice)
	mux.HandleFunc("POST /api/auth/refresh", a.refreshSession)
	mux.HandleFunc("GET /api/sessions", a.listSessions)
	mux.HandleFunc("DELETE /api/sessions/{id}", a.removeSession)
	mux.HandleFunc("POST /api/logout-all", a.logoutAll)
	mux.HandleFunc("GET /api/me", a.me)
	mux.HandleFunc("GET /api/businesses/{businessID}/staff", a.protect(businessAdminRead, a.listStaff))
	mux.HandleFunc("POST /api/businesses/{businessID}/staff", a.protect(businessAdmin, a.createStaff))
	mux.HandleFunc("GET /api/businesses/{businessID}/customers", a.protect(businessRead, a.listCustomers))
	mux.HandleFunc("POST /api/businesses/{businessID}/customers", a.protect(businessMember, a.createCustomer))
	mux.HandleFunc("POST /api/businesses/{businessID}/contacts", a.protect(businessMember, a.importContacts))
	mux.HandleFunc("GET /api/businesses/{businessID}/contacts", a.protect(businessRead, a.lookupContact))
	mux.HandleFunc("GET /api/businesses/{businessID}/contacts/sync", a.protect(businessRead, a.syncContactDirectory))
	mux.HandleFunc("GET /api/businesses/{businessID}/data/sync", a.protect(businessRead, a.syncBusinessData))
	mux.HandleFunc("GET /api/businesses/{businessID}/studio", a.protect(businessRead, a.studioHome))
	mux.HandleFunc("GET /api/businesses/{businessID}/studio/history", a.protect(businessRead, a.studioHistory))
	mux.HandleFunc("DELETE /api/businesses/{businessID}/contacts", a.protect(businessMember, a.removeContactName))
	mux.HandleFunc("GET /api/businesses/{businessID}/ipos", a.protect(businessRead, a.listIPOs))
	mux.HandleFunc("GET /api/businesses/{businessID}/ipos/import-status", a.protect(businessRead, a.ipoImportStatus))
	mux.HandleFunc("POST /api/businesses/{businessID}/ipos", a.protect(businessAdmin, a.createIPO))
	mux.HandleFunc("GET /api/businesses/{businessID}/ipos/{ipoID}/analytics-assumptions", a.protect(businessRead, a.getAnalyticsAssumptions))
	mux.HandleFunc("PUT /api/businesses/{businessID}/ipos/{ipoID}/analytics-assumptions", a.protect(businessAdmin, a.putAnalyticsAssumptions))
	mux.HandleFunc("GET /api/businesses/{businessID}/ipos/{ipoID}/analytics-assumptions/history", a.protect(businessRead, a.analyticsAssumptionHistory))
	mux.HandleFunc("GET /api/businesses/{businessID}/dashboard/ipos/{ipoID}", a.protect(businessRead, a.getLivePosition))
	mux.HandleFunc("GET /api/businesses/{businessID}/dashboard/ipos", a.protect(businessRead, a.listPositionBooks))
	mux.HandleFunc("GET /api/businesses/{businessID}/form-types", a.protect(businessRead, a.listFormTypes))
	mux.HandleFunc("GET /api/businesses/{businessID}/transactions", a.protect(businessRead, a.listTransactions))
	mux.HandleFunc("POST /api/businesses/{businessID}/transactions", a.protect(businessMember, a.createTransaction))
	mux.HandleFunc("GET /api/businesses/{businessID}/transactions/{id}", a.protect(businessRead, a.getTransaction))
	mux.HandleFunc("PUT /api/businesses/{businessID}/transactions/{id}", a.protect(businessMember, a.editTransaction))
	mux.HandleFunc("POST /api/businesses/{businessID}/transactions/{id}/cancel", a.protect(businessMember, a.cancelTransaction))
	mux.HandleFunc("GET /api/businesses/{businessID}/transactions/{id}/history", a.protect(businessRead, a.transactionHistory))
	if a.playEdition {
		mux.HandleFunc("POST /api/auth/password", a.login)
	} else {
		mux.HandleFunc("POST /internal/jobs/ipo-refresh", a.triggerIPORefresh)
		mux.HandleFunc("POST /api/login", a.login)
		mux.HandleFunc("POST /api/auth/whatsapp/start", a.startWhatsAppLogin)
		mux.HandleFunc("POST /api/auth/whatsapp/status", a.whatsAppLoginStatus)
		mux.HandleFunc("POST /api/auth/whatsapp/verify-code", a.verifyWhatsAppRecoveryCode)
		mux.HandleFunc("POST /api/auth/whatsapp/exchange", a.exchangeWhatsAppLogin)
		mux.HandleFunc("POST /api/auth/device-tokens", a.createDeviceToken)
		mux.HandleFunc("POST /api/auth/device-tokens/exchange", a.exchangeDeviceToken)
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts/{id}/disconnect", a.protect(businessMember, a.disconnectWhatsAppAccount))
		mux.HandleFunc("GET /api/businesses/{businessID}/android-update", a.protect(businessRead, a.androidUpdate))
		mux.HandleFunc("GET /api/businesses/{businessID}/whatsapp-accounts", a.protect(businessRead, a.listWhatsAppAccounts))
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts", a.protect(businessMember, a.createWhatsAppAccount))
		mux.HandleFunc("GET /api/businesses/{businessID}/whatsapp-accounts/{id}", a.protect(businessRead, a.getWhatsAppAccount))
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts/{id}/pair", a.protect(businessMember, a.pairWhatsAppAccount))
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts/{id}/connect", a.protect(businessMember, a.connectWhatsAppAccount))
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts/{id}/check-number", a.protect(businessMember, a.checkWhatsAppNumber))
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts/{id}/contact-profile", a.protect(businessMember, a.whatsAppContactProfile))
		mux.HandleFunc("POST /api/businesses/{businessID}/whatsapp-accounts/{id}/prepare-recipient", a.protect(businessMember, a.whatsAppPrepareRecipient))
		mux.HandleFunc("GET /api/businesses/{businessID}/whatsapp-accounts/{id}/connection", a.protect(businessMember, a.whatsAppConnection))
		mux.HandleFunc("GET /api/businesses/{businessID}/whatsapp-accounts/{id}/qr", a.protect(businessMember, a.whatsAppQR))
		mux.HandleFunc("GET /api/businesses/{businessID}/transactions/{id}/confirmation", a.protect(businessRead, a.getConfirmation))
		mux.HandleFunc("POST /api/businesses/{businessID}/transactions/{id}/confirmation/retry", a.protect(businessMember, a.retryConfirmation))
	}
	observed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		defer func() {
			route := r.Pattern
			if route == "" {
				route = "unmatched route"
			}
			sentry.NewMeter(r.Context()).Distribution("server.http.duration", float64(time.Since(started))/float64(time.Millisecond),
				sentry.WithUnit(sentry.UnitMillisecond), sentry.WithAttributes(attribute.String("http.route", route)))
		}()
		mux.ServeHTTP(w, r)
	})
	handler := sentryhttp.New(sentryhttp.Options{Repanic: true}).Handle(observed)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		handler.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *api) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	var ready int
	if a.db.QueryRowContext(ctx, "SELECT 1").Scan(&ready) != nil {
		fail(w, 503, "database_unavailable", "Database is unavailable")
		return
	}
	w.Header().Set("X-Venweb-Studio-Inputs", "1")
	w.Header().Set("X-Venweb-Studio-Window", "1")
	w.Header().Set("X-Venweb-Studio-Identities", "1")
	w.Header().Set("X-Venweb-Studio-Contact-Aliases", "1")
	w.Header().Set("X-Venweb-Studio-Contact-Usage", "1")
	status := map[string]any{"status": "ok"}
	if a.combinedEdition {
		status["play"] = true
		status["whatsapp"] = a.whatsapp != nil
		status["android_updates"] = a.androidUpdateDir != ""
	}
	if a.azureVM != nil {
		status["azure_vm"] = a.azureVM.status.Load()
	}
	writeJSON(w, 200, status)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, 400, "invalid_json", "Supply one JSON object with supported fields (maximum 64 KiB)")
		return false
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		fail(w, 400, "invalid_json", "Supply exactly one JSON object")
		return false
	}
	return true
}

func dbFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "not_found", "Record not found")
		return
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			fail(w, 409, "conflict", "A record with this identity already exists")
			return
		case "23503", "23514", "23502", "22003", "22007", "22P02", "P0001":
			fail(w, 400, "invalid_record", "The record violates validation or references an unavailable record")
			return
		}
		log.Printf("database request failed (SQLSTATE %s)", pgErr.Code)
	} else {
		log.Printf("database request failed (%T)", err)
	}
	sentry.CaptureException(errors.New("unexpected database failure"))
	sentry.NewLogger(context.Background()).Error().Emit("Unexpected database failure")
	fail(w, 500, "internal_error", "The request could not be completed")
}

func queryJSON(w http.ResponseWriter, r *http.Request, db *sql.DB, status int, query string, args ...any) {
	var data json.RawMessage
	if err := db.QueryRowContext(r.Context(), query, args...).Scan(&data); err != nil {
		dbFailure(w, err)
		return
	}
	writeJSON(w, status, data)
}
