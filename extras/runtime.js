(() => {
  "use strict";

  const STYLE_ID = "silo-rating-logos-style";
  const GUARD_KEY = "__siloRatingLogosInstalled";

  if (typeof document === "undefined" || document[GUARD_KEY]) {
    return;
  }
  document[GUARD_KEY] = true;

  const RATING_SOURCES = Object.assign(Object.create(null), __RATING_SOURCES_JSON__);

  // The titles loaded on this page, for the Reception block:
  // item ID -> { type, votes: { mark name -> { display, votes } }, sameAs: item ID }.
  const loadedTitles = new Map();
  let onTitleLoaded = () => {};

  function decodeSegment(segment) {
    try {
      return decodeURIComponent(segment);
    } catch (_) {
      return segment;
    }
  }

  function installRatingExpander(catalog) {
    const CAPABILITIES_PATH = "/api/v2/capabilities/ratings";
    const ITEM_DETAIL_RE = /^\/api\/v2\/catalog\/items\/[^/]+$/;
    const ADMIN_PATH_PREFIX = "/api/v2/admin/";
    const CAPABILITIES_TTL_MS = 60 * 1000;
    const FORWARD_HEADER_RE =
      /^(?:authorization|x-profile-(?:id|token)|x-device-id|x-silo-[a-z0-9-]+)$/i;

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

    const scope = getFetchScope();
    if (!scope) {
      return;
    }

    const origFetch = scope.fetch;

    function formatScore(score, source) {
      if (typeof score !== "number" || !Number.isFinite(score) || score < 0 || score > 100) {
        return null;
      }
      if (!source || typeof source.scale !== "number" || !Number.isFinite(source.scale) || source.scale <= 0) {
        return null;
      }
      if (source.percent) {
        return String(Math.round(score)) + "%";
      }
      const value = (score * source.scale) / 100;
      if (source.scale <= 10) {
        return (Math.round(value * 10) / 10).toFixed(1);
      }
      return String(Math.round(value));
    }

    function entrySourceId(entry) {
      return entry && typeof entry === "object" && typeof entry.source === "string"
        ? entry.source
        : "";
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
        const sourceId = entrySourceId(entry);
        if (!sourceId) continue;
        sources.push({
          source: sourceId,
          name: typeof entry.name === "string" ? entry.name : "",
        });
      }
      return sources;
    }

    function collectExistingSources(ratings) {
      const existing = Object.create(null);
      for (let i = 0; i < ratings.length; i++) {
        const sourceId = entrySourceId(ratings[i]);
        if (sourceId) {
          existing[sourceId] = true;
        }
      }
      return existing;
    }

    function canExpandItem(item) {
      if (
        !item ||
        typeof item !== "object" ||
        !Array.isArray(item.ratings) ||
        !Array.isArray(item.rating_sources) ||
        item.rating_sources.length === 0
      ) {
        return false;
      }
      const existing = collectExistingSources(item.ratings);
      for (let i = 0; i < item.rating_sources.length; i++) {
        const sourceId = entrySourceId(item.rating_sources[i]);
        if (sourceId && !existing[sourceId] && catalog[sourceId]) {
          return true;
        }
      }
      return false;
    }

    function buildExpandedRatings(item, enabledSources) {
      if (!Array.isArray(enabledSources) || enabledSources.length === 0) {
        return null;
      }
      const existing = collectExistingSources(item.ratings);
      const bySource = Object.create(null);
      for (let i = 0; i < item.rating_sources.length; i++) {
        const entry = item.rating_sources[i];
        const sourceId = entrySourceId(entry);
        if (sourceId && !bySource[sourceId]) {
          bySource[sourceId] = entry;
        }
      }
      const additions = [];
      for (let i = 0; i < enabledSources.length; i++) {
        const cap = enabledSources[i];
        const sourceId = entrySourceId(cap);
        if (!sourceId || existing[sourceId]) continue;
        const raw = bySource[sourceId];
        if (!raw) continue;
        const source = catalog[sourceId];
        if (!source) continue;
        if (raw.score === 0 && source.zeroIsUnrated) continue;
        const display = formatScore(raw.score, source);
        if (display === null) continue;
        const name = cap.name || source.name;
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

    function isLikelyJsonResponse(response, requireClone) {
      if (!response || response.status !== 200) {
        return false;
      }
      if (requireClone && typeof response.clone !== "function") {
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

    async function readCapabilitiesJson(response, shouldClone) {
      if (!isLikelyJsonResponse(response, shouldClone)) {
        if (!shouldClone) {
          cancelBody(response);
        }
        return null;
      }
      const target = shouldClone ? response.clone() : response;
      return parseCapabilitiesPayload(await target.json());
    }

    function createCapabilitiesCache() {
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

      function invalidate() {
        generation += 1;
        cached = null;
        inFlight = null;
      }

      function trackInFlight(work) {
        const gen = generation;
        const tracked = (async () => {
          try {
            const parsed = await work();
            if (parsed !== null && gen === generation) {
              cached = {
                sources: parsed,
                expiresAt: Date.now() + CAPABILITIES_TTL_MS,
              };
            }
            return parsed;
          } catch (_) {
            return null;
          }
        })();
        if (!inFlight) {
          inFlight = tracked;
          tracked.finally(() => {
            if (inFlight === tracked) {
              inFlight = null;
            }
          });
        }
        return tracked;
      }

      function ensure(reqOpts, origin) {
        const hit = getCached();
        if (hit !== null) {
          return Promise.resolve(hit);
        }
        if (inFlight) {
          return inFlight;
        }
        return trackInFlight(async () => {
          const res = await origFetch.call(scope, origin + CAPABILITIES_PATH, {
            method: "GET",
            credentials: reqOpts.credentials,
            redirect: "manual",
            headers: reqOpts.headers,
          });
          return readCapabilitiesJson(res, false);
        });
      }

      // A page that has expanded ratings before will need fresh capabilities
      // again, so replace an expired answer while the item itself loads.
      function refreshExpired(reqOpts, origin) {
        if (cached && getCached() === null) {
          ensure(reqOpts, origin);
        }
      }

      function observe(reqPromise) {
        const settledReq = Promise.resolve(reqPromise);
        const tracked = trackInFlight(async () => {
          const response = await settledReq;
          return readCapabilitiesJson(response, true);
        });
        return settledReq.then(async (response) => {
          await tracked;
          return response;
        });
      }

      return { invalidate, ensure, refreshExpired, observe };
    }

    const capabilities = createCapabilitiesCache();

    function rememberTitle(itemId, item, ratings) {
      if (!item || typeof item !== "object" || !Array.isArray(ratings)) return;
      const votesBySource = Object.create(null);
      const sources = Array.isArray(item.rating_sources) ? item.rating_sources : [];
      for (let i = 0; i < sources.length; i++) {
        const sourceId = entrySourceId(sources[i]);
        if (sourceId && Number.isSafeInteger(sources[i].votes) && sources[i].votes > 0) {
          votesBySource[sourceId] = sources[i].votes;
        }
      }
      const votes = Object.create(null);
      for (let i = 0; i < ratings.length; i++) {
        const count = votesBySource[entrySourceId(ratings[i])];
        if (count) votes[ratings[i].name] = { display: ratings[i].display, votes: count };
      }
      // A season's page shows its series' ratings.
      const sameAs = item.type === "season" && typeof item.series_id === "string" ? item.series_id : "";
      loadedTitles.set(itemId, { type: item.type, votes, sameAs });
      onTitleLoaded();
    }

    async function expandItemDetailResponse(reqPromise, reqOpts, origin, itemId) {
      const response = await reqPromise;
      try {
        if (!isLikelyJsonResponse(response, true)) {
          return response;
        }
        const item = await response.clone().json();
        if (!canExpandItem(item)) {
          rememberTitle(itemId, item, item && item.ratings);
          return response;
        }
        const enabledSources = await capabilities.ensure(reqOpts, origin);
        const expanded = buildExpandedRatings(item, enabledSources);
        rememberTitle(itemId, item, expanded || item.ratings);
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

    function classifyRequest(input, init) {
      const origin = scope.location && scope.location.origin;
      if (!isValidOrigin(origin)) {
        return null;
      }
      let method;
      let url;
      try {
        method = getRequestMethod(input, init);
        url = resolveSameOriginUrl(input, origin, scope.location.href);
      } catch (_) {
        return null;
      }
      if (!url) {
        return null;
      }
      if (method !== "GET") {
        return url.pathname.startsWith(ADMIN_PATH_PREFIX) ? { kind: "admin-write" } : null;
      }
      if (url.pathname === CAPABILITIES_PATH) {
        return { kind: "capabilities" };
      }
      if (ITEM_DETAIL_RE.test(url.pathname)) {
        try {
          return {
            kind: "item-detail",
            origin,
            itemId: decodeSegment(url.pathname.split("/").pop()),
            reqOpts: snapshotRequestOptions(input, init),
          };
        } catch (_) {
          return null;
        }
      }
      return null;
    }

    try {
      scope.fetch = function siloRatingLogosFetch(input, init) {
        const action = classifyRequest(input, init);
        if (action && action.kind === "admin-write") {
          capabilities.invalidate();
        }
        const reqPromise = origFetch.apply(scope, arguments);
        if (!action) {
          return reqPromise;
        }
        if (action.kind === "admin-write") {
          if (reqPromise && typeof reqPromise.then === "function") {
            reqPromise.then(capabilities.invalidate, capabilities.invalidate);
          }
          return reqPromise;
        }
        if (action.kind === "capabilities") {
          return capabilities.observe(reqPromise);
        }
        capabilities.refreshExpired(action.reqOpts, action.origin);
        return expandItemDetailResponse(
          reqPromise,
          action.reqOpts,
          action.origin,
          action.itemId,
        );
      };
    } catch (_) {
      // Fail open if window.fetch is non-writable.
    }
  }

  function installLogoObserver(catalog) {
    const marksByName = Object.create(null);
    const sourcesByName = Object.create(null);
    // Rating row -> the block around it that carries the heading.
    const receptionRows = new Map();
    const votesShownFor = new WeakMap();
    const sourceIds = Object.keys(catalog);
    for (let i = 0; i < sourceIds.length; i++) {
      const id = sourceIds[i];
      sourcesByName[catalog[id].name] = id;
      if (catalog[id].logo && catalog[id].name) {
        marksByName[catalog[id].name] = id;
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
      const source = catalog[sourceId];
      if (!source || !source.tiers) return "";
      const value = parseNumber(scoreText, Boolean(source.percent));
      if (value === null || value < 0 || value > source.scale) return "";
      for (let i = 0; i < source.tiers.length; i++) {
        if (value >= source.tiers[i][0]) return source.tiers[i][1];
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
      const sourceId = marksByName[markName] || "";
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

    // The entries of a title page's rating row, or null when el is not one.
    function receptionEntries(el) {
      const facts = el.parentElement && el.parentElement.parentElement;
      if (!facts || !facts.classList || !facts.classList.contains("detail-hero-facts")) return null;
      const entries = [];
      for (let i = 0; i < el.children.length; i++) {
        const item = el.children[i];
        if (!isSpanElement(item) || item.children.length !== 1) return null;
        const entry = item.children[0];
        if (!isNowrapSpan(entry) || entry.children.length !== 2) return null;
        const score = entry.children[1];
        if (!isSpanElement(score) || !score.classList.contains("tabular-nums")) return null;
        entries.push(entry);
      }
      return entries.length > 0 ? entries : null;
    }

    // The loaded title the address names, or null for any other page.
    function currentTitle() {
      let match = null;
      try {
        match = new URL(location.href).pathname.match(/\/item\/([^/]+)\/?$/);
      } catch (_) {
        // No usable address.
      }
      const title = match && loadedTitles.get(decodeSegment(match[1]));
      return (title && title.sameAs ? loadedTitles.get(title.sameAs) : title) || null;
    }

    function votesLabel(count, critics) {
      let text = String(count);
      try {
        const lang = document.documentElement.getAttribute("lang") || undefined;
        text = count.toLocaleString(lang, { notation: "compact", maximumFractionDigits: 1 });
      } catch (_) {
        // An unknown language tag: keep the plain number.
      }
      const noun = critics ? "review" : "vote";
      return text + " " + noun + (count === 1 ? "" : "s");
    }

    function clearReception(row) {
      // React keeps the block when the next title has no ratings and drops only
      // the row, so the heading comes off the block that was marked.
      const block = receptionRows.get(row);
      if (!block) return;
      receptionRows.delete(row);
      block.removeAttribute("data-srl-reception");
      for (let i = 0; i < row.children.length; i++) {
        const entry = row.children[i].children[0];
        if (!entry) continue;
        entry.removeAttribute("data-srl-entry");
        entry.removeAttribute("data-srl-votes");
      }
    }

    function syncReception(row) {
      const entries = row.isConnected ? receptionEntries(row) : null;
      const title = currentTitle();
      // Picking a season on a series page changes the address but neither the
      // ratings nor, for a season Silo already knows, loads anything. So an
      // unknown address keeps a block that is there and never starts one.
      const wanted = title ? title.type === "movie" || title.type === "series" : receptionRows.has(row);
      if (!entries || !wanted) {
        clearReception(row);
        return;
      }
      receptionRows.set(row, row.parentElement);
      setAttr(row.parentElement, "data-srl-reception", "Reception");
      const votes = title && title.votes;
      for (let i = 0; i < entries.length; i++) {
        const entry = entries[i];
        const mark = entry.children[0];
        const name = (mark.getAttribute("alt") || mark.textContent || "").trim();
        const display = (entry.children[1].textContent || "").trim();
        const sourceId = sourcesByName[name] || "";
        const source = catalog[sourceId];
        if (entry.getAttribute("data-srl-entry") !== sourceId) {
          entry.setAttribute("data-srl-entry", sourceId);
        }
        // Votes show only beside the score they were counted for.
        const known = votes && votes[name];
        if (known && known.display === display) {
          setAttr(entry, "data-srl-votes", votesLabel(known.votes, Boolean(source && source.critics)));
          votesShownFor.set(entry, name + " " + display);
        } else if (votes || votesShownFor.get(entry) !== name + " " + display) {
          setAttr(entry, "data-srl-votes", "");
        }
      }
    }

    function syncReceptionRows(dirty) {
      const rows = new Set(receptionRows.keys());
      dirty.forEach((entry) => {
        const row = entry.parentElement && entry.parentElement.parentElement;
        if (row && receptionEntries(row)) rows.add(row);
      });
      rows.forEach(syncReception);
    }

    // A refetch can bring new counts for scores that stay the same, which
    // changes nothing on the page for the observer to see.
    onTitleLoaded = () => syncReceptionRows(new Set());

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
      syncReceptionRows(dirty);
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
      syncReceptionRows(initial);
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

    if (document.documentElement) {
      injectStyle();
    }
    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", start, { once: true });
    } else {
      start();
    }
  }

  installRatingExpander(RATING_SOURCES);
  installLogoObserver(RATING_SOURCES);

  // --- Embedded CSS & SVG logos (generated by extras/build.py) ---
  function embeddedCss() {
    return __CSS_LINES_JSON__.join("\n");
  }
})();
