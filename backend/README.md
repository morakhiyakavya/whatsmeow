# IPO transaction API

This Go service implements the manual ledger milestone. It uses PostgreSQL for
application sign-in, business membership, customers, the shared IPO/form catalogue,
transactions, complete immutable transaction history, and business-owned WhatsApp
account registration. No frontend is required to exercise the API.

Optional [Azure Spot recovery](../docs/AZURE_VM_RECOVERY.md) runs on Render and
checks the configured importer VM every five minutes. Its last result appears
in `/health`; health requests themselves perform no Azure calls or mutations.

Transaction and analysis-input sync additionally requires migration 017 and
refreshed runtime grants. `GET /api/businesses/{businessID}/data/sync` provides
revision-checked deltas for transactions, saved assumptions and shared IPO/source
data. FCM carries only a business revision hint. See [the sync contract](../docs/BUSINESS_DATA_SYNC.md)
for Android refresh policy, payloads and rollout. Migration 018 additionally adds
versioned calculation basis and other premium cost/credit to the existing assumptions.
The live-position API calculates configured application forecasts and direct shares;
Android refreshes an open report after the existing business-data notification.

The [IPO catalogue importer](../docs/IPO_CATALOGUE.md) adds source-owned IPO terms,
subscriptions, reservations, promoter shareholding, anchor lock-ins and category
application amounts. A protected Sentry uptime POST queues a durable refresh job.
Apply migration 013 and runtime grants before starting this version.
The consolidated subscription increment requires
[migration 019](../database/019_combined_ipo_subscriptions.sql) after migrations
001–018. Automatic discovery covers NSE-listed Mainboard and SME IPOs.
Mainboard demand prefers NSE's published combined NSE+BSE table, falling back
per category to labelled NSE-only counts when combined data is unavailable. NSE SME demand
uses its single-exchange book. Coverage and upstream publication times are
returned with each observation. See [source coverage](../docs/IPO_CATALOGUE.md#sources-and-preservation).
Migration [022](../database/022_ipo_filing_calendar.sql) adds tentative Mainboard
calendar entries backed by SEBI filings and dated IPO Watch windows.
The dashboard assumptions increment additionally requires
[migration 015](../database/015_dashboard_assumptions.sql) after 014 and refreshed
runtime grants. The current contact-notification increment below also requires 016.

The contact-notification extension requires [migration 016](../database/016_contact_directory_push.sql)
and refreshed runtime grants before starting this version. Shared names, customer
details and WhatsApp registration changes notify eligible Android installations;
WhatsApp name/About events also invalidate the existing profile cache. See the
[FCM contract](../docs/FCM_ANDROID_HANDOVER.md) for payloads and rollout requirements.

Android's local directory uses `GET /api/businesses/{businessID}/contacts/sync`.
This authenticated, business-scoped feed returns customers, the requesting user's
shared display names and saved registration observations in pages of up to 100
records. Studio adds `include_aliases=1` to search every currently shared spelling
in the selected business while retaining one preferred name per number. On the
first page, `include_usage=1` returns confirmed trade counts by phone number
using the business data revision from migration 017. Both health routes advertise
`X-Venweb-Studio-Contact-Aliases: 1` and `X-Venweb-Studio-Contact-Usage: 1`.
See the [local synchronisation contract](../docs/FCM_ANDROID_HANDOVER.md#local-directory-synchronisation)
for revisions, cursors and atomic client publication.

For the complete staff and mobile workflow, read the
[POS transactions and shared contacts guide](../docs/POS_AND_CONTACTS_GUIDE.md). It covers
transaction entry, contact uploads, name changes, new numbers, withdrawals, provenance
and the distinction between implemented APIs and remaining mobile work.

For linked-account sign-in recovery, Android approval/expiry/retry behaviour and
private session diagnostics, see the [Android recovery contract](../docs/ANDROID_ACCOUNT_RECOVERY.md).

The [dashboard requirements](../docs/IPO_POSITION_REPORTING.md) and
[proposed analytics database/API design](../docs/IPO_ANALYTICS_DESIGN.md) describe
net-first reporting, forecasts, manual allotment inputs and locked daily history.
The assumptions/history API and source-basis storage are deployed. The live-position
detail/list APIs and Android report view are implemented. Reconciliation, daily
closes, listing references and CE/PE quote guidance remain subsequent increments.

## Local setup and start

From the repository root in PowerShell:

```powershell
# Once on a new machine/database. Uses your local PostgreSQL admin authentication.
./scripts/Setup-LocalDatabase.ps1
# Once to create the initial business/admin (safe to repeat; preserves passwords).
./scripts/Start-Api.ps1 -Bootstrap
# Keep this terminal running. Ctrl+C stops the API.
./scripts/Start-Api.ps1
```

The current workspace already has the `ipo_platform` database and root `.env`.
The setup script refuses to overwrite an existing `.env`, database or role.
For the local legacy bootstrap flow, explicitly set `ALLOW_PASSWORD_LOGIN=true`
and use `BOOTSTRAP_ADMIN_PHONE` and `BOOTSTRAP_ADMIN_PASSWORD` from `.env`.
Password login is disabled by default. Normal staff use the passwordless API below.
The initial phone `+919000000001` is a development placeholder, unrelated to your
WhatsApp number. An admin can create staff with actual phone numbers through
`POST /staff`. Bootstrap settings seed a new account; changing them later does
not reset an existing user's password or profile.

The scripts locate Go on PATH or the installed Go 1.27.1 directory. Direct usage:

```powershell
cd backend
go run . -env ../.env -bootstrap
go run . -env ../.env
```

`API_ADDR` defaults to `127.0.0.1:8180`. The environment file supports comments,
`KEY=value` lines and optional surrounding quotes; it does not execute shell code
or expand variables. Process environment variables override matching API settings.
On a host that provides `DATABASE_URL`, the environment file may be absent.
Without `API_ADDR`, a valid `PORT` binds the service to `0.0.0.0:PORT`.
See the [Render deployment guide](../docs/RENDER_DEPLOYMENT.md) for the hosted configuration.
The [Azure VM guide](../docs/AZURE_VM_DEPLOYMENT.md) records the separate Azure IPO
importer and the deferred WhatsApp handover; Render remains the application host.
See [backend CI/CD](../docs/CI_CD.md) for tested deployments to both hosts.

In another terminal:

```powershell
./scripts/Smoke-Api.ps1
```

This checks health, login, business access, the catalogue and WhatsApp account
reads, then logs out. It does not create demo customers or ledger entries. For a full flow, use
`backend/requests.http` or the isolated integration runner below.

## Sentry monitoring

The Go `net/http` service uses Sentry project
[`vanitilabs/whatsapp-pos-api`](https://vanitilabs.sentry.io/settings/projects/whatsapp-pos-api/).
Set `SENTRY_DSN` privately in the environment or the existing `.env` file; leaving
it unset disables telemetry. `SENTRY_ENVIRONMENT` defaults to `APP_ENV`, or
`production` when unset. `SENTRY_RELEASE` defaults to Render's `RENDER_GIT_COMMIT`;
set it explicitly for a named local release.

Tracing captures **100% in `APP_ENV=development`** and 10% in production.
The HTTP middleware captures panics and request timings while preserving Go's
existing panic behaviour. Unexpected database failures are also captured;
normal authentication and validation rejections are not reported as exceptions.
Selected structured logs cover API startup, unexpected database failures,
account-state changes and background/slow/failed operations.
Sentry Go 0.50 enables logs by default; the older `EnableLogs` option is unnecessary.
This does not forward all Render or WhatsApp library logs.

Telemetry excludes request bodies, headers, cookies, query parameters, user
information, raw request URLs, breadcrumbs, panic/error values and stack-frame
variables. Stack functions, files, lines, release and environment remain available.
Matched traces use route templates instead of business/customer IDs; unmatched
routes receive a generic name. Error values are deliberately generic, so use the
stack trace and protected operational logs for diagnosis. Shutdown flushes buffered
telemetry for up to two seconds.

Performance tracing additionally captures PostgreSQL query/fetch and connection
timings, WhatsApp queue admission and processing, user-info/picture/number requests,
connection/pairing/recovery work, confirmation sends and persistence, profile-push
attempts, and IPO collection/source/persistence. SQL spans contain the statement
operation and a stable fingerprint, never SQL text, arguments, URLs or error text.
Query/fetch spans begin after the Go SQL pool acquires a connection; cumulative
pool waits are measured separately. Existing ownership/session locks, retry rules
and delivery semantics are preserved.

See [server performance telemetry](../docs/SERVER_PERFORMANCE_TELEMETRY.md) for the
metric names, queue timing definitions, Sentry filters and verification evidence.
Metrics cover every instrumented execution independently of trace sampling; idle
job polls do not export traces. When a DSN is configured, a once-per-minute monitor
also records pool, runtime, worker-configuration and queue gauges. No new dependency,
schema migration, credential or public diagnostic endpoint is required.

The [Sentry uptime monitor](https://vanitilabs.sentry.io/monitors/10630540/)
requests the deployed `/health` every five minutes. It requires three consecutive
failures to open a downtime issue and one success to recover. The project's
high-priority notification rule is enabled. Monitoring does not guarantee continuous
Free-plan availability, and `/health` does not prove WhatsApp connectivity.
There is no frontend/mobile Session Replay integration in this repository.

## Database credentials

For a fresh hosted development database, follow the
[Supabase setup guide](../docs/SUPABASE_SETUP.md). It reuses the same migrations and
runtime permissions as local setup and keeps database passwords out of commands.

The root `.env` contains randomly generated local credentials:

| Setting | Purpose |
|---|---|
| `DATABASE_URL` | `ipo_platform_api` runtime role; no schema ownership, transaction deletion or truncation |
| `MIGRATION_DATABASE_URL` | `ipo_platform_owner`, which owns the application schemas |
| `WHATSAPP_DATABASE_URL` | Trusted pairing worker/viewer connection for WhatsApp migrations, sessions and verified account bindings |
| `WHATSAPP_RECOVERY_SENDER_PHONE` | Optional international number of the linked Whatsmeow account that sends Venweb recovery codes |
| `IPO_DATABASE_URL` | Optional trusted importer connection; defaults to `WHATSAPP_DATABASE_URL`. Set this and `IPO_JOB_TOKEN` without WhatsApp configuration on an IPO-only host |
| `APP_ENV` | `development` enables signup through the existing WhatsApp login flow; absent/`production` requires provisioned staff |
| `BOOTSTRAP_ADMIN_PASSWORD` | Initial app password, hashed with bcrypt when bootstrapped |

PostgreSQL listens on localhost:5432; the application database is `ipo_platform`.
Passwords are never printed by the setup or smoke scripts. `.env` is ignored by
Git and its Windows ACL grants access only to the current user and SYSTEM.
The connection uses `sslmode=disable` for local development. A remote deployment
needs verified TLS and credentials supplied privately to the server.

For a new database, apply `database/001_initial.sql`, `002_api.sql` and
`003_whatsapp_accounts.sql`, `004_contact_names.sql` and
`005_transaction_confirmations.sql`, `006_passwordless_sessions.sql`, then
`007_whatsapp_number_checks.sql`, `008_signed_transaction_quantity.sql`,
`009_signed_transaction_rate.sql`, `010_development_signup.sql` and
`011_contact_profile_push.sql`, `012_account_recovery.sql` and
`013_ipo_catalogue.sql` and `014_shareholder_form_type.sql` once,
in that order, as its migration owner. The API
does not execute migrations on startup. Apply only missing migrations to an
existing database. For the local installation that already has migrations 001/002:

```powershell
# From the repository root; enter the owner password privately when prompted.
& 'C:/Program Files/PostgreSQL/17/bin/psql.exe' -X -h localhost -U ipo_platform_owner -d ipo_platform -v ON_ERROR_STOP=1 -f database/003_whatsapp_accounts.sql
& 'C:/Program Files/PostgreSQL/17/bin/psql.exe' -X -h localhost -U ipo_platform_owner -d ipo_platform -v ON_ERROR_STOP=1 -c 'GRANT INSERT (business_id, label, linked_by_user_id) ON ipo_pos.whatsapp_accounts TO ipo_platform_api;'
```

For an existing installation through migration 003, apply `004_contact_names.sql`
and grant `SELECT, INSERT, UPDATE, DELETE ON ipo_pos.contact_names` to the API role.
The local setup script and disposable test role already include these grants.

After migration 004, apply `005_transaction_confirmations.sql` and grant
`SELECT, INSERT ON ipo_pos.transaction_confirmations` to the API role. Delivery
updates belong to the trusted WhatsApp worker, not the request role.

Apply `023_trade_edit_confirmations.sql` after 022 and before deploying the updated API.
It keys confirmation intents by transaction version, retaining existing receipts and
grants. Replace old WhatsApp workers before allowing opted-in edits to queue, since
old workers update confirmations by transaction ID alone.

After migration 005, apply `006_passwordless_sessions.sql` and grant `UPDATE ON
ipo_pos.login_sessions`, `INSERT, UPDATE, DELETE ON ipo_pos.device_login_tokens`,
`SELECT ON ipo_pos.login_attempts, ipo_pos.device_login_tokens`,
`UPDATE (consumed_at) ON ipo_pos.login_attempts` and `UPDATE (id) ON
ipo_pos.whatsapp_accounts` to the runtime role, in addition to its existing grants.
The identity-column grant permits row locking without granting binding/generation
updates. Existing users, sessions and account IDs are preserved; conflicting active
user/number links make the migration fail safely. Review those conflicts explicitly.

After migration 006, apply `007_whatsapp_number_checks.sql` and grant `SELECT ON
ipo_pos.whatsapp_number_checks` to the runtime role. Only the trusted worker needs
`INSERT, UPDATE` on this table; the local worker uses the migration owner. Do not
grant result writes to the ordinary API role. The local setup/test scripts already
apply migration 007. Startup requires it, including when the worker is disabled.

After migration 007, apply `008_signed_transaction_quantity.sql` as the migration
owner before starting this API version. It permits nonzero signed quantities in
both current transactions and immutable history: positive means the business buys,
negative means it sells. Existing values and snapshots are preserved; no new
runtime grants are needed. The generated total is the rounded product of quantity
and rate; direction comes only from quantity.
Rollback to positive-only constraints requires resolving any negative current or
historical quantities explicitly; do not delete or rewrite immutable history.

After migration 008, apply `009_signed_transaction_rate.sql` as the migration owner
before starting this API version. Rate accepts positive, negative and zero values
in current transactions and immutable history; existing values are preserved and
no new grants are required. Returning to nonnegative-only rates requires explicit
resolution of negative current or historical rates; never rewrite immutable history.

Migration 007 rollback: revert/stop its callers before removing the table. Export
stored checks if needed; dropping the table loses those observations only.

After migration 009, apply `010_development_signup.sql` as the migration owner.
It reserves temporary signup identities on login attempts without creating staff
or business records. Existing runtime grants remain unchanged. Rollback requires
stopping/reverting this API before removing its three signup columns; preserve
users and businesses already created by approved development signups.

Migration 006 rollback needs a database backup and a deliberate session transition,
not only a Git revert. Stop/revert its callers, revoke the newly linked app sessions,
then remove the added token/attempt tables, triggers, indexes and session/account
columns in dependency order. Preserve users, business history and WhatsApp account
IDs; never drop the application or WhatsApp session schemas as a rollback shortcut.

After migration 013, apply `014_shareholder_form_type.sql` as the migration owner
before starting this API version. It adds `SHAREHOLDER` (Shareholder), separately
from `SHARES` (Shares), to the existing catalogue; no new runtime grants are needed.
Shareholder supports `none`, `subject_1` and `subject_2` categories and requires a
null/omitted `ce_pe_value`. Amounts still use quantity times rate. Retain this
catalogue row if any current transactions or historical versions reference it.

The runtime grants are in `database/api_grants.sql`, reused by the local setup,
Supabase setup and API integration fixture. Set its psql `api_role` and
`database_name` variables when applying it elsewhere. The narrowly scoped identity-column UPDATE
grants let PostgreSQL's transaction guard take `FOR SHARE` row locks. The runtime
role does not own tables or have DDL/TRUNCATE permissions.

The existing WhatsApp viewer can use the root `.env` without copying credentials:

```powershell
./scripts/Start-WhatsAppViewer.ps1
# Explicit selection when multiple sessions exist:
./scripts/Start-WhatsAppViewer.ps1 -Session 'YOUR-SAVED-DEVICE-JID'
```

This still displays text in the terminal. Live pairing requires scanning the QR
code yourself; the old SQLite login and existing viewer configuration are preserved.

## Venweb Play API

### Studio 1.0.0 private distribution

Give staff who use a phone number and password the signed **Venweb Play**
APK (`com.venweb.studio.mobile.play`). **Venweb Direct**
(`com.venweb.studio.mobile.direct`) uses WhatsApp verification, recovery
or a device token. Both editions read the same business data. Each has
its own sessions. Keep the APKs private and use the same signer for future
updates to each package. The legacy pilot updater targets a different app.

Provision the staff account and active business membership first. In Play,
**Forgot password?** directs the user to their administrator. Verify the
requester's identity and deliver the replacement password privately. The
operator command below requires an existing account and does not grant access
to a business.

Create or reset an individual Play password for an existing staff user. Run the
backend binary with a trusted database owner connection and
`-set-play-password +91…`, passing a password of 12–72 UTF-8 bytes on stdin.
Use a masked prompt or your operator secret store. The command revokes that user's
Play sessions and leaves private sessions and business memberships intact.

The Play API issues rotating credentials through `POST /api/auth/password`,
accepting `phone_number`, `password` and `device_name`. Trade saves with
`share_receipt: true` return an optional `whatsapp_draft` from the saved
revision. The Play API excludes linked-device, profile, private APK update and
confirmation routes and rejects transaction requests that specify a WhatsApp
sender. When retrieving a save after a later edit, the draft is null.

The [production routers](../deploy/edge-router/README.md) expose separate
HTTPS origins. In combined mode the upstream paths are `/api` for Direct
and `/play/api` for Play. Keep password login disabled on the Direct handler.
For a standalone Play process use `VENWEB_EDITION=play` and the core
`DATABASE_URL`. Studio needs migrations through `031_studio_identities.sql`.
Keep linked-device processing, private updates and scheduled imports off
standalone Play instances. A shared worker can deliver directory invalidations.

Verify both public health routes and both backup health routes before
distribution. Check for HTTP 200, status `ok` and the Studio identity,
contact alias and contact usage headers set to `1`. Health checks do not
exercise an individual account.

## Authentication and permissions

Passwordless login approves WhatsApp phone-number linking for a provisioned staff
user. With `APP_ENV=development`, the same start/status/exchange endpoints also
sign up an unknown number after WhatsApp approval, with the same request/response
bodies. Approval creates one user, one isolated INR development business and an
admin membership atomically with the verified WhatsApp binding. The initial user
name is their phone; the business name is `Development business PHONE`. No app
password is created. Abandoned, expired or wrong-number attempts create neither
staff nor businesses. Existing users retain their identities and memberships;
disabled users/memberships and archived businesses cannot bypass restrictions
through signup. Production/absent `APP_ENV` keeps
provisioned-staff login only. See [the onboarding TODO](../docs/TODO.md).

The first device obtains a linked access/refresh session; further devices
redeem a one-use token displayed on a signed-in device. There is only one active
WhatsApp link per user/number, enforced by database indexes and worker locks.
Send `Authorization: Bearer TOKEN`; PostgreSQL stores hashes of credentials.
Access lasts 15 minutes; rotating renewal lasts 30 days from successful renewal.
Logout deletes that device's session; process restarts preserve eligible sessions.
Linked-device revocation invalidates all the user's POS sessions and cancels old
pending receipts without deleting users or history. Temporary disconnects retain
login. Every business request still checks active membership and business state.

The old `POST /api/login` phone/password route is available only when
`ALLOW_PASSWORD_LOGIN=true` is explicitly enabled for local bootstrap/migration.
Its sessions last 12 hours and cannot issue device login tokens. Turn the flag off
for WhatsApp-only authentication; it defaults to false.

| Operation | Admin | Cashier |
|---|---|---|
| View/create customers | Yes | Yes |
| Upload/lookup shared contact names | Yes | Yes |
| Withdraw a mobile contact name | Own contribution | Own contribution |
| Register/view WhatsApp accounts in their business | Yes | Yes |
| Pair/connect an account or read its pairing code | Registering user only | Registering user only |
| View IPOs and form types | Yes | Yes |
| Create IPOs in the shared catalogue | Yes | No |
| View/create staff in their business | Yes | No |
| View/create transactions and view history | Yes | Yes |
| Edit or cancel confirmed transactions | Original creator only | Original creator only |

An operator can grant platform-wide read access to an existing user through
[migration 027](../database/027_platform_business_viewers.sql). In `/api/me`, every
active business without a direct active membership appears with the `viewer` role.
A direct membership keeps its assigned role. Viewer access covers business
records, including customers, staff, contact directories, transactions, IPO
reports and WhatsApp account summaries. Pairing codes, device operations,
transaction changes and all other business writes require existing permissions.
Grant or revoke access by inserting or deleting the user's UUID in
`ipo_pos.platform_business_viewers` over the operator database connection. The
runtime role needs `SELECT` on `ipo_pos.business_access` and has no privileges on
the grants table. Apply the migration and view grant before deploying the API.

There is no separate signup endpoint or client-supplied actor identity. Login attempts are
limited to 10 per minute per source IP, with bounded process memory. The server
does not trust forwarded-IP headers. Multi-instance deployment will need shared
rate limits. Self-service password reset, membership management/disable endpoints, MFA and
production onboarding are subsequent work.

## API contract

All business routes use `/api/businesses/{business_id}`. Get authorized business
IDs from `/api/me`. Supplying another business ID never confers access.

| Method | Path | Purpose |
|---|---|---|
| GET | `/health` | Database readiness via a read-only `SELECT 1` |
| POST | `/api/login`, `/api/logout` | Opt-in legacy password login / current-device logout |
| POST | `/api/auth/whatsapp/start`, `/api/auth/whatsapp/status`, `/api/auth/whatsapp/exchange` | Start, inspect and consume a private first-device proof |
| POST | `/api/auth/whatsapp/verify-code` | Verify a six-digit code for the original recovery attempt |
| POST | `/api/auth/device-tokens`, `/api/auth/device-tokens/exchange` | Generate on a signed-in device / redeem once on another device |
| POST | `/api/auth/refresh` | Rotate access/refresh credentials |
| GET, DELETE | `/api/sessions`, `/api/sessions/{id}` | List own sessions / revoke one own session |
| POST | `/api/logout-all` | Revoke all this user's POS sessions |
| GET | `/api/me` | User and active businesses |
| PUT | `/api/push-devices/{installationID}` | Register/replace an installation's FCM token for the authenticated POS session |
| GET, POST | `/staff` | List/create staff |
| GET, POST | `/customers` | List/create customers, including referrals |
| GET, POST | `/ipos` | List IPOs through their listing day/create shared catalogue entries |
| GET | `/ipos/import-status` | Source coverage, refresh runs and freshness |
| GET, PUT | `/ipos/{ipoID}/analytics-assumptions` | Business GMP, expected application counts and Subject 2 factor; admin writes, member reads |
| GET | `/ipos/{ipoID}/analytics-assumptions/history` | Immutable business/IPO revisions, paginated with before_version |
| GET | `/dashboard/ipos/{ipoID}` | Revision-checked live book totals; optional include=categories; configured application forecasts, direct shares and premium-only CE/PE costs |
| GET | `/studio` | IST turnover and counts, recent customers and dashboard or traded IPOs. Send the previous stamp as `since` to skip unchanged rows. |
| GET | `/studio/history` | Confirmed trades with customer names for one required `stamp`. Supports `limit`, `cursor`, `side=buy\|sell`, `today=1`, `ipo`, `form`, `subject` and literal `search`. |
| GET | `/dashboard/ipos` | Retained business books, including archived/all-cancelled books; limit 1–100, next_after_id/after_id |
| GET | `/form-types` | Supported form catalogue |
| GET, POST | `/whatsapp-accounts` | List/register business-owned WhatsApp accounts |
| GET | `/whatsapp-accounts/{id}` | Read one business-owned account |
| POST | `/whatsapp-accounts/{id}/pair` | Start QR or phone-code pairing (registering user) |
| POST | `/whatsapp-accounts/{id}/connect` | Reconnect the mapped saved session (registering user) |
| POST | `/whatsapp-accounts/{id}/check-number` | Check one number through the registering user's connected account |
| POST | `/whatsapp-accounts/{id}/contact-profile` | Read one contact's available WhatsApp profile through the registering user's connected account |
| GET | `/whatsapp-accounts/{id}/connection` | Connection state and current code (registering user) |
| GET | `/whatsapp-accounts/{id}/qr` | Current QR as an uncached PNG (registering user) |
| POST | `/whatsapp-accounts/{id}/disconnect` | Owner-only local revocation and best-effort remote unlink |
| GET, POST | `/transactions` | List/create transactions |
| GET, PUT | `/transactions/{id}` | Read or fully replace editable transaction fields |
| POST | `/transactions/{id}/cancel` | Preserve the transaction with cancelled status |
| GET | `/transactions/{id}/history` | Complete snapshots, newest first |

Amounts, rates, quantities, CE/PE values and IPO prices are **JSON strings**.
Inputs allow up to 12 integer digits and six fractional digits. Quantity must be
nonzero: positive means Buy and negative means Sell from the business's perspective.
Rate may be positive, negative or zero. Totals are calculated only in PostgreSQL as
`round(rate * quantity, 2)`. Either direction can have a positive, negative or zero
total; always derive direction from quantity, not rate or total. Category and CE/PE value
never multiply the amount.
`ce_pe_value` is mandatory for CE/PE and must be null/omitted for other form types.
`category` defaults to `none`; alternatives are `subject_1` and `subject_2`.
Timestamps use RFC3339, and IPO dates use YYYY-MM-DD.

Creation requires an `Idempotency-Key` header (1–200 bytes, unique within the
business). The first request returns 201; identical retries by its creator return
200 and `Idempotency-Replayed: true`, with the current transaction. Different
payloads/actors using that key return 409. The original normalized request hash
is retained even after edits. A legitimate second order must use a new key.

Edits and cancellations require `expected_version`. If `change_reason` is
omitted or blank, the audit history records `Manual edit` or `Manual deletion`.
A successful write advances the version and produces its snapshot atomically.
A stale version returns 409; a record outside the selected business returns 404.
Only the recorded creator can edit or cancel a confirmed transaction. Other staff,
including admins, receive 403 for either request within the same business.
Retries cannot create extra versions. Cancellation preserves amount and history;
use `status=confirmed` when listing current active transactions.

Lists use `limit` (default 50, maximum 100), return `items` and `next_cursor`, and
accept that cursor for the next page. Transactions additionally accept `ipo_id`,
`customer_id`, `status`, `from` (inclusive), and `to` (exclusive). Preserve filters
when following cursors. History uses `before_version` / `next_before_version`
instead of a timestamp cursor. All lists are bounded; transaction/customer/IPO
pagination uses indexed keys rather than offsets.

Requests reject unknown JSON fields, multiple JSON values and bodies over 64 KiB.
Errors use `{"error":{"code":"...","message":"..."}}`. Database errors do
not disclose SQL, connection credentials or customer data.

## Live-position detail

`GET /api/businesses/{businessID}/dashboard/ipos/{ipoID}` is read-only for admins
and cashiers. It resolves any catalogue IPO, including archived issues. Before
trades are saved, or when all trades are cancelled, it returns `empty:true` and
the current business's saved demand forecast. An unknown IPO returns 404.
The response identifies the business/IPO, calculation version/time, IST date,
currency, selected assumption/basis versions, assumption recording time and source freshness.

Add `include=categories` for form-type/subject buckets containing separate Buy/Sell
quantities, recorded amounts and weighted average rates. Sell quantities are
positive magnitudes; Sell amounts preserve the agreed rate's sign. Averages use
saved rounded amounts divided by their own side's quantity. Quantity units remain
separate: applications, direct shares and CE/PE contracts are never added together.
Current active rows are aggregated in one database snapshot using the existing
business/IPO index, with O(N) source-row work and O(C) state for fixed buckets;
the report does not stop at a transaction-list page or sum historical versions.

Direct `SHARES` contribute signed confirmed shares and their saved premium amount,
regardless of subject flag. With saved business GMP, the estimate is
`net_shares * gmp - net_premium_cost`. Break-even is cost divided by nonzero net
shares. Flat books retain their cost/credit and estimated result, with a null
break-even and `zero_net_shares` reason. Money is returned as decimal strings to
two places; shares and rates to six. Negative GMP, quantities and rates are retained.

The backend derives planning capacity from the matched catalogue snapshot by dividing
the published category quota by the minimum allotment size. Mainboard capacity rounds
down. Mainboard subscription quotas prefer NSE+BSE coverage and fall back to
NSE-only coverage for categories without a combined observation. Separate published
reservation share counts take precedence over subscription quotas.
SME capacity rounds to the nearest whole application, with halves rounded up.
Mainboard Retail uses one lot, and supported Mainboard SHNI and BHNI pools use the
minimum NII allotment size with separately published quotas. For SME issues under
the rules effective 1 July 2025, Individual uses two lots and the existing `RETAIL`
forecast key. SME SHNI and BHNI use three lots per minimum allotment and their own
published quotas, following [SEBI Schedule XIV Part A2](https://egazette.gov.in/WriteReadData/2025/261516.pdf#page=108).
The assumptions endpoint exposes those same estimates as `estimated_application_capacity`.
It also exposes `issue_size_shares` when known, so the app can show each SME reservation
as a percentage of the full issue while preserving the published snapshot.
For catalogue-backed Retail and HNI pools, the editor supplies the published quota
and bid limits in `allotment_pool_terms`. Business admins keep the expected form
count and can add closing demand in shares and planned lots through `bid_forecasts`.
For example, `{"RETAIL":{"expected_bid_shares":"15000","bid_lots":"5"}}`.
Apply [migration 026](../database/026_bid_forecasts.sql) before deploying this backend.
Omitting the object preserves the saved inputs. An empty object clears them.
With only expected forms saved, the report estimates demand using the category's
minimum eligible bid. Mainboard Retail uses one lot. Retail 199 uses the maximum
Retail bid; its estimate assumes the other forms in the same pool bid one lot
each, unless a saved Retail 199 calculation basis takes precedence. SME Individual
demand follows from its fixed two-lot bid. The assumptions response also includes
`retail_199_bid` with the issue's maximum Retail bid and rupee amount.

The report estimates a lottery if the quota falls short of all minimum allotments.
It fills the entire bid if estimated total demand fits. Otherwise it allots the
minimum first and distributes surplus against bids above that minimum, rounding
additional SME NII shares down to whole trading lots. With missing extra demand it
can show the expected minimum for a saved custom bid and mark the extra shares as
unknown. Estimates include `shares_if_allotted`; where larger bids may reduce the
standard estimate, they also show `minimum_allotment_shares` for a successful form.
If both eligible NII pools have demand estimates, the model can move unused shares
between them up to the other pool's shortfall. A forecast is available per form before
trades are saved. Signed position quantities multiply that per-form estimate.

Subject 1 cost retains the saved trade amounts. Subject 2 expected cost multiplies
unrounded trade amounts by the chance of getting any allotment, which reaches 100%
when the forecast quota covers every minimum. Existing manual calculation settings
remain available for categories outside the catalogue model.

For new shareholder forecasts, the published reservation supplies the share quota
before bidding opens, including on filing-based IPOs with imported reservations.
Business admins enter expected total shares bid at close
and planned shares per form in `shareholder_forecast`. The estimate per form
is the bid size multiplied by the quota divided by expected total shares bid,
capped at the full bid. It is available without subscription data or trades.
For bids in whole lots with known terms, calculation version 5 uses the smaller
of one and expected shares divided by lot size as the probability of success.
Shares on success equal the larger of one lot and the expected shares per form.
Only Subject 2 cost weights the unrounded amount by that probability. Missing
lot sizes and non-lot legacy forecasts retain their previous treatment.
An empty object clears the forecast. Omission preserves it.

Studio adds `?studio=1` to the assumptions PUT. Supply `shareholder_lots` with
`shareholder_forecast` when changing the forecast. An empty object with a lot
count saves the choice without demand. An empty object alone resets both.
Omitting both preserves them. The insert checks the current lot size, share
count, quota and bid limit. Lots remain editable after trades. New forecasts
use the current lot size and the saved count. Invalidated limits or demand below
the bid suppress guidance until corrected. Rows predating migration 030 keep
their original share counts. Use `shareholder_max_lots` in IPO metadata for published limits. For Mainboard issues without an explicit limit,
the fallback uses the catalogue's ₹2,00,000 planning ceiling at the upper price.
Confirm issue-specific terms before using this default. No limit is inferred for
SME issues or missing prices.

Studio accepts up to two fractional digits for new GMP and margin percentages
(four for the stored factor) and preserves unedited legacy precision. The
response retains the saved version fields. When available, `home` and
`position` describe a single post-commit snapshot, including an empty
`categories` list on an IPO without trades. If either is absent, refresh
normally. A successful write must not be replayed. The report's optional
`source_details` uses the matching catalogue snapshot, independent of forecast
inputs. A missing observation is unknown. A successful `/health` includes
`X-Venweb-Studio-Inputs: 1` when this API supports separate lot choices.

The `on_dashboard` flag on each Studio IPO includes active announcements through
the end of the calendar day after listing in India. An exact listing date in the
timeline can supply a missing listing date. Without either date the catalogue's
existing selection window applies. Archived, postponed and withdrawn IPOs stay
off Home. Traded IPOs remain in the response for search and history regardless
of this flag. Turnover includes all confirmed trades for the day. A successful
`/health` advertises this behaviour with `X-Venweb-Studio-Window: 1`.

Apply `database/031_studio_identities.sql` once and refresh `database/api_grants.sql`
before starting either edition. The API needs SELECT on `ipo_pos.studio_identities`.
Each Studio IPO has a permanent `identity_slot` from 0 to 511. Its low six bits
pick the Hybrid drawing and the next three pick the accent. New IPOs prefer
unused drawings, then unused pairs among active listings. With all 512 in use
the first choice is reused. A later change to listing dates or status never
reassigns the icon, even if two listings become active together again.
Both health routes advertise this response format with `X-Venweb-Studio-Identities: 1`.

The Studio stamp covers the business revision, directory revision and IST date.
Read history in descending order of occurrence time and ID. Only the first page
includes a count. On HTTP 409, refresh the home snapshot and restart pagination.
Use the numeric `revision` from the same snapshot for live IPO reports.

Studio appends `?studio=1` to create, edit and cancel requests. Quantity, rate and
option value allow up to two fractional digits. Edits preserve the conversation
link. A successful response includes the committed `transaction` and, when
available, `home` and the first 50 rows of `history` from one post-commit snapshot.
If the snapshot is absent, refresh the dashboard without resubmitting the trade.
`GET /customers?q=...` searches active customers by name or phone.

Legacy Shareholder `bid_amount_crore` mode uses shares bid per application and matching
reserved/expected bid amounts in crore, not application counts. The result is a
proportionate share estimate; never probability-discount an already supplied
allotment result again. Legacy allotted applications remain unavailable until a
confirmed share multiplier is captured. Missing/not-offered Shareholder source
data remains visible alongside any relevant exposure.

CE/PE quantities describe underlying shares for their entered premium agreements.
Their signed saved amounts contribute to cost, but they add no ordinary shares.
Their numeric display labels do not change costing. CE/PE quote guidance is deferred.
Other costs/credits, such as an application-data charge, use the attributed
`additional_cost` assumption. This is a forecast cost input, not a payment ledger.

Each nullable valuation has a field-specific reason. `known_net_shares` and
`known_net_premium_cost` are explicitly partial subtotals; `net_recorded_amount`
is the ledger face amount, not expected cost or a payment balance. Complete IPO
valuation fields stay null if any contribution is unresolved. Missing GMP leaves
known quantities/costs readable and profit/loss unavailable. A complete GMP-based
estimate is labelled `profit_loss_basis:"forecast"`, never realised or final listing profit.

`net_pending_shares` adds expected allotment shares and net direct shares. When
expected allotment is incomplete, the API returns the known expected subtotal
and direct shares separately. Calculation version 3 publishes six-place bucket
shares and two-place costs, then
sums those published measures. Whole-share screen rounding does not alter the
denominator used for costing. Subject 1 suggestions are whole-rupee
`shares per application * GMP * ratio`; Subject 2 suggestions instead multiply
by the configured pricing factor. Factor changes never rewrite agreed rates,
amounts or share estimates.

An optional `date=YYYY-MM-DD` accepts today in Asia/Kolkata. Past dates return 404
`close_unavailable`; invalid/future dates and unsupported filters/includes return
400. An optional `revision` must match the report's business-data snapshot, otherwise
409 `business_data_changed` prevents accepting a mixed revision. Existing FCM
notifications still carry revisions only; no financial report is put in a push.
Android catches up its encrypted input cache, then refetches the open authenticated
report. Scope changes, newer invalidations and closed dialogs reject late results;
failure retains the old calculation time with an explicit stale message. Reports
are held in memory, not persisted as another financial ledger. Activity, historical
closes, manual reconciliation and final listing results remain pending.

## Private Android pilot updates

Configure `ANDROID_UPDATE_BUSINESS_ID` with the pilot business UUID and
`ANDROID_UPDATE_DIR` with the absolute path to a directory readable by the API
service. Keep it outside any public static file root. With both settings unset
or with no `latest.json`, staff receive no update. The authenticated
`GET /api/businesses/{businessID}/android-update` route checks active membership;
only the configured business receives release information or APK bytes.

Build and sign the Android `pilot` variant, increasing its `versionCode` for
every release. From the repository root, prepare it with
[`scripts/Publish-AndroidUpdate.ps1`](../scripts/Publish-AndroidUpdate.ps1):

```powershell
./scripts/Publish-AndroidUpdate.ps1 -Apk $signedApk -ReleaseDirectory $stagingDirectory -SigningCertificateSha256 $releaseCertificate -AndroidBuildTools $buildTools
```

The staging directory must exist. The certificate fingerprint is the SHA-256 of
the release signer reported by `apksigner verify --print-certs`. The publisher
checks the signer and package ID before creating the hash-named APK and
`latest.json`. Verify that the new code exceeds the currently hosted code.

On the active Azure host, use an operator-owned directory such as
`/opt/venweb/android-updates` with read access for the `venweb` service user.
Copy the generated APK into that directory first, then copy the new JSON to a
temporary name in the same directory and rename it to `latest.json`. The rename
releases the build without a service restart. Keep the signing key out of the
host and repository. Remove `latest.json` to pause availability. Devices that
already installed a release need a corrected APK with a higher version code.
If switching the app to Render, stage the same release in a directory available
to that deployment and set the two environment values there. Render Free's
filesystem is ephemeral, so its release files need to be included in redeploys.

## Dashboard assumption inputs

Apply migration 015 once as the migration owner, then reapply `api_grants.sql`.
Apply migration 018 before the calculation-version-2 backend. Existing revisions
keep an empty calculation basis and zero additional cost. Optional
`calculation_basis` maps RETAIL, RETAIL_199, SHNI, BHNI or SHAREHOLDER to exactly
`shares_per_application`, `capacity` and `unit` string fields. Shares must be
positive with at most six decimal places; capacity is a positive integer of up
to 24 digits. Units are `applications`, or `bid_amount_crore` for Shareholder.
The legacy `expected_applications` fields hold the corresponding expected total
in that explicit unit. `additional_cost` is a signed amount with at most two
decimal places. Admins configure these planning inputs with the existing revision
and reason; cashiers read them. An older client omitting these two fields preserves
their latest values. An explicit empty basis clears configured models. A new
assumption revision automatically follows the existing FCM/sync path; no new
Firebase dependency or sender is required.
Existing installations are not migrated by startup or by the importer. New tables
are `ipo_dashboard_assumption_versions` and `ipo_dashboard_basis_versions`.

GET `/ipos/{ipoID}/analytics-assumptions` resolves retained IPOs, including those
outside the current picker. Before the first write it returns version 0, null GMP
and counts, factor `"0.8"` and no actor/time. It does not create a row. It also
returns `source_basis` and `catalogue_last_seen_at`; basis recorded time is when
facts were saved, not evidence of a fresh fetch on each read.

An admin PUT replaces the complete settings revision:

```json
{
  "expected_version": 0,
  "gmp": "240",
  "subject2_pricing_factor": "0.8",
  "expected_applications": {
    "RETAIL": "800000",
    "SHNI": null,
    "BHNI": null,
    "SHAREHOLDER": null
  },
  "change_reason": "Initial business forecast"
}
```

GMP is a nullable signed decimal string with at most 12 integer and six fractional
digits. Factor is required, between 0 and 1 inclusive, with up to six fractional
digits. Counts are nullable positive integer strings of at most 24 digits. Use
null for unknown, not zero. Retail 199 shares the Retail forecast. Missing/null
category counts in this full replacement become unknown; omitted GMP also clears
it. The applications object, factor, version and reason are required. Returned
financial/count values remain strings. PUT returns the saved revision; GET adds
current source context. A stale expected version returns 409 `version_conflict`.
Unknown/forged fields are rejected; API and database require an active admin actor.
Cashiers read but receive 403 on PUT.

GET `/ipos/{ipoID}/analytics-assumptions/history?limit=50&before_version=3`
returns `items` and `next_before_version`; omit before_version for the first page.
Default limit is 50, maximum 100; the generic date/ID cursor is not used here.
Successful writes append one immutable revision with a server timestamp. Different
businesses' settings for the same IPO remain independent.

Source snapshots contain whitelisted IPO terms, reservations and subscriptions,
not business GMP, transaction rates or arbitrary metadata. New IPOs get an initial
basis; successful import saves capture changed facts atomically. Unchanged facts
do not add versions. Migration-time baselines are not historical backfills. The
API role cannot write/delete source history or execute the capture function; the
trusted importer owns subsequent capture. Settings requests make no source HTTP
request and queue no customer message.

`source_basis.shareholder_availability` is `available` for a positive published
Shareholder reservation, `not_offered` for an explicitly zero reservation, otherwise
`unknown`. Missing rows/failed feeds never imply absence. A non-null Shareholder
forecast is rejected for confirmed `not_offered`; prior history is retained. This
increment does not yet restrict transaction form choices per IPO or calculate
allotment odds/rate suggestions.

## Verification

```powershell
# From backend: unit checks and static analysis.
go test ./...
go vet ./...
# From repository root: full API/schema/session checks in a disposable database.
./database/Test-Schema.ps1 -WithApiTests -WithSessionTests -GoExecutable 'C:/Users/Admin/AppData/Local/Programs/Go1.27.1/go/bin/go.exe'
```

The integration tests run with a restricted runtime role and synthetic data in a
temporary cluster. They cover authentication, logout/expiry/restart persistence,
admin/cashier permissions, business isolation, referrals, decimal and CE/PE
validation, concurrent creation retries, mismatched idempotency requests,
optimistic edits, cancellation, pagination/filtering and immutable history.
They never modify your regular database or real WhatsApp accounts.

## WhatsApp account registration

Create an account with `POST /whatsapp-accounts` and `{"label":"Cashier phone"}`.
The API assigns a stable UUID, the authorized business and the signed-in user as
`linked_by_user_id`. Both admins and cashiers can register their own accounts and
view their business's accounts. Another business's account ID returns 404 when
queried through an authorized business route. Lists use bounded cursor pagination.

Registration prepares the ownership record for pairing. It returns
`pairing_state: "unpaired"` and a null phone number. The label is trimmed and must
contain 1–256 bytes. Each successful POST creates a new account; retain its returned
ID and use GET to inspect it. There is no registration replay key in this increment.
Caller-supplied business/user IDs, phone numbers, device JIDs and lifecycle fields
are rejected. The runtime role can insert only the three ownership/label columns;
it cannot supply or update session bindings. Account metadata responses omit the protocol device JID.

`paired` means a binding is persisted; it does not mean WhatsApp is online.
`unlinked` means the record has an unlink timestamp. The trusted pairing worker
establishes verified bindings and clears revoked/missing sessions. The terminal
viewer remains separate and does not attach its saved sessions to these records.

To revert this increment, revert its Git commit and remove only the additive index
and registration grant as the database owner. Existing account records can remain:

```sql
BEGIN;
REVOKE INSERT (business_id, label, linked_by_user_id) ON ipo_pos.whatsapp_accounts FROM ipo_platform_api;
DROP INDEX ipo_pos.whatsapp_accounts_created_idx;
COMMIT;
```

Integration tests also cover account ownership, admin/cashier registration,
cross-business denial, forged binding rejection, restricted column grants,
pagination and stable account identity across simulated pairing/unlinking.

## WhatsApp number registration checks

Use `POST /api/businesses/{businessID}/whatsapp-accounts/{id}/check-number` with
the registering user's bearer token and `{"phone_number":"+919876543210"}`.
The account must be paired and connected. Another staff member, including an admin,
cannot use this account for checks; other businesses cannot access it.

A successful response includes `phone_number`, `registered` and an ISO timestamp
in `checked_at`, for example
`{"phone_number":"+919876543210","registered":true,"checked_at":"2026-10-11T12:00:00Z"}`.
`registered:false` means WhatsApp reports the number as unregistered. This is a
registration check, not proof that the caller owns the queried number. Results can
change. Each successful check saves its result in `ipo_pos.whatsapp_number_checks`,
one row per business and phone number, with the checking account ID and timestamp.
Repeated checks replace that row; upstream failures preserve the previous result.
An unchecked number has no row, so unknown is never treated as false. No message is sent.

The existing `GET /api/businesses/{businessID}/contacts?phone_number=%2B919876543210`
returns `whatsapp_registered` (`true`, `false`, or `null` when unchecked) and
`whatsapp_checked_at` without performing another WhatsApp query. Status is shared
within the business and independent of names, customer IDs and contact suppliers.
Deleting a supplied name does not delete a successful number check. The POST always
queries WhatsApp again; stored results are not used to bypass a fresh lookup.

Numbers use the existing international-format validation (`+`, nonzero country-code
start, 7–15 digits); unknown JSON fields are rejected. Invalid input returns 400,
an unpaired/disconnected account returns 409, unavailable WhatsApp configuration or
a failed result write returns 503, an upstream error or incomplete response returns 502, and a timeout
returns 504. Error responses never contain `registered:false`; registration is
unknown when the lookup fails. Lookup errors do not expose upstream details.

Checks run serially inside the existing account worker, with an eight-second budget
including time waiting for that worker. Request cancellation and service shutdown
cancel the lookup. Use this endpoint for individual checks; bulk contact scanning
and a dedicated lookup rate limiter are not implemented. Apply migration 007 and
its SELECT grant before starting this version of the API.

## WhatsApp contact profiles

POST `/api/businesses/{businessID}/whatsapp-accounts/{id}/contact-profile` with
the account owner's bearer token and `{"phone_number":"+919876543210"}`.
The account must be paired and connected. The same owner-only and active-business
checks as number lookup apply, including to admins. Numbers use the existing
international-format validation; unknown JSON fields are rejected.

```json
{
  "phone_number": "+919876543210",
  "name": "Contact's WhatsApp name",
  "about": "Available",
  "picture_url": "https://example.com/photo.jpg",
  "picture_state": "available",
  "profile_revision": "42"
}
```

`name` comes from this account's synced WhatsApp push name (phone or privacy LID),
falling back to a synced business name; it is `null` when unavailable. It may be
stale and is not the caller's uploaded address-book alias or identity verification.
`about` is the available WhatsApp About text, or `null` when empty/hidden/unavailable;
the library cannot distinguish those cases. Photo privacy is respected:
`picture_state` is `available`, `hidden`, or `not_set`, with a `null` URL in the
last two cases. A hidden photo still returns 200 with other available details.
Photo URLs can expire; fetch the profile again when needed. The frontend should
display returned text as text, not HTML, and use a placeholder for missing photos.

Invalid requests return 400; unpaired/disconnected accounts return 409; disabled
WhatsApp configuration returns 503; upstream/storage errors or incomplete responses
return 502; cancellation/deadline expiry returns 504. Failed requests return no
partial profile or upstream error details. Missing user info does not establish
whether the number is registered; use `/check-number` for registration checks.

Lookups run serially in the existing account worker with an eight-second budget,
including waiting; service shutdown cancels them. Responses are `no-store`.
No WhatsApp message is sent, business contact/customer records and registration
checks are not updated, and photos are not downloaded or archived on the server.
The library may update its existing synced business names/LID mappings.

Migration `011_contact_profile_push.sql` adds persistent photo revisions, session-bound
FCM registrations and an asynchronous notification outbox. Successful profile reads
now include `profile_revision`, a positive decimal integer encoded as a string.
Picture-change/removal events and observed hidden/unset transitions invalidate
registered devices. Failures never count as removal. Sending is disabled unless
`FCM_PROJECT_ID` and private server credentials are configured; Android registration
and cache handling are still required. See the complete
[Android/FCM handover](../docs/FCM_ANDROID_HANDOVER.md) for migration/grants, credential
setup, registration/event contracts, retries and remaining live checks.
Startup requires migration 011 even when sending is disabled. Bulk lookup, dedicated
rate limiting and a profile screen remain unimplemented; fetch selected contacts on demand.

## Authenticated pairing and reconnecting

New pairings advertise **venweb** in WhatsApp's Linked devices list. Restart or
deploy the updated backend before pairing. Existing links retain their previous
name until they are unlinked and paired again. Phone-code approval can still
show **Chrome (Windows)**, the browser/OS label required by WhatsApp's pairing protocol.

Set `WHATSAPP_DATABASE_URL` in the server environment/configuration, pointing to
the same PostgreSQL database as `DATABASE_URL`. The local `.env` already does this.
The worker initializes library tables under `whatsapp`; no application migration
or extra privileges for `ipo_platform_api` are required by this increment.
Without the worker URL, manual APIs continue to work and connection routes return 503.
The worker's local owner connection can update bindings; deployment should supply
a dedicated trusted role with WhatsApp schema and account binding permissions.

1. Register an account, then retain its returned UUID. All following routes require
   a bearer token for that same registering user, including when another staff member is an admin.
2. `POST /whatsapp-accounts/{id}/pair` with `{"method":"qr"}` starts QR pairing.
   Alternatively send `{"method":"phone","phone_number":"+YOUR_REAL_NUMBER"}`.
3. Poll `GET .../{id}/connection` every two seconds. `awaiting_qr` returns QR data
   in `code` and its `expires_at`; `GET .../{id}/qr` renders the current code as PNG.
   `awaiting_phone` returns the phone code. These responses use `Cache-Control: no-store`;
   never log, share or retain pairing codes in application storage.
4. Scan the PNG from WhatsApp's Linked devices screen, or choose Link with phone
   number and enter the phone code. Pairing must reach `connected` before it is complete.
   `finishing_pairing` covers WhatsApp's required reconnect after accepting the pairing.

For the local bootstrap admin, the helper performs authenticated polling and logs
out its temporary application session when finished. Register the account first
through `backend/requests.http`, then run:

```powershell
./scripts/Pair-WhatsApp.ps1 -AccountId 'YOUR-REGISTERED-UUID'
# Open the temporary PNG path printed by the helper; it refreshes as codes rotate.
# Or, when linking from the same phone:
./scripts/Pair-WhatsApp.ps1 -AccountId 'YOUR-REGISTERED-UUID' -Method phone -WhatsAppPhone '+YOUR_REAL_NUMBER'
```

The helper deletes its temporary QR file on exit. Other staff use their own tokens
through the documented API; the helper uses only the local bootstrap credentials.
`POST /pair` retries reuse the same active method/number; changing either during an
attempt returns 409. Starting a connection returns 202; inspect `/connection` for
asynchronous failures such as `busy`, `connection_failed`, `pairing_failed` or
`binding_failed`. A persisted account already paired returns 409 from `/pair`.

Saved mapped sessions reconnect on API startup. Owners can also `POST .../{id}/connect`;
retries reuse an existing connected client. Temporary interruptions reconnect through
whatsmeow. If the primary phone revokes the device, the worker clears the binding and
reports `needs_relink`; the application account ID and business records remain intact.
After a saved-account worker exits on a transient storage, connection or binding
error, it restores the same saved account with exponential backoff from one to
thirty seconds. Newly paired accounts use the same recovery after connecting.
Every retry reacquires the account/user locks and rechecks eligibility. Revoked
credentials, missing membership, rejected connections and incomplete pairing are
terminal; pending confirmations remain durable, and uncertain sends are never
automatically repeated. Closing the Android app does not cancel queued messages.
Missing saved credentials also require relinking. Use the same account UUID for a new
pairing. To explicitly unlink, revoke the device in WhatsApp's Linked devices screen.

Each active account holds a PostgreSQL advisory lock on a dedicated connection.
Another API process reports `busy` before loading its session keys. Workers discard
the lock connection on exit, and recheck account/membership/business eligibility and
database connectivity every two seconds, independently of immediate delivery
wake-ups. Failed checks stop the connection. Do not
run the standalone viewer using a session simultaneously managed by this API;
the viewer does not participate in application account locks.

This initial worker supports 32 active accounts per process and retains at most
64 connection states. Startup restores at most 32 eligible mappings. Increase
the worker/pool capacity before larger deployments. A crash after the library saves
new credentials but before their verified binding is written can leave an unclaimed
device: remove that stale device on the phone and pair again. Existing arbitrary
saved sessions are never adopted through caller-supplied JIDs. Passkey pairing
challenges are currently reported as pairing failures.

The isolated integration suite uses fake protocol clients plus real PostgreSQL to
check QR PNGs, owner-only secret access, retry reuse, phone codes, verified binding,
restart recovery, revoked/missing sessions, disabled membership and cross-process
account locks. It never pairs a real phone. The helper has an offline self-check:

```powershell
./scripts/Test-PairWhatsApp.ps1
```

Live phone-code pairing was verified locally on 2026-10-10. The registered account
retained its ID and verified phone binding after backend restarts, and startup
restored the connection without another pairing or connect request. The connected
response no longer exposed a pairing code. Live QR pairing and device revocation
have not been checked; those paths have isolated protocol tests.

Message ingestion, web/mobile UI, AI extraction/reconciliation and analytics remain
subsequent milestones. The worker can send requested POS confirmations; it does not
archive conversations yet.

## Shared business contact names

After the mobile app obtains contacts permission and the user chooses which contacts
to share with a business, POST `/api/businesses/{businessID}/contacts` with:

```json
{"contacts":[{"phone_number":"+919000001010","name":"Customer name on this phone"}]}
```

Send 1–100 distinct numbers per request in international format. The existing 64 KiB
JSON limit applies. The batch is atomic. Uploads update only the authenticated user's
name for a number; unchanged replays preserve its timestamp. Source (`mobile_contacts`),
supplier ID, receipt time and last name-change time are recorded on the server.
One user's upload cannot forge another supplier or overwrite their name.

GET the same route with `?phone_number=%2B919000001010` to resolve a number across
the business. It returns matching customer records, up to 100 name sources with
staff attribution, total counts, a personal `display_name`, and a suggested name.
`display_name` uses the requesting staff member's uploaded name first, otherwise
the latest colleague contribution (ties use supplier ID); it is `null` without
an uploaded name. It includes `name`, `source`, `supplied_by_user_id`,
`supplied_by_name` and `is_own`. A single active customer's
chosen name takes precedence; otherwise the latest contributed name is suggested
with its source. Multiple customers sharing a number remain distinct; names are
not identity verification and no customer is automatically created or merged.
New customer records record their name's author; older records have an unknown author.

DELETE the same route with that number withdraws only the caller's contribution.
An empty lookup returns no suggestion. Reads and writes require active business
membership; another business's contacts are inaccessible. The server cannot verify
that a phone permission prompt was accepted: the mobile app must obtain consent and
handle permission withdrawal. This API stores the current name per staff/number,
not a history of all previous spellings. Removing migration 004 requires backing up
and dropping `contact_names` and the new customer attribution column after reverting
its callers; reverting Git alone does not remove database records.

For a contact dropdown, GET `/api/businesses/{businessID}/contacts?q=Mehul&limit=20`
without `phone_number`. This lists uploaded business contacts, one item per number,
using the same personal-name preference as `display_name`. Each item has
`phone_number` plus those five display-name fields. Search is a case-insensitive
literal substring of the displayed name or number; another colleague's hidden alias
does not match when your own name is displayed. `%` and `_` are literal characters.
`q` is trimmed, accepts at most 256 UTF-8 bytes, and may be empty to browse the directory.
Limits are 1–100 (default 50). Results are ordered by number, with `items: []` for no
matches and `next_after_phone: null` on the last page. For another page, URL-encode
`next_after_phone` as `after_phone`, retaining the same query/limit. Reset pagination
when the query or business changes. This route uses `after_phone`, not the UUID
`cursor` used by other lists. Customer-only records are available through `/customers`,
not this uploaded-contact directory; resolve a selected number to choose its customer.

The Android UI remains to be built. Debounce text edits by about 250 ms, cancel
the previous request, and apply only the latest request's response, checking its
request ID, business/session and current input. Fetch the first page with `limit=20` for each edit; do not poll
every second while idle. Editing the text invalidates any previous selected number.
Saved uploads/withdrawals are visible on the next request; there is no server push.
Substring search scans the business directory; production-sized load testing and
search indexes remain future work if measured latency requires them.

## Mobile POS confirmations

Apply [migration 020](../database/020_confirmation_wakeups.sql) before this backend.
It adds commit-time worker notifications and publishes confirmation status changes
through the existing business-data FCM outbox. No new runtime grants are needed.
`WHATSAPP_DATABASE_URL` must use a direct or session-pooled PostgreSQL connection
for `LISTEN`; transaction pooling cannot retain the subscription. One dedicated
listener connection is used in addition to the existing SQL pools.

When a counterparty or sender is selected, Android makes a best-effort POST to
`/api/businesses/{businessID}/whatsapp-accounts/{id}/prepare-recipient` with
`{"phone_number":"+919876543210"}`. This owner-only, connected-account endpoint
warms the existing recipient LID and recipient/sender device caches and returns
204. It sends no message and creates no customer/transaction. Preparation has an
eight-second budget including worker admission; invalid input returns 400,
unpaired/disconnected accounts 409, upstream/storage failure 502 and timeout 504.
Normal sending still validates and prepares anything missing; preparation is not
a delivery or registration guarantee.

Use the existing login and `Authorization: Bearer TOKEN` for each request; obtain
business IDs from `/api/me`. The server determines the actor and checks active user,
business and role. The mobile app must store tokens in protected platform storage,
honour expiry/logout and use HTTPS in deployment. Do not embed bootstrap credentials
or a shared master token in the app. The local HTTP listener is for development.

To request a WhatsApp receipt, add `whatsapp_account_id` to the existing transaction
POST body and send the same `Idempotency-Key` on every retry of that transaction. The account
must be paired, active, in the business and registered by the requesting user. A
missing customer phone or an unavailable/unauthorised sender rejects the creation
atomically. Omitting the new field preserves existing manual-entry behaviour.

The transaction, initial immutable version, retry fingerprint and confirmation intent are
saved in one transaction. The backend uses the saved IPO name in uppercase
and applies one of three formats.

| Trade | Example message |
| --- | --- |
| Application | `ENCUBE RETAIL SUB 1 10 FROM 500 MA BUY.` |
| Shares | `ENCUBE 100 SHARES 500 na premium ma BUY.` |
| CE or PE | `ENCUBE 40 PE 100 shares 500 na premium ma BUY` |

Applications show `SUB 1`, `SUB 2` or `ALLOTTED`. This applies to RETAIL,
RETAIL 199, SHNI, BHNI and SHAREHOLDER. Shares, CE and PE omit the category.
The direction is `BUY` for positive quantities and `SELL` for negative quantities.
The message uses the absolute quantity and trims trailing decimal zeroes while
preserving the rate's sign. Clients cannot supply an arbitrary message body.
The receipt preserves its saved transaction revision and wording on retry.
Replays reject changed data or a different sender under the same key.

For an edit, omitting `whatsapp_account_id` sends no update. Including it in the PUT
body applies the same sender and recipient checks and saves a separate confirmation
with the new revision. The message starts with `Trade updated:` and describes the
saved values. An invalid sender or missing customer phone rejects the entire edit.
Cancellation supports the same edition-specific receipt fields. Direct accepts
`whatsapp_account_id` and queues a deletion notice with the cancelled version.
Play accepts `share_receipt` and returns a draft for user-confirmed sending.
Studio includes `expected_recipient` on message requests. A mismatch rolls back
a new write with HTTP 409. Omitting both delivery options cancels silently.

The POST and PUT responses include `whatsapp_confirmation` when requested.
GET `/api/businesses/{businessID}/transactions/{id}/confirmation` reads the original
confirmation. Use `?version=<revision>` for a specific edit. A missing confirmation
returns 404.
POST `/api/businesses/{businessID}/transactions/{id}/confirmation/retry` requeues an
unsent confirmation for its original sender. It accepts the same optional `version`
and returns the updated confirmation. A failed receipt is eligible only if it has
no recorded send attempt and the original trade version, recipient and paired sender
are still valid. Ineligible or already queued receipts return 409. Apply migration
024 and refresh the restricted API grants before enabling the retry route.
The queued intent survives restart. A committed insert wakes the trusted account
worker through PostgreSQL `LISTEN`/`NOTIFY`; it drains pending receipts serially
without a timer between messages and sends with a 20-second timeout. Its
existing account lock prevents competing workers from using the same session.
It rechecks current ownership/membership/binding, customer phone and transaction version;
cancellation blocks all prior receipts. Changed recipients, senders or versions fail
the pending receipt. New transaction confirmations can queue while the account is offline.
An active worker configuration (`WHATSAPP_DATABASE_URL`) is needed to deliver them.
Startup/reconnection wakes pending work, and a 30-second sweep recovers missed
notifications. FCM outboxes also wake immediately after commit, with a 30-second
recovery sweep. Their existing leases, authorization checks and retry backoff remain.
Android responds to the existing `business_data_changed` FCM hint by immediately
fetching its pending receipt through the authenticated API. It also checks on
foreground entry and every 30 seconds while pending to recover delayed/missed
pushes; failed reads retry with bounded backoff. FCM contains only existing scoped
revision hints, never receipt bodies, phone numbers or financial values. Normal
priority FCM may be delayed by Android Doze, so this is not an instant-delivery SLA.

Statuses are `pending`, `sending`, `sent`, `uncertain`, `failed` and `cancelled`.
`sent` means WhatsApp acknowledged the message, not that the customer read it.
The message ID is persisted before sending. A send error, mismatched acknowledgement,
or worker restart after an interrupted attempt produces `uncertain`; it is never
automatically resent. The transaction remains saved. An uncertain result may have reached
the customer and needs review. The retry endpoint only requeues messages that have
never been attempted. Receipt IDs must also be used by the future detector to
recognise confirmations for existing transactions.

Migration 005 rollback requires backing
up pending/attempted delivery records and dropping its table after reverting callers;
Git rollback alone does not undo the database migration.
