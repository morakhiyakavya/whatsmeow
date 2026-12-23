const refreshInterval = 5 * 60_000;
const maximumSampleAge = 2 * refreshInterval;
const whatsappPaths = /^\/api\/(?:auth\/whatsapp\/|businesses\/[^/]+\/whatsapp-accounts(?:\/|$))/;
const unavailable = () => Response.json({ error: { code: "api_unavailable", message: "Venweb is temporarily unavailable." } },
  { status: 503, headers: { "Cache-Control": "no-store", "Retry-After": "5" } });

export function handoffWindow(time) {
  const india = new Date(time + 330 * 60_000);
  const minute = india.getUTCHours() * 60 + india.getUTCMinutes();
  const preferred = minute >= 540 && minute < 1320 ? "DAY" : "NIGHT";
  return { preferred, other: preferred === "DAY" ? "NIGHT" : "DAY",
    overlap: (minute >= 510 && minute <= 555) || (minute >= 1290 && minute <= 1335) };
}

async function healthy(origin) {
  if (!origin) return false;
  try {
    const response = await fetch(new URL("/health", origin), {
      headers: { Accept: "application/json" }, redirect: "manual", signal: AbortSignal.timeout(4000),
    });
    if (!response.ok || !response.headers.get("Content-Type")?.includes("application/json")) return false;
    const body = await response.json();
    return body.status === "ok" && body;
  } catch {
    return false;
  }
}

export class Handoff {
  constructor(state, env) {
    this.env = env;
    this.storage = state.storage;
    this.loaded = state.blockConcurrencyWhile(async () => {
      this.selection = await this.storage.get("selection");
    });
  }

  async refresh(now) {
    const { preferred, other, overlap } = handoffWindow(now);
    const [preferredReady, spareAtOverlap] = await Promise.all([
      healthy(this.env[preferred]), overlap ? healthy(this.env[other]) : false,
    ]);
    const spareReady = spareAtOverlap || (!overlap && !preferredReady && await healthy(this.env[other]));
    const pick = (feature) => {
      if (preferredReady && (!feature || preferredReady[feature] === true)) return preferred;
      if (spareReady && (!feature || spareReady[feature] === true)) return other;
      return "VOROA";
    };
    this.selection = { backend: pick(), play: pick("play"), whatsapp: pick("whatsapp"),
      updates: pick("android_updates"), checkedAt: now };
    await this.storage.put("selection", this.selection);
  }

  async fetch(request) {
    await this.loaded;
    const now = Date.now();
    if (request.method === "POST" || !this.selection?.play || now - this.selection.checkedAt >= maximumSampleAge) {
      // Overlapping cron invocations share the same pair of health probes.
      this.checking ??= this.refresh(now).finally(() => { this.checking = null; });
      await this.checking;
    }
    const feature = new URL(request.url).pathname.slice(1);
    const selected = ["play", "whatsapp", "updates"].includes(feature) ? this.selection[feature] : this.selection.backend;
    if (request.method !== "POST" && selected === "VOROA" && !(this.readyUntil > now)) {
      if (!trustedOrigin(this.env.VOROA)) return Response.json(null);
      this.waking ??= ready(this.env.VOROA).finally(() => { this.waking = null; });
      if (!(await this.waking)) return Response.json(null);
      this.readyUntil = Date.now() + 30_000;
    }
    return Response.json(selected);
  }
}

function coordinator(env) {
  return env.HANDOFF.get(env.HANDOFF.idFromName("venweb"));
}

// Free instances may answer with a startup page. Probe readiness before
// submitting a body so a cold instance never needs a replay of an app write.
async function ready(origin) {
  for (let attempt = 0; attempt < 4; attempt++) {
    if (attempt) await new Promise(resolve => setTimeout(resolve, 750 * attempt));
    if (await healthy(origin)) return true;
  }
  return false;
}

function trustedOrigin(origin) {
  if (!origin) return false;
  const url = new URL(origin);
  return url.protocol === "https:" && url.origin === origin;
}

export default {
  async fetch(request, env, ctx) {
    const url = new URL(request.url);
    const play = url.pathname.startsWith("/play/");
    const path = play ? url.pathname.slice(5) : url.pathname;
    if (path !== "/health" && !path.startsWith("/api/")) {
      return new Response("Not found", { status: 404 });
    }
    try {
      const feature = play ? "play" : whatsappPaths.test(path) ? "whatsapp"
        : path.endsWith("/android-update") ? "updates" : "route";
      const backend = await (await coordinator(env).fetch("https://handoff/" + feature)).json();
      const origin = env[backend];
      if (!["DAY", "NIGHT", "VOROA"].includes(backend) || !trustedOrigin(origin)) return unavailable();
      const target = new URL(origin);
      target.pathname = url.pathname;
      target.search = url.search;
      // Route each request once. An interrupted write may already have committed.
      const upstream = new Request(target, request);
      upstream.headers.delete("Host");
      const response = await fetch(upstream, { redirect: "manual" }).catch(() => null);
      if (!response || response.status >= 500 || response.headers.get("content-type")?.includes("text/html")) {
        // Recheck routing for the next request. Never send a write twice.
        if (backend !== "VOROA") ctx?.waitUntil(coordinator(env).fetch("https://handoff/refresh", { method: "POST" }));
        if (!response || response.headers.get("content-type")?.includes("text/html")) return unavailable();
      }
      if (response.status >= 300 && response.status < 400 && response.status !== 304) return unavailable();
      const proxied = new Response(response.body, response);
      proxied.headers.set("Cache-Control", "no-store");
      if (path === "/health") proxied.headers.set("X-Venweb-Origin", backend.toLowerCase());
      return proxied;
    } catch {
      return unavailable();
    }
  },

  async scheduled(event, env) {
    if (event.cron === "15,45 * * * *") {
      if (!env.IPO_JOB_TOKEN || !trustedOrigin(env.VOROA) || !(await ready(env.VOROA))) {
        throw new Error("IPO service is unavailable.");
      }
      const job = await fetch(new URL("/internal/jobs/ipo-refresh", env.VOROA), {
        method: "POST", redirect: "manual", signal: AbortSignal.timeout(10_000),
        headers: { Authorization: "Bearer " + env.IPO_JOB_TOKEN },
      });
      if (job.status !== 202 || !job.headers.get("content-type")?.includes("application/json")) {
        throw new Error("IPO refresh was not accepted.");
      }
      return;
    }
    const response = await coordinator(env).fetch("https://handoff/refresh", { method: "POST" });
    if (!response.ok) throw new Error("Could not refresh Venweb routing.");
  },
};
