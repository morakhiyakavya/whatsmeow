package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/store/sqlstore/upgrades"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type pairingClient interface {
	confirmationSender
	IsConnected() bool
	IsLoggedIn() bool
	ConnectContext(context.Context) error
	Disconnect()
	AddEventHandler(whatsmeow.EventHandler) uint32
	GetQRChannel(context.Context) (<-chan whatsmeow.QRChannelItem, error)
	PairPhone(context.Context, string, bool, whatsmeow.PairClientType, string) (string, error)
	Logout(context.Context) error
	IsOnWhatsApp(context.Context, []string) ([]types.IsOnWhatsAppResponse, error)
	GetUserInfo(context.Context, []types.JID) (map[types.JID]types.UserInfo, error)
	GetUserDevices(context.Context, []types.JID) ([]types.JID, error)
	GetProfilePictureInfo(context.Context, types.JID, *whatsmeow.GetProfilePictureParams) (*types.ProfilePictureInfo, error)
}

type connectionState struct {
	State     string    `json:"state"`
	Method    string    `json:"method,omitempty"`
	Code      string    `json:"code,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	NextStep  string    `json:"next_step,omitempty"`
}

type accountConnection struct {
	mu sync.Mutex
	connectionState
	phone         string
	done          chan struct{}
	proof         []byte
	logout        chan chan error
	numberChecks  chan numberCheck
	profiles      chan profileRequest
	preparations  chan recipientPreparation
	deliveries    chan struct{}
	recoveryCodes chan recoveryCodeDelivery
	telemetryCtx  context.Context
	telemetryKey  string
}

func (c *accountConnection) state() connectionState {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.connectionState
	if !s.ExpiresAt.IsZero() && !time.Now().Before(s.ExpiresAt) {
		s.Code = ""
	}
	return s
}

func (c *accountConnection) update(state, code string, expires time.Time) {
	c.mu.Lock()
	changed := c.State != state
	c.State, c.Code, c.ExpiresAt = state, code, expires
	c.mu.Unlock()
	if changed && c.telemetryCtx != nil {
		sentry.NewLogger(c.telemetryCtx).Info().String("worker.key", c.telemetryKey).String("worker.state", state).Emit("WhatsApp account state changed")
	}
}

type whatsAppService struct {
	mu                sync.Mutex
	ctx               context.Context
	cancel            context.CancelFunc
	wg                sync.WaitGroup
	db                *sql.DB
	store             *sqlstore.Container
	accounts          map[string]*accountConnection
	newClient         func(*store.Device) pairingClient
	pushWake          chan struct{}
	developmentSignup bool
}

func openWhatsAppService(ctx context.Context, dsn string) (*whatsAppService, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid WHATSAPP_DATABASE_URL")
	}
	config.RuntimeParams["search_path"] = "whatsapp"
	config.Tracer = databaseTrace{pool: "whatsapp"}
	config.ConnectTimeout = 10 * time.Second
	db := stdlib.OpenDB(*config)
	db.SetMaxOpenConns(40)
	db.SetMaxIdleConns(5)
	container := sqlstore.NewWithDB(db, "pgx", nil)
	readyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err = prepareWhatsAppStore(readyCtx, db, container)
	if err != nil {
		_ = db.Close()
		return nil, errors.New("WhatsApp storage setup failed; check credentials, schema permissions and server availability")
	}
	serviceCtx, stop := context.WithCancel(ctx)
	s := &whatsAppService{ctx: serviceCtx, cancel: stop, db: db, store: container, accounts: make(map[string]*accountConnection), pushWake: make(chan struct{}, 1)}
	s.newClient = func(device *store.Device) pairingClient {
		client := whatsmeow.NewClient(device, nil)
		client.InitialAutoReconnect = true
		client.DisableLoginAutoReconnect = true
		return client
	}
	s.wg.Add(1)
	go s.listenForWork(config)
	return s, nil
}

func prepareWhatsAppStore(ctx context.Context, db *sql.DB, container *sqlstore.Container) error {
	// A runtime-only login must never attempt DDL on the shared session store.
	var canMigrate bool
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(has_schema_privilege(to_regnamespace('whatsapp'),'CREATE'),
		has_database_privilege(current_database(),'CREATE'))`).Scan(&canMigrate); err != nil {
		return err
	}
	if canMigrate {
		if _, err := db.ExecContext(ctx, "CREATE SCHEMA IF NOT EXISTS whatsapp"); err != nil {
			return err
		}
		return container.Upgrade(ctx)
	}
	var version, compat int
	if err := db.QueryRowContext(ctx, "SELECT version,compat FROM whatsapp.whatsmeow_version").Scan(&version, &compat); err != nil {
		return err
	}
	if version < len(upgrades.Table) || compat > len(upgrades.Table) {
		return errors.New("incompatible WhatsApp store schema")
	}
	return nil
}

