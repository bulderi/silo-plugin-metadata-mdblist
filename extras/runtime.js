(() => {
  "use strict";

  const STYLE_ID = "silo-rating-logos-style";
  const GUARD_KEY = "__siloRatingLogosInstalled";

  if (document[GUARD_KEY]) {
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
    const CAPABILITIES_TTL_MS = 60 * 1000;
    const CAPABILITIES_TIMEOUT_MS = 5 * 1000;

    const origFetch = window.fetch;

    function formatScore(score, source) {
      if (source.percent) {
        return Math.round(score) + "%";
      }
      const value = (score * source.scale) / 100;
      return source.scale <= 10 ? (Math.round(value * 10) / 10).toFixed(1) : String(Math.round(value));
    }

    // Stored scores Silo left out of the title page's list and this script can format.
    function hiddenScores(item) {
      const shown = new Set(item.ratings.map((rating) => rating.source));
      const hidden = new Map();
      for (const { source, score } of item.rating_sources || []) {
        const inRange = typeof score === "number" && score >= 0 && score <= 100;
        if (inRange && catalog[source] && !shown.has(source) && !(score === 0 && catalog[source].zeroIsUnrated)) {
          hidden.set(source, score);
        }
      }
      return hidden;
    }

    let cached = null;

    // Shared by concurrent titles and kept for a minute; a failure is not kept.
    function enabledSources(headers) {
      if (!cached || Date.now() >= cached.expiresAt) {
        const entry = { expiresAt: Date.now() + CAPABILITIES_TTL_MS };
        entry.sources = origFetch
          .call(window, location.origin + CAPABILITIES_PATH, {
            method: "GET",
            headers,
            redirect: "error",
            signal: AbortSignal.timeout(CAPABILITIES_TIMEOUT_MS),
          })
          .then((response) => (response.ok ? response.json() : Promise.reject(response.status)))
          .then((capability) => (capability.state === "available" ? capability.sources : []))
          .catch(() => {
            if (cached === entry) cached = null;
            return [];
          });
        cached = entry;
      }
      return cached.sources;
    }

    function rememberTitle(itemId, item, ratings) {
      const counts = new Map((item.rating_sources || []).map(({ source, votes }) => [source, votes]));
      const votes = Object.create(null);
      for (const { source, name, display } of ratings) {
        const count = counts.get(source);
        if (count > 0) votes[name] = { display, votes: count };
      }
      // A season's page shows its series' ratings.
      loadedTitles.set(itemId, { type: item.type, votes, sameAs: item.type === "season" ? item.series_id : "" });
      onTitleLoaded();
    }

    async function expandItemDetailResponse(reqPromise, headers, itemId) {
      const response = await reqPromise;
      try {
        if (response.status !== 200) return response;
        const item = await response.clone().json();
        const hidden = hiddenScores(item);
        const enabled = hidden.size > 0 ? await enabledSources(headers) : [];
        const additions = enabled
          .filter(({ source }) => hidden.has(source))
          .map(({ source, name }) => {
            const score = hidden.get(source);
            return { source, name, score, display: formatScore(score, catalog[source]) };
          });
        const ratings = item.ratings.concat(additions);
        rememberTitle(itemId, item, ratings);
        if (additions.length === 0) return response;
        return new Response(JSON.stringify({ ...item, ratings }), {
          status: response.status,
          statusText: response.statusText,
          headers: response.headers,
        });
      } catch (_) {
        return response;
      }
    }

    // Reads every form fetch accepts: a string, a URL, or a Request, with or without init.
    function classifyRequest(input, init) {
      const method = ((init && init.method) || input.method || "GET").toUpperCase();
      const url = new URL(input.url || input, location.href);
      if (method !== "GET" || url.origin !== location.origin) {
        return null;
      }
      if (!ITEM_DETAIL_RE.test(url.pathname)) return null;
      return {
        headers: (init && init.headers) || input.headers,
        itemId: decodeSegment(url.pathname.split("/").pop()),
      };
    }

    window.fetch = function siloRatingLogosFetch(input, init) {
      let action = null;
      try {
        action = classifyRequest(input, init);
      } catch (_) {
        // Let fetch report input it cannot read.
      }
      const reqPromise = origFetch.apply(window, arguments);
      if (!action) {
        return reqPromise;
      }
      // A page that has expanded ratings before will need fresh capabilities
      // again, so replace an expired answer while the item itself loads.
      if (cached) enabledSources(action.headers);
      return expandItemDetailResponse(reqPromise, action.headers, action.itemId);
    };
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
      if (catalog[id].logo) {
        marksByName[catalog[id].name] = id;
      }
    }

    function scoreTier(sourceId, scoreText) {
      const source = catalog[sourceId];
      if (!source || !source.tiers) return "";
      const value = parseFloat(scoreText.replace(",", "."));
      for (let i = 0; i < source.tiers.length; i++) {
        if (value >= source.tiers[i][0]) return source.tiers[i][1];
      }
      return "";
    }

    function isWrapper(el) {
      return Boolean(el) && el.tagName === "SPAN" && el.classList.contains("whitespace-nowrap");
    }

    function setAttr(el, name, value) {
      if (value) {
        if (el.getAttribute(name) !== value) el.setAttribute(name, value);
      } else if (el.hasAttribute(name)) {
        el.removeAttribute(name);
      }
    }

    function addWrappers(el, out) {
      if (isWrapper(el)) out.add(el);
      if (el && isWrapper(el.parentElement)) out.add(el.parentElement);
    }

    function syncEntry(el) {
      const [markEl, scoreEl] = el.children;
      const isEntry =
        el.children.length === 2 &&
        markEl.tagName === "SPAN" &&
        scoreEl.tagName === "SPAN" &&
        scoreEl.classList.contains("tabular-nums");
      let sourceId = isEntry ? marksByName[markEl.textContent.trim()] : "";
      const tier = sourceId && scoreTier(sourceId, scoreEl.textContent);
      if (sourceId && catalog[sourceId].tiers && !tier) sourceId = "";
      setAttr(el, "data-srl-source", sourceId);
      setAttr(el, "data-srl-size", sourceId && (scoreEl.classList.contains("text-sm") ? "sm" : "md"));
      setAttr(el, "data-srl-tier", tier);
    }

    // The entries of a title page's rating row, or null when el is not one.
    function receptionEntries(el) {
      const facts = el.parentElement && el.parentElement.parentElement;
      if (!facts || !facts.classList.contains("detail-hero-facts")) return null;
      const entries = [];
      for (const item of el.children) {
        const entry = item.children[0];
        const score = entry && entry.children[1];
        if (!isWrapper(entry) || !score || !score.classList.contains("tabular-nums")) return null;
        entries.push(entry);
      }
      return entries.length > 0 ? entries : null;
    }

    // The loaded title the address names, or null for any other page.
    function currentTitle() {
      const match = new URL(location.href).pathname.match(/\/item\/([^/]+)\/?$/);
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
        const name = (mark.getAttribute("alt") || mark.textContent).trim();
        const display = entry.children[1].textContent.trim();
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
      if (node.nodeType !== 1) return;
      if (isWrapper(node)) out.add(node);
      const matches = node.querySelectorAll("span.whitespace-nowrap");
      for (let i = 0; i < matches.length; i++) {
        out.add(matches[i]);
      }
    }

    function handleMutations(mutations) {
      const dirty = new Set();
      for (let i = 0; i < mutations.length; i++) {
        const m = mutations[i];
        if (m.type === "characterData") {
          addWrappers(m.target.parentElement, dirty);
        } else {
          addWrappers(m.target, dirty);
          for (let j = 0; j < m.addedNodes.length; j++) {
            collectSubtreeWrappers(m.addedNodes[j], dirty);
          }
        }
      }
      dirty.forEach(syncEntry);
      syncReceptionRows(dirty);
    }

    function start() {
      const style = document.createElement("style");
      style.id = STYLE_ID;
      style.textContent = embeddedCss();
      document.head.appendChild(style);
      const root = document.body;
      const initial = new Set();
      collectSubtreeWrappers(root, initial);
      initial.forEach(syncEntry);
      syncReceptionRows(initial);
      const observer = new MutationObserver(handleMutations);
      observer.observe(root, {
        childList: true,
        subtree: true,
        characterData: true,
      });
    }

    if (document.readyState === "loading") {
      document.addEventListener("DOMContentLoaded", start, { once: true });
    } else {
      start();
    }
  }

  // Logos first: they must not depend on window.fetch being writable.
  installLogoObserver(RATING_SOURCES);
  installRatingExpander(RATING_SOURCES);

  // --- Embedded CSS & SVG logos (generated by extras/build.py) ---
  function embeddedCss() {
    return __CSS_LINES_JSON__.join("\n");
  }
})();
