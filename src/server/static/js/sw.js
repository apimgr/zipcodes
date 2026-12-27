const BUILD_STAMP = "__BUILD_STAMP__";
const CACHE_NAME = "zipcodes-cache-__BUILD_STAMP__";
const BASE_PATH = new URL(self.registration.scope).pathname.replace(/\/$/, "");
const route = (path) => BASE_PATH + path;
const APP_SHELL = [route("/static/css/common.css?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/css/components.css?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/css/public.css?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/js/app.js?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/icons/icon-192.png?v=" + encodeURIComponent(BUILD_STAMP)), route("/static/icons/icon-512.png?v=" + encodeURIComponent(BUILD_STAMP))];
const NAV_TIMEOUT_MS = 8000;
const STRINGS_CACHE = "zipcodes-offline-strings";
const clientOnlineState = new Map();
const DEFAULT_STRINGS = { lang: "en", dir: "ltr", title: "Offline", heading: "You are offline", message: "This page could not be loaded and no cached copy is available. Check your connection and try again.", unavailable_title: "Unavailable", unavailable_heading: "This page could not be loaded", unavailable_message: "The site did not respond. It may be restarting; this page tries again automatically.", reload: "Reload" };
function escapeHtml(value) { return String(value).replace(/[&<>"]/g, (char) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '\"': "&quot;" }[char])); }
const VARIANT_KEY = "/__offline/current-variant";
const validVariant = (variant) => /^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(variant);
const offlineKey = (variant, url) => new Request("/__offline/" + variant + url.pathname + url.search);
async function currentVariant(cache) {
  const stored = await cache.match(VARIANT_KEY);
  return stored ? stored.text() : "";
}
async function deleteOfflineCopies(cache, url) {
  const wanted = url.pathname + url.search;
  for (const key of await cache.keys()) {
    const path = new URL(key.url).pathname + new URL(key.url).search;
    if (!path.startsWith("/__offline/")) continue;
    const rest = path.slice("/__offline/".length);
    const slash = rest.indexOf("/");
    if (slash > 0 && rest.slice(slash) === wanted) await cache.delete(key);
  }
}
async function offlineFallbackResponse(requestURL, clientID) {
  let strings = DEFAULT_STRINGS;
  try {
    const cached = await (await caches.open(STRINGS_CACHE)).match("/offline-strings.json");
    if (cached) strings = Object.assign({}, DEFAULT_STRINGS, await cached.json());
  } catch (_) {}
  const targetURL = requestURL ? new URL(requestURL, self.location.origin) : new URL(route("/"), self.location.origin);
  const target = targetURL.pathname + targetURL.search;
  const clientOnline = clientOnlineState.get(clientID);
  const offline = clientOnline === false || (clientOnline === undefined && self.navigator.onLine === false);
  const title = offline ? strings.title : strings.unavailable_title;
  const heading = offline ? strings.heading : strings.unavailable_heading;
  const message = offline ? strings.message : strings.unavailable_message;
  const html = "<!doctype html><html lang=\"" + escapeHtml(strings.lang) + "\" dir=\"" + escapeHtml(strings.dir) + "\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><meta name=\"color-scheme\" content=\"dark light\"><meta http-equiv=\"refresh\" content=\"10\"><title>" + escapeHtml(title) + "</title></head><body><main><h1>" + escapeHtml(heading) + "</h1><p>" + escapeHtml(message) + "</p><p><a href=\"" + escapeHtml(target) + "\">" + escapeHtml(strings.reload || strings.title) + "</a></p></main></body></html>";
  return new Response(html, { status: 503, statusText: "Service Unavailable", headers: { "Content-Type": "text/html; charset=utf-8" } });
}

async function fetchNavigation(request) {
  const deadline = Date.now() + NAV_TIMEOUT_MS;
  for (let attempt = 0; attempt < 2; attempt++) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw new Error("navigation timeout");
    const controller = new AbortController();
    let timeoutID;
    try {
      const network = fetch(request, { signal: controller.signal });
      const timeout = new Promise((_, reject) => {
        timeoutID = setTimeout(() => {
          controller.abort();
          reject(new Error("navigation timeout"));
        }, remaining);
      });
      return await Promise.race([network, timeout]);
    } catch (error) {
      if (attempt === 1) throw error;
    } finally {
      if (timeoutID) clearTimeout(timeoutID);
    }
  }
  throw new Error("navigation timeout");
}

self.addEventListener("install", (event) => {
  event.waitUntil(caches.open(CACHE_NAME).then(async (cache) => {
    for (const path of APP_SHELL) {
      try {
        const response = await fetch(path, { cache: "reload" });
        if (response.ok && !response.redirected) await cache.put(path, response);
      } catch (_) {}
    }
  }));
});

self.addEventListener("activate", (event) => {
  event.waitUntil((async () => {
    const keys = await caches.keys();
    await Promise.all(keys.filter((key) => key.startsWith("zipcodes-cache-") && key !== CACHE_NAME).map((key) => caches.delete(key)));
    await self.clients.claim();
  })());
});

self.addEventListener("fetch", (event) => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== "GET" || url.origin !== self.location.origin || url.pathname.startsWith(route("/api/"))) return;
  if (request.mode === "navigate") {
    event.respondWith((async () => {
      try {
        const response = await fetchNavigation(request);
        try {
          const cache = await caches.open(CACHE_NAME);
          const variant = response.headers.get("X-Offline-Variant") || "";
          if (response.ok && !response.redirected && response.headers.get("X-Offline-Cache") === "public" && validVariant(variant)) {
            await cache.put(offlineKey(variant, url), response.clone());
          }
          else await deleteOfflineCopies(cache, url);
        } catch (_) {}
        return response;
      } catch (_) {
        const cache = await caches.open(CACHE_NAME);
        const variant = await currentVariant(cache);
        const cached = validVariant(variant) ? await cache.match(offlineKey(variant, url)) : null;
        return cached || await offlineFallbackResponse(request.url, event.clientId);
      }
    })().catch(() => offlineFallbackResponse(request.url, event.clientId)));
    return;
  }
  if (!url.pathname.startsWith(route("/static/"))) return;
  if (/\/static\/css\/(runtime|swagger-theme|graphql-theme)\.css$/.test(url.pathname)) {
    event.respondWith(fetch(request).then((response) => {
      if (response.ok && !response.redirected) caches.open(CACHE_NAME).then((cache) => cache.put(request, response.clone())).catch(() => {});
      return response;
    }).catch(async () => (await caches.match(request)) || new Response("", { status: 504, statusText: "Gateway Timeout" })));
    return;
  }
  event.respondWith(caches.match(request).then((cached) => cached || fetch(request).then((response) => {
    if (response.ok && !response.redirected) caches.open(CACHE_NAME).then((cache) => cache.put(request, response.clone())).catch(() => {});
    return response;
  })).catch(() => new Response("", { status: 504, statusText: "Gateway Timeout" })));
});