func (s *whatsAppService) close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
	_ = s.store.Close()
}

func (s *whatsAppService) start(user actor, id, method, phone string, proof ...[]byte) (*accountConnection, error) {
	user.BusinessID, id = strings.ToLower(user.BusinessID), strings.ToLower(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return nil, errors.New("service_stopped")
	}
	key := user.BusinessID + "/" + id
	var loginProof []byte
	if len(proof) > 0 {
		loginProof = proof[0]
	}
	if c := s.accounts[key]; c != nil {
		select {
		case <-c.done:
		default:
			if method == "" && c.state().State == "connected" {
				return c, nil
			}
			if !bytes.Equal(c.proof, loginProof) {
				return nil, errors.New("connection_in_progress")
			}
			if c.Method != method || c.phone != phone {
				return nil, errors.New("connection_in_progress")
			}
			return c, nil
		}
	}
	// shortcut: at most 32 active accounts and 64 status entries; raise these with the worker pool capacity.
	active := 0
	for key, c := range s.accounts {
		select {
		case <-c.done:
			if len(s.accounts) >= 64 {
				delete(s.accounts, key)
			}
		default:
			active++
		}
	}
	if active >= 32 {
		return nil, errors.New("connection_capacity")
	}
	c := &accountConnection{connectionState: connectionState{State: "connecting", Method: method}, phone: phone, done: make(chan struct{}), proof: loginProof, logout: make(chan chan error), numberChecks: make(chan numberCheck), profiles: make(chan profileRequest), preparations: make(chan recipientPreparation), deliveries: make(chan struct{}, 1), recoveryCodes: make(chan recoveryCodeDelivery, 8), telemetryCtx: s.ctx, telemetryKey: performanceKey(key)}
	s.accounts[key] = c
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(c.done)
		restoring := method == ""
		retryDelay := time.Second
		for {
			state := s.run(user, id, c, restoring)
			if state == "connection_rejected" {
				c.update("connection_failed", "", time.Time{})
				return
			}
			if current := c.state().State; current == "connected" || (!restoring && current == "reconnecting") {
				restoring = true
				retryDelay = time.Second
			}
			if !restoring || (state != "busy" && state != "storage_unavailable" && state != "connection_failed" && state != "binding_failed") {
				c.update(state, "", time.Time{})
				return
			}
			delay := retryDelay
			if state == "busy" {
				c.update("waiting_for_worker", "", time.Time{})
				delay = time.Second
			} else {
				c.update("reconnecting", "", time.Time{})
				retryDelay = min(2*retryDelay, 30*time.Second)
			}
			retry := time.NewTimer(delay)
			select {
			case <-s.ctx.Done():
				retry.Stop()
				c.update("disconnected", "", time.Time{})
				return
			case result := <-c.logout:
				retry.Stop()
				result <- errors.New("remote_unlink_unavailable")
				c.update("needs_relink", "", time.Time{})
				return
			case <-retry.C:
			}
		}
	}()
	return c, nil
}

func (s *whatsAppService) state(businessID, id string) (connectionState, bool) {
	s.mu.Lock()
	c := s.accounts[strings.ToLower(businessID+"/"+id)]
	s.mu.Unlock()
	if c == nil {
		return connectionState{}, false
	}
	return c.state(), true
}

