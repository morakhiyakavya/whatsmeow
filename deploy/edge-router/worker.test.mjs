import assert from "node:assert/strict";
import test from "node:test";
import worker, { Handoff, handoffWindow } from "./worker.mjs";

const time = (clock) => Date.parse(`2026-12-02T${clock}+05:30`);
const origins = { DAY: "https://day.example", NIGHT: "https://night.example", AZURE: "https://azure.example" };

test("IST shifts keep a 30-minute warmup and a final health check 15 minutes after switching", () => {
  assert.deepEqual(handoffWindow(time("08:29:00")), { preferred: "NIGHT", other: "DAY", overlap: false });
  assert.deepEqual(handoffWindow(time("08:30:00")), { preferred: "NIGHT", other: "DAY", overlap: true });
  assert.deepEqual(handoffWindow(time("09:00:00")), { preferred: "DAY", other: "NIGHT", overlap: true });
  assert.equal(handoffWindow(time("09:15:00")).overlap, true);
  assert.equal(handoffWindow(time("09:16:00")).overlap, false);
  assert.deepEqual(handoffWindow(time("21:29:00")), { preferred: "DAY", other: "NIGHT", overlap: false });
  assert.deepEqual(handoffWindow(time("21:30:00")), { preferred: "DAY", other: "NIGHT", overlap: true });
  assert.deepEqual(handoffWindow(time("22:00:00")), { preferred: "NIGHT", other: "DAY", overlap: true });
  assert.equal(handoffWindow(time("22:15:00")).overlap, true);
  assert.equal(handoffWindow(time("22:16:00")).overlap, false);
});

test("a cold incoming instance leaves traffic with the current host", async (t) => {
  let nightReady = false;
  let dayReady = true;
  let clock = time("22:00:00");
  const probes = [];
  t.mock.method(Date, "now", () => clock);
  t.mock.method(globalThis, "fetch", async (url) => {
    probes.push(String(url));
    return (url.origin === origins.DAY ? dayReady : nightReady)
      ? Response.json({ status: "ok" }) : new Response("Starting", { status: 200 });
  });
  const statuses = new Map();
  const storage = { get: (key) => statuses.get(key), put: (key, value) => statuses.set(key, value) };
  const router = new Handoff({ storage, blockConcurrencyWhile: (initialise) => initialise() }, origins);
  await router.loaded;
  await router.refresh(time("22:00:00"));
  assert.equal(statuses.get("selection").backend, "DAY");
  nightReady = true;
  await router.refresh(time("22:05:00"));
  assert.equal(statuses.get("selection").backend, "NIGHT");
  clock = time("22:09:00");
  assert.equal(await (await router.fetch(new Request("https://handoff/route"))).json(), "NIGHT");
  clock = time("22:16:00");
  assert.equal(await (await router.fetch(new Request("https://handoff/route"))).json(), "AZURE");
  probes.length = 0;
  await router.refresh(time("22:20:00"));
  assert.deepEqual(probes, [`${origins.NIGHT}/health`]);
  nightReady = false;
  dayReady = false;
  clock = time("22:25:00");
  await router.refresh(clock);
  assert.equal(statuses.get("selection").backend, "AZURE");
  assert.equal(await (await router.fetch(new Request("https://handoff/route"))).json(), "AZURE");
});

test("writes are forwarded once while pairing and APK requests stay on Azure", async (t) => {
  const calls = [];
  t.mock.method(globalThis, "fetch", async (request, options) => {
    calls.push({ url: request.url, method: request.method, token: request.headers.get("Authorization"),
      retryKey: request.headers.get("Idempotency-Key"), body: await request.text(), redirect: options.redirect, host: request.headers.get("Host") });
    return request.method === "POST" ? new Response("busy", { status: 503 }) : new Response("ok");
  });
  const env = { ...origins, HANDOFF: { idFromName: () => "venweb", get: () => ({ fetch: async () => Response.json("NIGHT") }) } };
  const request = new Request("https://router.example/api/businesses/a/transactions", {
    method: "POST", body: '{"amount":2}', headers: { Authorization: "Bearer test", "Idempotency-Key": "test-trade", Host: "router.example" },
  });
  assert.equal((await worker.fetch(request, env)).status, 503);
  assert.deepEqual(calls, [{ url: `${origins.NIGHT}/api/businesses/a/transactions`, method: "POST", token: "Bearer test",
    retryKey: "test-trade", body: '{"amount":2}', redirect: "manual", host: null }]);
  await worker.fetch(new Request("https://router.example/api/auth/whatsapp/start"), env);
  await worker.fetch(new Request("https://router.example/api/businesses/a/android-update?sha256=test"), env);
  assert.deepEqual(calls.slice(1).map(({ url }) => url), [`${origins.AZURE}/api/auth/whatsapp/start`,
    `${origins.AZURE}/api/businesses/a/android-update?sha256=test`]);
  assert.equal((await worker.fetch(new Request("https://router.example/internal/jobs/ipo-refresh"), env)).status, 404);
  assert.equal(calls.length, 3);
  const health = await worker.fetch(new Request("https://router.example/health"), env);
  assert.equal(health.headers.get("X-Venweb-Origin"), "night");
  assert.equal(health.headers.get("Cache-Control"), "no-store");
});
