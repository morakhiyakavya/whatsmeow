import assert from "node:assert/strict";
import test from "node:test";
import worker, { Handoff, handoffWindow } from "./worker.mjs";
import play from "./play.mjs";

const time = (clock) => Date.parse(`2026-12-02T${clock}+05:30`);
const origins = { DAY: "https://day.example", NIGHT: "https://night.example", VOROA: "https://voroa.example" };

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
    return (url.origin === origins.DAY ? dayReady : url.origin === origins.NIGHT ? nightReady : true)
      ? Response.json({ status: "ok", play: true, whatsapp: true }) : new Response("Starting", { status: 200 });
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
  assert.equal(await (await router.fetch(new Request("https://handoff/route"))).json(), "NIGHT");
  probes.length = 0;
  await router.refresh(time("22:20:00"));
  assert.deepEqual(probes, [`${origins.NIGHT}/health`]);
  nightReady = false;
  dayReady = false;
  clock = time("22:25:00");
  await router.refresh(clock);
  assert.equal(statuses.get("selection").backend, "VOROA");
  const fallbacks = await Promise.all(["route", "play", "whatsapp"].map(async path =>
    (await router.fetch(new Request("https://handoff/" + path))).json()));
  assert.deepEqual(fallbacks, ["VOROA", "VOROA", "VOROA"]);
  assert.equal(probes.filter(url => url.startsWith(origins.VOROA)).length, 1);
  dayReady = true;
  await router.refresh(clock);
  assert.equal(await (await router.fetch(new Request("https://handoff/play"))).json(), "DAY");
});

test("writes are forwarded once and each route uses its selected host", async (t) => {
  const calls = [];
  t.mock.method(globalThis, "fetch", async (request, options) => {
    calls.push({ url: request.url, method: request.method, token: request.headers.get("Authorization"),
      retryKey: request.headers.get("Idempotency-Key"), body: await request.text(), redirect: options.redirect, host: request.headers.get("Host") });
    return request.method === "POST" ? new Response("busy", { status: 503 }) : new Response("ok");
  });
  const env = { ...origins, HANDOFF: { idFromName: () => "venweb", get: () => ({
    fetch: async url => Response.json(url.endsWith("/updates") ? "VOROA" : "NIGHT"),
  }) } };
  const request = new Request("https://router.example/api/businesses/a/transactions", {
    method: "POST", body: '{"amount":2}', headers: { Authorization: "Bearer test", "Idempotency-Key": "test-trade", Host: "router.example" },
  });
  assert.equal((await worker.fetch(request, env)).status, 503);
  assert.deepEqual(calls, [{ url: `${origins.NIGHT}/api/businesses/a/transactions`, method: "POST", token: "Bearer test",
    retryKey: "test-trade", body: '{"amount":2}', redirect: "manual", host: null }]);
  await worker.fetch(new Request("https://router.example/api/auth/whatsapp/start"), env);
  await worker.fetch(new Request("https://router.example/api/businesses/a/android-update?sha256=test"), env);
  assert.deepEqual(calls.slice(1).map(({ url }) => url), [`${origins.NIGHT}/api/auth/whatsapp/start`,
    `${origins.VOROA}/api/businesses/a/android-update?sha256=test`]);
  assert.equal((await worker.fetch(new Request("https://router.example/internal/jobs/ipo-refresh"), env)).status, 404);
  assert.equal(calls.length, 3);
  const health = await worker.fetch(new Request("https://router.example/health"), env);
  assert.equal(health.headers.get("X-Venweb-Origin"), "night");
  assert.equal(health.headers.get("Cache-Control"), "no-store");
});

test("Play always targets /play and cannot reach internal jobs or the private login", async t => {
  const calls = [];
  t.mock.method(globalThis, "fetch", async request => {
    calls.push([request.url, request.method, await request.text()]);
    return Response.json({ status: "ok" });
  });
  const env = { ...origins, HANDOFF: { idFromName: () => "venweb", get: () => ({
    fetch: async url => Response.json(url.endsWith("/play") ? "VOROA" : "DAY"),
  }) } };
  const binding = { ROUTER: { fetch: req => worker.fetch(req, env) } };
  await play.fetch(new Request("https://play.example/api/auth/password", { method: "POST", body: "fixture" }), binding);
  await play.fetch(new Request("https://play.example/api/me?view=full"), binding);
  assert.deepEqual(calls, [[origins.VOROA + "/play/api/auth/password", "POST", "fixture"],
    [origins.VOROA + "/play/api/me?view=full", "GET", ""]]);
  assert.equal((await play.fetch(new Request("https://play.example/internal/jobs/ipo-refresh"), binding)).status, 404);
  assert.equal((await worker.fetch(new Request("https://api.example/play/internal/jobs/ipo-refresh"), env)).status, 404);
  assert.equal(calls.length, 2);
});

test("only the import schedule sends a job credential, directly to a ready Voroa instance", async t => {
  const calls = [];
  t.mock.method(globalThis, "fetch", async (url, options) => {
    calls.push([url.href, options.method, options.headers.Authorization, options.redirect]);
    return options.method === "POST" ? Response.json({}, { status: 202 }) : Response.json({ status: "ok" });
  });
  const cron = { cron: "15,45 * * * *" };
  await assert.rejects(worker.scheduled(cron, origins));
  await assert.rejects(worker.scheduled(cron, { VOROA: "http://example.com", IPO_JOB_TOKEN: "fixture" }));
  await worker.scheduled(cron, { ...origins, IPO_JOB_TOKEN: "fixture" });
  assert.deepEqual(calls, [[origins.VOROA + "/health", undefined, undefined, "manual"],
    [origins.VOROA + "/internal/jobs/ipo-refresh", "POST", "Bearer fixture", "manual"]]);
});
