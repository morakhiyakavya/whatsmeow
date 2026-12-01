# Venweb day and night routing

The Android pilot uses one HTTPS API address. The Cloudflare Worker sends
ordinary API requests to the Render host selected by its five-minute health check.
The preferred host changes at **09:00 and 22:00 IST**. The incoming host gets a
request 30 minutes before the handoff. The outgoing host gets a final health
check 15 minutes after the handoff, then Render allows about 15 minutes of idle
time before sleeping. This targets about 14 hours for the day host and 12 hours
for the night host per day. Direct
traffic, uptime monitors and outages can extend that window.

During a handoff, the current Render host keeps serving until the preferred host
returns healthy JSON from `/health`. Requests already sent to the old host finish
there. An interrupted write is surfaced to the client, which retains its existing
retry behaviour. Azure is the API fallback when neither Render is ready. Pairing,
WhatsApp account requests and private APK delivery always go to Azure so those
connections and release files stay in one place during daily switches. WhatsApp
operations that require Azure wait for Azure recovery during an eviction.

## Enable for the pilot

1. Deploy a Free web service in the second Render workspace using the same
   backend revision and Supabase database as the existing Render instance. Use
   the [Render runbook](../../docs/RENDER_DEPLOYMENT.md) for build and runtime
   settings. Confirm Azure owns the WhatsApp worker and signed APK directory
   before changing either Render worker configuration. Keep the Render instances
   API-only for this schedule. Copy credentials through provider secret settings.
2. Set `NIGHT` in `wrangler.toml` to the second service's HTTPS origin. Deploy
   this directory to the team's Workers account. The five-minute Cron Trigger
   and a SQLite-backed Durable Object coordinate readiness. Check the
   `X-Venweb-Origin` header on `/health` across both handoffs before distributing
   the Android build.
3. Put the router URL into `API_BASE_URL` in the Android [pilot build guide](../../../transactions/README.md).
   Give the owner the signed pilot APK with that URL once. Later daily handoffs
   use the same URL. Rehearse a signed-in read and a test trade across a switch
   before sharing the APK with staff. Review any existing monitors on individual
   Render origins to avoid waking the inactive host repeatedly.

Run the local checks with `node --test deploy/edge-router/worker.test.mjs` from
the repository root. The fixtures verify the schedule, startup response,
fallback, single write forwarding and Azure-owned routes.
