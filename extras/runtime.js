(() => {
  "use strict";

  const STYLE_ID = "silo-rating-logos-style";
  const GUARD_KEY = "__siloRatingLogosInstalled";

  if (typeof document === "undefined" || document[GUARD_KEY]) {
    return;
  }
  document[GUARD_KEY] = true;

  const MARKS = Object.assign(Object.create(null), __MARKS_JSON__);
  const TIER_RULES = Object.assign(Object.create(null), __TIER_RULES_JSON__);
  const SOURCE_FORMATS = Object.assign(Object.create(null), __SOURCE_FORMATS_JSON__);

  const CAPABILITIES_PATH = "/api/v2/capabilities/ratings";
  const ITEM_DETAIL_RE = /^\/api\/v2\/catalog\/items\/[^/]+$/;
  const ADMIN_PATH_PREFIX = "/api/v2/admin/";
  const CAPABILITIES_TTL_MS = 60 * 1000;
  const FORWARD_HEADER_RE =
    /^(?:authorization|x-profile-(?:id|token)|x-device-id|x-silo-[a-z0-9-]+)$/i;
  // IMDb and TMDB have no zero rating; a 0 means "unrated" in Silo's ratingsources.Build.
  const ZERO_IS_UNRATED = Object.assign(Object.create(null), { imdb: true, tmdb: true });

  function formatScore(score, format) {
    if (typeof score !== "number" || !Number.isFinite(score) || score < 0 || score > 100) {
      return null;
    }
    if (!format || typeof format.scale !== "number" || !Number.isFinite(format.scale) || format.scale <= 0) {
      return null;
    }
    if (format.percent) {
      return String(Math.round(score)) + "%";
    }
    const value = (score * format.scale) / 100;
    if (format.scale <= 10) {
      return (Math.round(value * 10) / 10).toFixed(1);
    }
    return String(Math.round(value));
  }

  function parseCapabilitiesPayload(data) {
    if (
      !data ||
      typeof data !== "object" ||
      (data.state !== undefined && data.state !== "available") ||
      !Array.isArray(data.sources)
    ) {
      return null;
    }
    const sources = [];
    for (let i = 0; i < data.sources.length; i++) {
      const entry = data.sources[i];
      if (!entry || typeof entry !== "object") continue;
      if (typeof entry.source !== "string" || !entry.source) continue;
      sources.push({
        source: entry.source,
        name: typeof entry.name === "string" ? entry.name : "",
      });
    }
    return sources;
  }

  function canExpandItem(item) {
    return Boolean(
      item &&
        typeof item === "object" &&
        Array.isArray(item.ratings) &&
        Array.isArray(item.rating_sources) &&
        item.rating_sources.length > item.ratings.length
    );
  }

  function buildExpandedRatings(item, enabledSources) {
    if (!Array.isArray(enabledSources) || enabledSources.length === 0) {
      return null;
    }
    const existing = Object.create(null);
    for (let i = 0; i < item.ratings.length; i++) {
      const entry = item.ratings[i];
      if (entry && typeof entry === "object" && typeof entry.source === "string" && entry.source) {
        existing[entry.source] = true;
      }
    }
    const bySource = Object.create(null);
    for (let i = 0; i < item.rating_sources.length; i++) {
      const entry = item.rating_sources[i];
      if (
        entry &&
        typeof entry === "object" &&
        typeof entry.source === "string" &&
        entry.source &&
        !bySource[entry.source]
      ) {
        bySource[entry.source] = entry;
      }
    }
    const additions = [];
    for (let i = 0; i < enabledSources.length; i++) {
      const cap = enabledSources[i];
      const sourceId = cap && typeof cap.source === "string" ? cap.source : "";
      if (!sourceId || existing[sourceId]) continue;
      const raw = bySource[sourceId];
      if (!raw) continue;
      if (raw.score === 0 && ZERO_IS_UNRATED[sourceId]) continue;
      const format = SOURCE_FORMATS[sourceId];
      if (!format) continue;
      const display = formatScore(raw.score, format);
      if (display === null) continue;
      const name = cap.name || format.name;
      if (!name) continue;
      existing[sourceId] = true;
      additions.push({
        source: sourceId,
        name,
        score: raw.score,
        display,
      });
    }
    return additions.length > 0 ? item.ratings.concat(additions) : null;
  }

  function getRequestMethod(input, init) {
    if (init && typeof init.method === "string" && init.method) {
      return init.method.toUpperCase();
    }
    if (input && typeof input === "object" && typeof input.method === "string" && input.method) {
      return input.method.toUpperCase();
    }
    return "GET";
  }

  function resolveSameOriginUrl(input, origin, baseHref) {
    let rawUrl = "";
    if (typeof input === "string") {
      rawUrl = input;
    } else if (input && typeof input === "object") {
      if (typeof input.url === "string") {
        rawUrl = input.url;
      } else if (typeof input.href === "string") {
        rawUrl = input.href;
      } else {
        return null;
      }
    } else {
      return null;
    }
    let parsed;
    try {
      parsed = new URL(rawUrl, baseHref || origin);
    } catch (_) {
      return null;
    }
    if (parsed.origin !== origin) {
      return null;
    }
    return parsed;
  }

  function snapshotRequestOptions(input, init) {
    const headers = { accept: "application/json" };
    const raw =
      init && init.headers !== undefined
        ? init.headers
        : input && typeof input === "object" && input.headers !== undefined
          ? input.headers
          : null;

    function maybeAdd(key, value) {
      if (typeof key !== "string" || value === undefined || value === null) return;
      const lower = key.toLowerCase();
      if (FORWARD_HEADER_RE.test(lower)) {
        headers[lower] = String(value);
      }
    }

    if (raw && typeof raw === "object") {
      if (Array.isArray(raw)) {
        for (let i = 0; i < raw.length; i++) {
          const pair = raw[i];
          if (Array.isArray(pair) && pair.length >= 2) {
            maybeAdd(pair[0], pair[1]);
          }
        }
      } else if (typeof raw.forEach === "function") {
        raw.forEach((value, key) => maybeAdd(key, value));
      } else {
        const keys = Object.keys(raw);
        for (let i = 0; i < keys.length; i++) {
          maybeAdd(keys[i], raw[keys[i]]);
        }
      }
    }

    const reqCredentials =
      (init && typeof init.credentials === "string" && init.credentials) ||
      (input && typeof input === "object" && typeof input.credentials === "string" && input.credentials) ||
      "";
    // Preserve explicit "omit" so we never escalate credentials on the follow-up lookup.
    const credentials = reqCredentials === "omit" ? "omit" : "same-origin";

    return { credentials, headers };
  }

  function isLikelyJsonResponse(response) {
    if (!response || response.status !== 200 || typeof response.clone !== "function") {
      return false;
    }
    const ct =
      response.headers && typeof response.headers.get === "function"
        ? response.headers.get("content-type")
        : "";
    if (ct && !/(?:json|^text\/plain\b)/i.test(ct.trim())) {
      return false;
    }
    return true;
  }

  function buildJsonResponse(originalResponse, bodyObject) {
    const headers = new Headers(originalResponse.headers);
    headers.delete("content-length");
    headers.delete("content-encoding");
    if (!headers.has("content-type")) {
      headers.set("content-type", "application/json; charset=utf-8");
    }
    return new Response(JSON.stringify(bodyObject), {
      status: originalResponse.status,
      statusText: originalResponse.statusText,
      headers,
    });
  }

  function cancelBody(response) {
    try {
      if (response && response.body && typeof response.body.cancel === "function") {
        Promise.resolve(response.body.cancel()).catch(() => {});
      }
    } catch (_) {
      // Ignore stream cancel errors.
    }
  }

  function isValidOrigin(origin) {
    return typeof origin === "string" && Boolean(origin) && origin !== "null";
  }

  function getFetchScope() {
    const scope =
      typeof window !== "undefined"
        ? window
        : typeof globalThis !== "undefined"
          ? globalThis
          : null;
    if (
      !scope ||
      typeof scope.fetch !== "function" ||
      typeof URL !== "function" ||
      typeof Response !== "function" ||
      typeof Headers !== "function" ||
      !scope.location ||
      !isValidOrigin(scope.location.origin)
    ) {
      return null;
    }
    return scope;
  }

  function createCapabilitiesCache(scope, origFetch) {
    let cached = null;
    let inFlight = null;
    let generation = 0;

    function getCached() {
      if (!cached) return null;
      if (Date.now() >= cached.expiresAt) {
        cached = null;
        return null;
      }
      return cached.sources;
    }

    function cacheCapabilitiesIfCurrent(data, gen) {
      const parsed = parseCapabilitiesPayload(data);
      if (parsed !== null && gen === generation) {
        cached = {
          sources: parsed,
          expiresAt: Date.now() + CAPABILITIES_TTL_MS,
        };
      }
      return parsed;
    }

    function invalidate() {
      generation += 1;
      cached = null;
      inFlight = null;
    }

    function settleInFlight(shared, resolve, result) {
      if (!shared) return;
      if (inFlight === shared) {
        inFlight = null;
      }
      resolve(result);
    }

    function ensure(reqOpts, origin) {
      const hit = getCached();
      if (hit !== null) {
        return Promise.resolve(hit);
      }
      if (inFlight) {
        return inFlight;
      }
      const gen = generation;
      let settled = false;
      let promise = null;
      const run = async () => {
        try {
          const res = await origFetch.call(scope, origin + CAPABILITIES_PATH, {
            method: "GET",
            credentials: reqOpts.credentials,
            redirect: "manual",
            headers: reqOpts.headers,
          });
          if (!res || res.status !== 200) {
            cancelBody(res);
            return null;
          }
          return cacheCapabilitiesIfCurrent(await res.json(), gen);
        } catch (_) {
          return null;
        } finally {
          settled = true;
          if (inFlight === promise) {
            inFlight = null;
          }
        }
      };
      promise = run();
      if (!settled) {
        inFlight = promise;
      }
      return promise;
    }

    function observe(reqPromise) {
      const gen = generation;
      let resolveInFlight = null;
      const shared = !inFlight
        ? new Promise((resolve) => {
            resolveInFlight = resolve;
          })
        : null;
      if (shared) {
        inFlight = shared;
      }
      return Promise.resolve(reqPromise).then(
        async (response) => {
          let parsed = null;
          try {
            if (isLikelyJsonResponse(response)) {
              parsed = cacheCapabilitiesIfCurrent(await response.clone().json(), gen);
            }
          } catch (_) {
            // Fail open: leave original response untouched.
          } finally {
            settleInFlight(shared, resolveInFlight, parsed);
          }
          return response;
        },
        (err) => {
          settleInFlight(shared, resolveInFlight, null);
          throw err;
        }
      );
    }

    return { invalidate, ensure, observe };
  }

  async function expandItemDetailResponse(reqPromise, reqOpts, origin, capabilities) {
    const response = await reqPromise;
    try {
      if (!isLikelyJsonResponse(response)) {
        return response;
      }
      const item = await response.clone().json();
      if (!canExpandItem(item)) {
        return response;
      }
      const enabledSources = await capabilities.ensure(reqOpts, origin);
      const expanded = buildExpandedRatings(item, enabledSources);
      if (!expanded) {
        return response;
      }
      const patched = buildJsonResponse(response, Object.assign({}, item, { ratings: expanded }));
      cancelBody(response);
      return patched;
    } catch (_) {
      return response;
    }
  }

  function installFetchWrapper() {
    const scope = getFetchScope();
    if (!scope) {
      return;
    }

    const origFetch = scope.fetch;
    const capabilities = createCapabilitiesCache(scope, origFetch);

    try {
      scope.fetch = function siloRatingLogosFetch(input, init) {
        const origin = scope.location && scope.location.origin;
        if (!isValidOrigin(origin)) {
          return origFetch.apply(scope, arguments);
        }

        let method;
        let url;
        try {
          method = getRequestMethod(input, init);
          url = resolveSameOriginUrl(input, origin, scope.location.href);
        } catch (_) {
          return origFetch.apply(scope, arguments);
        }

        if (!url) {
          return origFetch.apply(scope, arguments);
        }

        if (method !== "GET") {
          if (url.pathname.startsWith(ADMIN_PATH_PREFIX)) {
            capabilities.invalidate();
            const reqPromise = origFetch.apply(scope, arguments);
            if (reqPromise && typeof reqPromise.then === "function") {
              reqPromise.then(capabilities.invalidate, capabilities.invalidate);
            }
            return reqPromise;
          }
          return origFetch.apply(scope, arguments);
        }

        if (url.pathname === CAPABILITIES_PATH) {
          return capabilities.observe(origFetch.apply(scope, arguments));
        }

        if (ITEM_DETAIL_RE.test(url.pathname)) {
          let reqOpts;
          try {
            reqOpts = snapshotRequestOptions(input, init);
          } catch (_) {
            return origFetch.apply(scope, arguments);
          }
          return expandItemDetailResponse(
            origFetch.apply(scope, arguments),
            reqOpts,
            origin,
            capabilities
          );
        }

        return origFetch.apply(scope, arguments);
      };
    } catch (_) {
      // Fail open if window.fetch is non-writable.
    }
  }

  function parseNumber(text, requirePercent) {
    if (!text) return null;
    const trimmed = text.trim().replace(",", ".");
    const pattern = requirePercent ? /^(\d+(?:\.\d+)?)\s*%$/ : /^(\d+(?:\.\d+)?)$/;
    const match = trimmed.match(pattern);
    if (!match) return null;
    const value = Number(match[1]);
    return Number.isFinite(value) ? value : null;
  }

  function scoreTier(sourceId, scoreText) {
    const rule = TIER_RULES[sourceId];
    if (!rule) return "";
    const value = parseNumber(scoreText, rule.percent);
    if (value === null || value < 0 || value > rule.max) return "";
    for (let i = 0; i < rule.tiers.length; i++) {
      if (value >= rule.tiers[i][0]) return rule.tiers[i][1];
    }
    return "";
  }

  function isSpanElement(el) {
    return Boolean(el && el.nodeType === 1 && el.tagName === "SPAN");
  }

  function isNowrapSpan(el) {
    return isSpanElement(el) && Boolean(el.classList && el.classList.contains("whitespace-nowrap"));
  }

  function isCandidateWrapper(el) {
    return isSpanElement(el) && (el.hasAttribute("data-srl-source") || isNowrapSpan(el));
  }

  function clearAttrs(el) {
    if (el.hasAttribute("data-srl-source")) el.removeAttribute("data-srl-source");
    if (el.hasAttribute("data-srl-tier")) el.removeAttribute("data-srl-tier");
    if (el.hasAttribute("data-srl-size")) el.removeAttribute("data-srl-size");
  }

  function setAttr(el, name, value) {
    if (value) {
      if (el.getAttribute(name) !== value) el.setAttribute(name, value);
    } else if (el.hasAttribute(name)) {
      el.removeAttribute(name);
    }
  }

  function addCandidateWrappers(el, out) {
    if (!el || el.nodeType !== 1) return;
    if (isCandidateWrapper(el)) out.add(el);
    if (isCandidateWrapper(el.parentElement)) out.add(el.parentElement);
  }

  function syncEntry(el) {
    if (!el || el.nodeType !== 1) return;
    if (!isNowrapSpan(el)) {
      clearAttrs(el);
      return;
    }
    const children = el.children;
    if (!children || children.length !== 2) {
      clearAttrs(el);
      return;
    }
    const markEl = children[0];
    const scoreEl = children[1];
    if (
      markEl.tagName !== "SPAN" ||
      scoreEl.tagName !== "SPAN" ||
      !scoreEl.classList ||
      !scoreEl.classList.contains("tabular-nums")
    ) {
      clearAttrs(el);
      return;
    }
    const markName = (markEl.textContent || "").trim();
    const sourceId = MARKS[markName] || "";
    if (!sourceId) {
      clearAttrs(el);
      return;
    }
    const size =
      (markEl.classList && markEl.classList.contains("text-xs")) ||
      scoreEl.classList.contains("text-sm")
        ? "sm"
        : "md";
    const tier = scoreTier(sourceId, scoreEl.textContent || "");
    setAttr(el, "data-srl-source", sourceId);
    setAttr(el, "data-srl-size", size);
    setAttr(el, "data-srl-tier", tier);
  }

  function collectSubtreeWrappers(node, out) {
    if (!node || node.nodeType !== 1) return;
    if (isCandidateWrapper(node)) out.add(node);
    if (typeof node.querySelectorAll === "function") {
      const matches = node.querySelectorAll("span.whitespace-nowrap");
      for (let i = 0; i < matches.length; i++) {
        out.add(matches[i]);
      }
    }
  }

  function handleMutations(mutations) {
    const dirty = new Set();
    for (let i = 0; i < mutations.length; i++) {
      const m = mutations[i];
      if (m.type === "characterData") {
        addCandidateWrappers(m.target && m.target.parentElement, dirty);
      } else if (m.type === "attributes") {
        addCandidateWrappers(m.target, dirty);
      } else if (m.type === "childList") {
        addCandidateWrappers(m.target, dirty);
        for (let j = 0; j < m.addedNodes.length; j++) {
          collectSubtreeWrappers(m.addedNodes[j], dirty);
        }
      }
    }
    dirty.forEach(syncEntry);
  }

  function injectStyle() {
    if (document.getElementById(STYLE_ID)) return;
    const container = document.head || document.documentElement;
    if (!container) return;
    const style = document.createElement("style");
    style.id = STYLE_ID;
    style.textContent = embeddedCss();
    container.appendChild(style);
  }

  function start() {
    injectStyle();
    const root = document.body || document.documentElement;
    if (!root) return;
    const initial = new Set();
    collectSubtreeWrappers(root, initial);
    initial.forEach(syncEntry);
    if (typeof MutationObserver === "function") {
      const observer = new MutationObserver(handleMutations);
      observer.observe(root, {
        childList: true,
        subtree: true,
        characterData: true,
        attributes: true,
        attributeFilter: ["class"],
      });
    }
  }

  installFetchWrapper();

  if (document.documentElement) {
    injectStyle();
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", start, { once: true });
  } else {
    start();
  }

  // --- Embedded CSS & SVG logos (generated by extras/build.py) ---
  function embeddedCss() {
    return __CSS_LINES_JSON__.join("\n");
  }
})();
