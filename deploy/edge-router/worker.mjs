const refreshInterval = 5 * 60_000;
const maximumSampleAge = 2 * refreshInterval;
const privateAzurePaths = /^\/api\/(?:auth\/whatsapp\/|businesses\/[^/]+\/(?:whatsapp-accounts(?:\/|$)|android-update$))/;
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
    return response.ok && response.headers.get("Content-Type")?.includes("application/json") &&
      (await response.json()).status === "ok";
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
    this.selection = { backend: preferredReady ? preferred : spareReady ? other : "AZURE", checkedAt: now };
    await this.storage.put("selection", this.selection);
  }

  async fetch(request) {
    await this.loaded;
    const now = Date.now();
    if (request.method === "POST") {
      // Overlapping cron invocations share the same pair of health probes.
      this.checking ??= this.refresh(now).finally(() => { this.checking = null; });
      await this.checking;
    }
    const backend = now - this.selection?.checkedAt < maximumSampleAge ? this.selection.backend : "AZURE";
    return Response.json(backend);
  }
}

function coordinator(env) {
  return env.HANDOFF.get(env.HANDOFF.idFromName("venweb"));
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname !== "/health" && !url.pathname.startsWith("/api/")) {
      return new Response("Not found", { status: 404 });
    }
    try {
      // Pairing and the pilot release files are owned by Azure during the Render handoff.
      const backend = privateAzurePaths.test(url.pathname) ? "AZURE"
        : await (await coordinator(env).fetch("https://handoff/route")).json();
      const origin = env[backend];
      if (!["DAY", "NIGHT", "AZURE"].includes(backend) || !origin) return unavailable();
      const target = new URL(origin);
      if (target.protocol !== "https:" || target.username || target.password) return unavailable();
      target.pathname = url.pathname;
      target.search = url.search;
      // Route each request once. An interrupted write may already have committed.
      const upstream = new Request(target, request);
      upstream.headers.delete("Host");
      const response = await fetch(upstream, { redirect: "manual" });
      if (response.status >= 300 && response.status < 400 && response.status !== 304) return unavailable();
      const proxied = new Response(response.body, response);
      proxied.headers.set("Cache-Control", "no-store");
      if (url.pathname === "/health") proxied.headers.set("X-Venweb-Origin", backend.toLowerCase());
      return proxied;
    } catch {
      return unavailable();
    }
  },

  async scheduled(_event, env) {
    const response = await coordinator(env).fetch("https://handoff/refresh", { method: "POST" });
    if (!response.ok) throw new Error("Could not refresh Venweb routing.");
  },
};
