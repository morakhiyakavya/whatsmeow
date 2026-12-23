// A separate hostname keeps existing Play clients on their original /api paths.
export default {
  fetch(request, env) {
    const url = new URL(request.url);
    if (url.pathname !== "/health" && !url.pathname.startsWith("/api/")) {
      return new Response("Not found", { status: 404 });
    }
    url.pathname = "/play" + url.pathname;
    return env.ROUTER.fetch(new Request(url, request));
  },
};