self.addEventListener("message", (event) => {
  if (event.data === "SKIP_WAITING" || event.data?.type === "SKIP_WAITING") self.skipWaiting();
  if (event.data?.type === "NETWORK_STATUS" && typeof event.data.online === "boolean" && event.source?.id) {
    event.waitUntil(Promise.resolve().then(() => {
      clientOnlineState.set(event.source.id, event.data.online);
      event.ports[0]?.postMessage(true);
    }));
  }
  if (event.data?.type === "OFFLINE_VARIANT" && validVariant(event.data.variant || "")) {
    event.waitUntil((async () => {
      const cache = await caches.open(CACHE_NAME);
      const variant = event.data.variant;
      await cache.put(VARIANT_KEY, new Response(variant));
      try {
        const pageURL = new URL(event.data.url || "", self.location.origin);
        const publicRoutes = [route("/server/about"), route("/server/help")];
        if (pageURL.origin !== self.location.origin || !publicRoutes.includes(pageURL.pathname)) return;
        if ([...pageURL.searchParams.keys()].some((key) => key !== "lang")) return;
        const response = await fetch(pageURL.href, { credentials: "same-origin", cache: "no-store" });
        if (response.ok && !response.redirected && response.headers.get("X-Offline-Cache") === "public" && response.headers.get("X-Offline-Variant") === variant) {
          await cache.put(offlineKey(variant, pageURL), response.clone());
        } else {
          await deleteOfflineCopies(cache, pageURL);
        }
      } catch (_) {}
    })());
  }
});