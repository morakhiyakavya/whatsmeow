# Venweb traffic and IPO refresh

Day and Night serve production Direct and Play from the same backend. Set
`APP_ENV=production`, `ALLOW_PASSWORD_LOGIN=false`, `VENWEB_EDITION=combined`
and `AZURE_VM_RECOVERY_ENABLED=false`. All hosts share the restricted API
login and the same Supabase database. Keep the IPO job token off both Render
instances. Direct listens on `/api`, Play on `/play/api`. Their authentication
handlers and sessions are separate.

The Cloudflare router checks the preferred Render host every five minutes,
also checking the other host at handoff or on failure. Day takes over at 09:00
IST and Night at 22:00. A stale selection is refreshed. If neither can
serve a route, Voroa takes over. During a rolling upgrade, a Render host
advertises Play, WhatsApp and APK support in its health response. The router
keeps an older Direct-only instance eligible for ordinary Direct requests.
A failure triggers a fresh check for the next request. Writes are never replayed.

## Mumbai backup

Deploy the repository root on a single free Voroa web service. Railpack uses
`railpack.json` to build the backend module. Docker uses the root Dockerfile.
Leave the source on a reviewed release, with automatic builds off. Set
`DATABASE_URL` for the API and `WHATSAPP_DATABASE_URL` for the trusted worker
as runtime secrets. Both must use verified TLS with the included
`database/supabase-ca.crt` under the application working directory. The worker also processes IPO imports unless
a separate `IPO_DATABASE_URL` is set. Use a non-owner role with the grants in
`database/worker_grants.sql` after provisioning the schemas. Existing WhatsApp
devices stay in Supabase. Upgrade the store separately with the owner if its
version changes. Use the same private feature settings on each eligible host.
Keep private update files and notification service credentials out of the image.

Verify `/health`, `/play/health` and both authentication boundaries directly.
Set the verified HTTPS origin without a trailing slash as `VOROA` on the
router. Store the same runtime `IPO_JOB_TOKEN` on the router and Voroa.
The 15 and 45 minute UTC triggers wake the backup before submitting each
half-hour job. The server deduplicates job slots and locks the importer.
Leave the old external schedule disabled. Public requests cannot invoke jobs.

## Deployment checks

Run `node --test deploy/edge-router/worker.test.mjs`. From this directory,
deploy `wrangler.toml` first, then `wrangler.play.toml` for the Play hostname.
Verify the `X-Venweb-Origin` response header on each public health endpoint.
The Play Worker forwards only public API and health paths through the same
coordinator. It never receives database or job credentials. Validate a
test account separately before distributing new Android builds.