const activeWhatsAppAccount = `SELECT wa.device_jid FROM ipo_pos.whatsapp_accounts wa
    JOIN ipo_pos.business_memberships m ON m.business_id=wa.business_id AND m.user_id=wa.linked_by_user_id
    JOIN ipo_pos.users u ON u.id=m.user_id JOIN ipo_pos.businesses b ON b.id=m.business_id
    WHERE wa.business_id=$1 AND wa.id=$2 AND wa.linked_by_user_id=$3
    AND m.disabled_at IS NULL AND u.disabled_at IS NULL AND b.archived_at IS NULL
    AND (wa.device_jid IS NULL OR wa.unlinked_at IS NULL)`

const pendingSignupAccount = `SELECT NULL::text FROM ipo_pos.login_attempts a
    WHERE a.signup_business_id=$1 AND a.signup_account_id=$2 AND a.signup_user_id=$3 AND a.token_hash=$4
    AND a.state='pending' AND a.expires_at>now() AND a.consumed_at IS NULL
    AND NOT EXISTS (SELECT 1 FROM ipo_pos.users WHERE phone_number=a.phone_number)`

func (s *whatsAppService) run(user actor, id string, c *accountConnection, restoring bool) string {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	acquire := startOperation(ctx, "db.pool.acquire", "whatsapp.account.acquire")
	acquire.SetTag("worker.key", performanceKey(strings.ToLower(user.BusinessID+"/"+id)))
	conn, err := s.db.Conn(acquire.Context())
	finishOperation(acquire, err)
	if err != nil {
		return "storage_unavailable"
	}
	// Returning a session-locked connection to a pool would retain its lock.
	defer func() { _ = conn.Raw(func(any) error { return driver.ErrBadConn }); _ = conn.Close() }()
	var locked bool
	if err = conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1,0))", "ipo-whatsapp/"+user.BusinessID+"/"+id).Scan(&locked); err != nil {
		return "storage_unavailable"
	}
	if !locked {
		return "busy"
	}
	if err = conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1,0))", "ipo-whatsapp-user/"+user.UserID).Scan(&locked); err != nil {
		return "storage_unavailable"
	}
	if !locked {
		return "busy"
	}
	var otherBinding bool
	if err = conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ipo_pos.whatsapp_accounts WHERE linked_by_user_id=$1 AND (business_id,id)<>($2,$3) AND device_jid IS NOT NULL)`, user.UserID, user.BusinessID, id).Scan(&otherBinding); err != nil {
		return "storage_unavailable"
	}
	if otherBinding {
		return "already_paired"
	}
	var saved sql.NullString
	accountQuery := activeWhatsAppAccount
	accountArgs := []any{user.BusinessID, id, user.UserID}
	if s.developmentSignup && len(c.proof) > 0 {
		accountQuery += " UNION ALL " + pendingSignupAccount
		accountArgs = append(accountArgs, c.proof)
	}
	if err = conn.QueryRowContext(ctx, accountQuery, accountArgs...).Scan(&saved); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "account_unavailable"
		}
		return "storage_unavailable"
	}
	if err = recoverConfirmations(ctx, conn, user.BusinessID, id); err != nil {
		return "storage_unavailable"
	}
	device := s.store.NewDevice()
	if saved.Valid {
		if !restoring {
			return "already_paired"
		}
		jid, parseErr := types.ParseJID(saved.String)
		if parseErr != nil {
			return "invalid_binding"
		}
		device, err = s.store.GetDevice(ctx, jid)
		if err != nil {
			return "storage_unavailable"
		}
		if device == nil {
			if s.clearBinding(ctx, user, id, saved.String) != nil {
				return "storage_unavailable"
			}
			return "needs_relink"
		}
	} else if restoring {
		return "needs_relink"
	}
	client := s.newClient(device)
	defer func() { cancel(); client.Disconnect() }()
	lifecycle := make(chan any, 16)
	client.AddEventHandler(func(evt any) {
		if message, ok := evt.(*events.Message); ok {
			hash, approval := recoveryMessageHash(device, message)
			if !approval || !client.IsLoggedIn() || !client.IsConnected() {
				return
			}
			select {
			case lifecycle <- recoveryApproval{hash, message.Info.Timestamp, device.GetJID()}:
			case <-ctx.Done():
			}
			return
		}
		switch evt.(type) {
		case *events.PairSuccess, *events.Connected, *events.Disconnected, *events.ManualLoginReconnect,
			*events.Picture, *events.PushName, *events.BusinessName, *events.UserAbout, events.PermanentDisconnect:
			select {
			case lifecycle <- evt:
			case <-ctx.Done():
			}
		}
	})
	var qr <-chan whatsmeow.QRChannelItem
	if !saved.Valid {
		qr, err = client.GetQRChannel(ctx)
		if err != nil {
			return "pairing_failed"
		}
	}
	connect := startOperation(ctx, "whatsapp.connect", "whatsapp.connect")
	connect.SetTag("worker.key", performanceKey(strings.ToLower(user.BusinessID+"/"+id)))
	connectErr := client.ConnectContext(connect.Context())
	finishOperation(connect, connectErr)
	if connectErr != nil {
		return "connection_failed"
	}
	// Preserve prompt session-lock connection recovery independently of delivery wake-ups.
	checks := time.NewTicker(2 * time.Second)
	defer checks.Stop()
	var expiry <-chan time.Time
	var timer *time.Timer
	if !saved.Valid {
		timer = time.NewTimer(3 * time.Minute)
		defer timer.Stop()
		expiry = timer.C
	}
	// Whatsmeow authenticates before its asynchronous setup emits Connected.
	// Hold only live self-chat digests until this binding has been revalidated.
	var early []recoveryApproval
	approve := func(proof recoveryApproval) error {
		eventCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		return s.approveRecovery(eventCtx, user, id, saved.String, proof)
	}
	phoneRequested := false
	deliveries := time.NewTicker(30 * time.Second)
	defer deliveries.Stop()
	for {
		select {
		case request := <-c.recoveryCodes:
			if !saved.Valid || c.state().State != "connected" || request.sender != "+"+device.GetJID().User || !time.Now().Before(request.expiresAt) {
				log.Print("WhatsApp recovery sender unavailable")
				continue
			}
			deadline := time.Now().Add(8 * time.Second)
			if request.expiresAt.Before(deadline) {
				deadline = request.expiresAt
			}
			sendCtx, stop := context.WithDeadline(ctx, deadline)
			var current sql.NullString
			if err := conn.QueryRowContext(sendCtx, activeWhatsAppAccount, user.BusinessID, id, user.UserID).Scan(&current); err != nil || current != saved {
				log.Print("WhatsApp recovery sender unavailable")
			} else if request.send(sendCtx, client) != nil {
				log.Print("WhatsApp recovery code delivery failed")
			}
			stop()
		case request := <-c.preparations:
			prepareCtx, stop := context.WithCancel(request.ctx)
			stopOnShutdown := context.AfterFunc(ctx, stop)
			var current sql.NullString
			err = conn.QueryRowContext(prepareCtx, activeWhatsAppAccount, user.BusinessID, id, user.UserID).Scan(&current)
			if err == nil && (current != saved || !saved.Valid || c.state().State != "connected") {
				err = errProfileUnavailable
			}
			if err == nil {
				err = prepareRecipient(prepareCtx, client, device, request.phone)
			}
			stopOnShutdown()
			stop()
			request.result <- err
		case request := <-c.profiles:
			process := startOperation(request.ctx, "whatsapp.profile", "whatsapp.profile.process")
			profileCtx, stop := context.WithCancel(process.Context())
			stopOnShutdown := context.AfterFunc(ctx, stop)
			var current sql.NullString
			err = conn.QueryRowContext(profileCtx, activeWhatsAppAccount, user.BusinessID, id, user.UserID).Scan(&current)
			result := profileResult{err: err}
			if errors.Is(err, sql.ErrNoRows) || (err == nil && (current != saved || !saved.Valid || c.state().State != "connected")) {
				result.err = errProfileUnavailable
			} else if err == nil {
				result.profile, result.err = lookupContactProfile(profileCtx, client, device.Contacts, request.phone)
				if result.err == nil {
					result.profile.Revision, result.err = saveProfileObservation(profileCtx, s.db, user, id, saved.String,
						request.phone, result.profile.PictureState, result.profile.pictureID, time.Time{})
				}
			}
			finishOperation(process, result.err)
			stopOnShutdown()
			stop()
			request.result <- result
		case request := <-c.numberChecks:
			process := startOperation(request.ctx, "whatsapp.number_check", "whatsapp.number_check.process")
			checkCtx, stop := context.WithCancel(process.Context())
			stopOnShutdown := context.AfterFunc(ctx, stop)
			var current sql.NullString
			err = conn.QueryRowContext(checkCtx, activeWhatsAppAccount, user.BusinessID, id, user.UserID).Scan(&current)
			result := numberCheckResult{err: err}
			if errors.Is(err, sql.ErrNoRows) || (err == nil && (current != saved || !saved.Valid || c.state().State != "connected")) {
				result.err = errNumberCheckUnavailable
			} else if err == nil {
				result.registered, result.err = checkRegisteredNumber(checkCtx, client, request.phone)
				if result.err == nil {
					result.err = conn.QueryRowContext(checkCtx, `INSERT INTO ipo_pos.whatsapp_number_checks
						(business_id,phone_number,registered,whatsapp_account_id) VALUES($1,$2,$3,$4)
						ON CONFLICT (business_id,phone_number) DO UPDATE
						SET registered=EXCLUDED.registered,checked_at=clock_timestamp(),whatsapp_account_id=EXCLUDED.whatsapp_account_id
						RETURNING checked_at`, user.BusinessID, request.phone, result.registered, id).Scan(&result.checkedAt)
					if result.err != nil && checkCtx.Err() == nil {
						result.err = errNumberCheckStorage
					} else if checkCtx.Err() != nil {
						result.err = checkCtx.Err()
					}
				}
			}
			finishOperation(process, result.err)
			stopOnShutdown()
			stop()
			request.result <- result
		case result := <-c.logout:
			logoutCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			logout := startOperation(logoutCtx, "whatsapp.logout", "whatsapp.logout")
			logoutErr := client.Logout(logout.Context())
			finishOperation(logout, logoutErr)
			stop()
			result <- logoutErr
			return "needs_relink"
		case <-ctx.Done():
			return "disconnected"
		case <-expiry:
			return "expired"
		case <-deliveries.C:
			signalWork(c.deliveries)
		case <-c.deliveries:
			if c.state().State == "connected" {
				worked, deliveryErr := deliverConfirmation(ctx, conn, user, id, saved.String, client)
				if deliveryErr != nil {
					if errors.Is(deliveryErr, sql.ErrNoRows) {
						return "account_unavailable"
					}
					return "storage_unavailable"
				}
				if worked {
					signalWork(c.deliveries)
				}
			}
		case <-checks.C:
			checkCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			guard := startOperation(checkCtx, "whatsapp.guard", "whatsapp.account.guard")
			guard.SetTag("worker.key", performanceKey(user.BusinessID+"/"+id))
			var current sql.NullString
			err = conn.QueryRowContext(guard.Context(), accountQuery, accountArgs...).Scan(&current)
			finishOperation(guard, err)
			stop()
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "storage_unavailable"
			}
			if err != nil || current != saved {
				return "account_unavailable"
			}
		case item, ok := <-qr:
			if !ok {
				return "pairing_failed"
			}
			switch item.Event {
			case whatsmeow.QRChannelEventCode:
				if c.Method == "phone" {
					if !phoneRequested {
						phoneRequested = true
						phoneCtx, stop := context.WithTimeout(ctx, 15*time.Second)
						pair := startOperation(phoneCtx, "whatsapp.connect", "whatsapp.pair_phone")
						code, phoneErr := client.PairPhone(pair.Context(), c.phone, false, whatsmeow.PairClientChrome, "Chrome (Windows)")
						finishOperation(pair, phoneErr)
						stop()
						if phoneErr != nil {
							return "pairing_failed"
						}
						c.update("awaiting_phone", code, time.Now().Add(2*time.Minute))
					}
				} else {
					c.update("awaiting_qr", item.Code, time.Now().Add(item.Timeout))
				}
			case whatsmeow.QRChannelSuccess.Event:
				qr = nil
				if c.state().State != "connected" {
					c.update("finishing_pairing", "", time.Time{})
				}
			case whatsmeow.QRChannelScannedWithoutMultidevice.Event:
				// The same QR can be scanned after enabling Linked devices.
			default:
				return "pairing_failed"
			}
		case evt := <-lifecycle:
			switch evt := evt.(type) {
			case *events.PushName, *events.BusinessName, *events.UserAbout:
				if saved.Valid && c.state().State == "connected" {
					eventCtx, stop := context.WithTimeout(ctx, 5*time.Second)
					err = s.contactMetadataChanged(eventCtx, device, user, id, saved.String, evt)
					stop()
					if err != nil {
						return "storage_unavailable"
					}
				}
			case recoveryApproval:
				if !saved.Valid || saved.String != evt.jid.String() {
					continue
				}
				if c.state().State != "connected" {
					if len(early) < cap(lifecycle) {
						early = append(early, evt)
					}
				} else if approve(evt) != nil {
					return "storage_unavailable"
				}
			case *events.Picture:
				if saved.Valid && c.state().State == "connected" {
					eventCtx, stop := context.WithTimeout(ctx, 5*time.Second)
					err = s.pictureChanged(eventCtx, device, user, id, saved.String, evt)
					stop()
					if err != nil {
						return "storage_unavailable"
					}
				}
			case *events.PairSuccess, *events.Connected:
				jid := device.GetJID()
				if jid.Server != types.DefaultUserServer || jid.Device == 0 || !phonePattern.MatchString("+"+jid.User) || (c.Method == "phone" && "+"+jid.User != c.phone) {
					if !saved.Valid {
						cleanup, stop := context.WithTimeout(ctx, 5*time.Second)
						_ = client.Logout(cleanup)
						stop()
					}
					return "invalid_identity"
				}
				// shortcut: a crash after key persistence needs fresh pairing; add recovery if interrupted pairings become frequent.
				var proof []byte
				if !saved.Valid {
					proof = c.proof
				}
				if s.bind(ctx, user, id, jid.String(), "+"+jid.User, proof) != nil {
					if !saved.Valid {
						cleanup, stop := context.WithTimeout(ctx, 5*time.Second)
						_ = client.Logout(cleanup)
						stop()
					}
					return "binding_failed"
				}
				saved = sql.NullString{String: jid.String(), Valid: true}
				c.update("finishing_pairing", "", time.Time{})
				if _, connected := evt.(*events.Connected); connected {
					expiry = nil
					c.update("connected", "", time.Time{})
					for _, proof := range early {
						if approve(proof) != nil {
							return "storage_unavailable"
						}
					}
					early = nil
					signalWork(c.deliveries)
				}
			case *events.ManualLoginReconnect:
				early = nil
				client.Disconnect()
				reconnect := startOperation(ctx, "whatsapp.connect", "whatsapp.reconnect")
				reconnect.SetTag("worker.key", performanceKey(strings.ToLower(user.BusinessID+"/"+id)))
				reconnectErr := client.ConnectContext(reconnect.Context())
				finishOperation(reconnect, reconnectErr)
				if reconnectErr != nil {
					return "connection_failed"
				}
			case *events.Disconnected:
				early = nil
				c.update("reconnecting", "", time.Time{})
			case *events.LoggedOut:
				if s.clearBinding(ctx, user, id, saved.String) != nil {
					return "storage_unavailable"
				}
				return "needs_relink"
			case events.PermanentDisconnect:
				return "connection_rejected"
			}
		}
	}
}

func (s *whatsAppService) bind(ctx context.Context, user actor, id, jid, phone string, proof []byte) (resultErr error) {
	span := startOperation(ctx, "whatsapp.lifecycle", "whatsapp.bind")
	span.SetTag("worker.key", performanceKey(user.BusinessID+"/"+id))
	defer func() { finishOperation(span, resultErr) }()
	ctx = span.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if len(proof) > 0 {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "ipo-login/"+phone); err != nil {
			return err
		}
		var signup bool
		err = tx.QueryRowContext(ctx, `SELECT signup_account_id IS NOT NULL FROM ipo_pos.login_attempts WHERE token_hash=$1
		AND ((user_id=$2 AND whatsapp_account_id=$3 AND business_id=$6)
            OR ($5 AND signup_user_id=$2 AND signup_account_id=$3 AND signup_business_id=$6))
		AND phone_number=$4 AND state='pending' AND expires_at>now() AND consumed_at IS NULL FOR UPDATE`, proof, user.UserID, id, phone, s.developmentSignup, user.BusinessID).Scan(&signup)
		if err != nil {
			return err
		}
		if signup {
			// shortcut: phone-based names and an isolated dev business; replace with master-admin provisioning before production onboarding.
			if _, err = tx.ExecContext(ctx, `INSERT INTO ipo_pos.users(id,name,phone_number) VALUES($1,$2,$2)`, user.UserID, phone); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO ipo_pos.businesses(id,name) VALUES($1,$2)`, user.BusinessID, "Development business "+phone); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO ipo_pos.business_memberships(business_id,user_id,role) VALUES($1,$2,'admin')`, user.BusinessID, user.UserID); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO ipo_pos.whatsapp_accounts(business_id,id,label,linked_by_user_id) VALUES($1,$2,'POS login',$3)`, user.BusinessID, id, user.UserID); err != nil {
				return err
			}
		}
	}
	result, err := tx.ExecContext(ctx, `UPDATE ipo_pos.whatsapp_accounts wa
        SET device_jid=$4,phone_number=$5,unlinked_at=NULL
        WHERE wa.business_id=$1 AND wa.id=$2 AND wa.linked_by_user_id=$3
        AND (wa.device_jid IS NULL OR wa.device_jid=$4)
        AND EXISTS (SELECT 1 FROM ipo_pos.business_memberships m JOIN ipo_pos.users u ON u.id=m.user_id
            JOIN ipo_pos.businesses b ON b.id=m.business_id
            WHERE m.business_id=wa.business_id AND m.user_id=wa.linked_by_user_id
            AND m.disabled_at IS NULL AND u.disabled_at IS NULL AND b.archived_at IS NULL)`, user.BusinessID, id, user.UserID, jid, phone)
	if err == nil {
		if n, countErr := result.RowsAffected(); countErr != nil || n != 1 {
			return errors.New("account unavailable")
		}
	}
	if err != nil {
		return err
	}
	if len(proof) > 0 {
		_, err = tx.ExecContext(ctx, `UPDATE ipo_pos.login_attempts a SET state='verified',auth_generation=wa.auth_generation,
            user_id=wa.linked_by_user_id,business_id=wa.business_id,whatsapp_account_id=wa.id
		FROM ipo_pos.whatsapp_accounts wa WHERE a.token_hash=$1 AND wa.business_id=$2 AND wa.id=$3`, proof, user.BusinessID, id)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *whatsAppService) clearBinding(ctx context.Context, user actor, id, jid string) (resultErr error) {
	span := startOperation(ctx, "whatsapp.lifecycle", "whatsapp.clear_binding")
	span.SetTag("worker.key", performanceKey(user.BusinessID+"/"+id))
	defer func() { finishOperation(span, resultErr) }()
	ctx = span.Context()
	_, err := s.db.ExecContext(ctx, `UPDATE ipo_pos.whatsapp_accounts SET device_jid=NULL,unlinked_at=now()
        WHERE business_id=$1 AND id=$2 AND linked_by_user_id=$3 AND device_jid=$4`, user.BusinessID, id, user.UserID, jid)
	return err
}

func (s *whatsAppService) resume() error {
	rows, err := s.db.QueryContext(s.ctx, `SELECT wa.business_id,wa.id,wa.linked_by_user_id FROM ipo_pos.whatsapp_accounts wa
        JOIN ipo_pos.business_memberships m ON m.business_id=wa.business_id AND m.user_id=wa.linked_by_user_id
        JOIN ipo_pos.users u ON u.id=m.user_id JOIN ipo_pos.businesses b ON b.id=m.business_id
        WHERE wa.device_jid IS NOT NULL AND wa.unlinked_at IS NULL
        AND m.disabled_at IS NULL AND u.disabled_at IS NULL AND b.archived_at IS NULL ORDER BY wa.created_at,wa.id LIMIT 32`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var user actor
		var id string
		if err = rows.Scan(&user.BusinessID, &id, &user.UserID); err != nil {
			return err
		}
		if _, err = s.start(user, id, "", ""); err != nil {
			return err
		}
	}
	return rows.Err()
}
