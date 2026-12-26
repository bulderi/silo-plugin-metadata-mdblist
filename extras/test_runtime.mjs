import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const EXTRAS_DIR = path.dirname(fileURLToPath(import.meta.url));
const SCRIPT_PATH = path.join(EXTRAS_DIR, "silo-rating-logos.js");
const SCRIPT_SOURCE = fs.readFileSync(SCRIPT_PATH, "utf8");

/** Minimal DOM + MutationObserver + Fetch harness to test the emitted browser script verbatim. */
function createDom({
  readyState = "complete",
  hasHead = true,
  fetchImpl = null,
  origin = "https://silo.example.com",
  href = null,
  initialNow = 1_700_000_000_000,
} = {}) {
  const observers = [];

  function notify(record) {
    for (const obs of observers) {
      obs._deliver(record);
    }
  }

  class TextNode {
    constructor(data) {
      this.nodeType = 3;
      this._data = String(data);
      this.parentElement = null;
    }
    get data() {
      return this._data;
    }
    set data(val) {
      this._data = String(val);
      notify({ type: "characterData", target: this, addedNodes: [] });
    }
    get textContent() {
      return this._data;
    }
  }

  class ClassList {
    constructor(el) {
      this._el = el;
    }
    _tokens() {
      const raw = this._el._attrs.get("class") || "";
      return raw.trim() ? raw.trim().split(/\s+/) : [];
    }
    contains(token) {
      return this._tokens().includes(token);
    }
    add(...tokens) {
      const set = new Set(this._tokens());
      for (const t of tokens) set.add(t);
      this._el.setAttribute("class", [...set].join(" "));
    }
    remove(...tokens) {
      const set = new Set(this._tokens());
      for (const t of tokens) set.delete(t);
      this._el.setAttribute("class", [...set].join(" "));
    }
  }

  class Element {
    constructor(tagName) {
      this.nodeType = 1;
      this.tagName = tagName.toUpperCase();
      this._attrs = new Map();
      this._childNodes = [];
      this.parentElement = null;
      this.classList = new ClassList(this);
    }
    get isConnected() {
      let cur = this;
      while (cur.parentElement) cur = cur.parentElement;
      return cur === documentElement;
    }
    get id() {
      return this._attrs.get("id") || "";
    }
    set id(val) {
      this.setAttribute("id", String(val));
    }
    get children() {
      return this._childNodes.filter((n) => n.nodeType === 1);
    }
    get childNodes() {
      return [...this._childNodes];
    }
    get textContent() {
      return this._childNodes.map((n) => n.textContent).join("");
    }
    set textContent(val) {
      this._childNodes = [];
      if (val !== "") {
        const text = new TextNode(val);
        text.parentElement = this;
        this._childNodes.push(text);
      }
      notify({ type: "childList", target: this, addedNodes: [] });
    }
    hasAttribute(name) {
      return this._attrs.has(name);
    }
    getAttribute(name) {
      return this._attrs.has(name) ? this._attrs.get(name) : null;
    }
    setAttribute(name, value) {
      this._attrs.set(name, String(value));
      notify({ type: "attributes", target: this, attributeName: name, addedNodes: [] });
    }
    removeAttribute(name) {
      this._attrs.delete(name);
      notify({ type: "attributes", target: this, attributeName: name, addedNodes: [] });
    }
    appendChild(node) {
      node.parentElement = this;
      this._childNodes.push(node);
      notify({ type: "childList", target: this, addedNodes: [node] });
      return node;
    }
    insertBefore(node, refNode) {
      node.parentElement = this;
      const idx = refNode ? this._childNodes.indexOf(refNode) : -1;
      if (idx === -1) {
        this._childNodes.push(node);
      } else {
        this._childNodes.splice(idx, 0, node);
      }
      notify({ type: "childList", target: this, addedNodes: [node] });
      return node;
    }
    removeChild(node) {
      const idx = this._childNodes.indexOf(node);
      if (idx === -1) throw new Error("NotFoundError: child not found");
      this._childNodes.splice(idx, 1);
      node.parentElement = null;
      notify({ type: "childList", target: this, addedNodes: [] });
      return node;
    }
    querySelectorAll(selector) {
      if (selector !== "span.whitespace-nowrap") {
        throw new Error(`Unsupported test selector: ${selector}`);
      }
      const out = [];
      const walk = (el) => {
        for (const child of el.children) {
          if (child.tagName === "SPAN" && child.classList.contains("whitespace-nowrap")) {
            out.push(child);
          }
          walk(child);
        }
      };
      walk(this);
      return out;
    }
  }

  class MockMutationObserver {
    constructor(cb) {
      this._cb = cb;
      this._root = null;
      this._opts = null;
    }
    observe(root, opts) {
      this._root = root;
      this._opts = opts;
      observers.push(this);
    }
    _contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this._root) return true;
        cur = cur.parentElement;
      }
      return false;
    }
    _deliver(record) {
      if (!this._root || !this._contains(record.target)) return;
      if (record.type === "childList" && !this._opts.childList) return;
      if (record.type === "characterData" && !this._opts.characterData) return;
      if (record.type === "attributes") {
        if (!this._opts.attributes) return;
        if (
          this._opts.attributeFilter &&
          !this._opts.attributeFilter.includes(record.attributeName)
        ) {
          return;
        }
      }
      this._cb([record]);
    }
  }

  const documentElement = new Element("html");
  const head = new Element("head");
  const body = new Element("body");
  if (hasHead) {
    documentElement.appendChild(head);
  }
  if (readyState !== "loading") {
    documentElement.appendChild(body);
  }

  const listeners = new Map();
  const document = {
    documentElement,
    head: hasHead ? head : null,
    body: readyState === "loading" ? null : body,
    readyState,
    createElement: (tag) => new Element(tag),
    createTextNode: (data) => new TextNode(data),
    getElementById(id) {
      const find = (el) => {
        if (el.id === id) return el;
        for (const child of el.children) {
          const hit = find(child);
          if (hit) return hit;
        }
        return null;
      };
      return find(documentElement);
    },
    addEventListener(event, fn) {
      if (!listeners.has(event)) listeners.set(event, []);
      listeners.get(event).push(fn);
    },
    _fireDOMContentLoaded() {
      document.readyState = "interactive";
      if (!document.body) {
        documentElement.appendChild(body);
        document.body = body;
      }
      for (const fn of listeners.get("DOMContentLoaded") || []) {
        fn();
      }
      listeners.delete("DOMContentLoaded");
    },
  };

  function makeRatingEntry(name, score, { size = "md", isTmdb = false } = {}) {
    const wrapper = document.createElement("span");
    wrapper.setAttribute("class", "inline-flex items-center gap-1.5 whitespace-nowrap");

    let markEl;
    if (isTmdb) {
      markEl = document.createElement("img");
      markEl.setAttribute("alt", "TMDB");
      markEl.setAttribute("class", size === "sm" ? "w-auto shrink-0 h-2" : "w-auto shrink-0 h-2.5");
    } else {
      markEl = document.createElement("span");
      markEl.setAttribute(
        "class",
        size === "sm" ? "font-medium tracking-tight text-xs" : "font-medium tracking-tight text-[0.8125rem]",
      );
      markEl.appendChild(document.createTextNode(name));
    }
    wrapper.appendChild(markEl);
    wrapper.appendChild(document.createTextNode(" "));

    const scoreEl = document.createElement("span");
    scoreEl.setAttribute(
      "class",
      size === "sm" ? "font-bold tabular-nums text-sm" : "font-bold tabular-nums text-[0.9375rem]",
    );
    scoreEl.appendChild(document.createTextNode(score));
    wrapper.appendChild(scoreEl);

    return { wrapper, markEl, scoreEl };
  }

  const forbiddenNetwork = () => {
    throw new Error("Rating logos script must never perform unsolicited network requests");
  };

  let nowMs = initialNow;
  class MockDate extends Date {
    static now() {
      return nowMs;
    }
  }

  const location = {
    origin,
    href: href || `${origin}/`,
  };

  const sandbox = {
    document,
    location,
    MutationObserver: MockMutationObserver,
    fetch: fetchImpl || forbiddenNetwork,
    URL,
    Response,
    Headers,
    Request,
    Date: MockDate,
    XMLHttpRequest: forbiddenNetwork,
    WebSocket: forbiddenNetwork,
    navigator: { sendBeacon: forbiddenNetwork },
    Set,
    Object,
    Number,
    Boolean,
  };
  const context = vm.createContext(sandbox);
  const vmWindow = vm.runInContext("globalThis.window = globalThis; globalThis", context);

  function runScript() {
    vm.runInContext(SCRIPT_SOURCE, context, { filename: SCRIPT_PATH });
  }

  return {
    document,
    body,
    head,
    window: vmWindow,
    location,
    advanceTime: (ms) => {
      nowMs += ms;
    },
    makeRatingEntry,
    runScript,
    observers,
  };
}

function assertUntagged(el) {
  assert.equal(el.getAttribute("data-srl-source"), null);
  assert.equal(el.getAttribute("data-srl-size"), null);
  assert.equal(el.getAttribute("data-srl-tier"), null);
}

test("tags all known rating sources with strict score tiers without mutating React nodes", () => {
  const { document, body, makeRatingEntry, runScript } = createDom();

  const cases = [
    ["IMDb", "8.1", "md", "imdb", "md", null],
    ["IMDb", "8.1", "sm", "imdb", "sm", null],
    ["Letterboxd", "4.0", "md", "letterboxd", "md", null],
    ["RT", "93%", "md", "rt_critic", "md", "fresh"],
    ["RT", "60%", "md", "rt_critic", "md", "fresh"],
    ["RT", "59%", "md", "rt_critic", "md", "rotten"],
    ["RT", "0%", "md", "rt_critic", "md", "rotten"],
    ["RT", "8.5", "md", "rt_critic", "md", null],
    ["RT", "105%", "md", "rt_critic", "md", null],
    ["RT", "—", "md", "rt_critic", "md", null],
    ["RT Audience", "88%", "md", "rt_audience", "md", "fresh"],
    ["RT Audience", "45%", "sm", "rt_audience", "sm", "rotten"],
    ["RT Audience", "90", "md", "rt_audience", "md", null],
    ["RT Audience", "N/A", "md", "rt_audience", "md", null],
    ["Metacritic", "87", "md", "metacritic", "md", "high"],
    ["Metacritic", "61", "md", "metacritic", "md", "high"],
    ["Metacritic", "60", "md", "metacritic", "md", "mid"],
    ["Metacritic", "40", "md", "metacritic", "md", "mid"],
    ["Metacritic", "39", "md", "metacritic", "md", "low"],
    ["Metacritic", "105", "md", "metacritic", "md", null],
    ["Metacritic", "87%", "md", "metacritic", "md", null],
    ["MC Users", "8.2", "md", "metacritic_user", "md", "high"],
    ["MC Users", "6.1", "md", "metacritic_user", "md", "high"],
    ["MC Users", "6.0", "md", "metacritic_user", "md", "mid"],
    ["MC Users", "7,5", "md", "metacritic_user", "md", "high"],
    ["MC Users", "4.0", "md", "metacritic_user", "md", "mid"],
    ["MC Users", "3.9", "sm", "metacritic_user", "sm", "low"],
    ["MC Users", "11.0", "md", "metacritic_user", "md", null],
    ["MC Users", "8.2%", "md", "metacritic_user", "md", null],
    ["Roger Ebert", "3.5", "md", "rogerebert", "md", null],
    ["Roger Ebert", "4.0", "sm", "rogerebert", "sm", null],
    ["MAL", "8.9", "md", "myanimelist", "md", null],
    ["MDBList", "86", "md", "mdblist", "md", null],
    ["AniList", "85%", "md", "anilist", "md", null],
    ["AniList", "87%", "sm", "anilist", "sm", null],
  ];

  const entries = cases.map(([name, score, size]) => {
    const entry = makeRatingEntry(name, score, { size });
    body.appendChild(entry.wrapper);
    return entry;
  });

  // Unmatched / unknown / TMDB / prototype-key entries must stay untouched.
  const tmdb = makeRatingEntry("TMDB", "7.6", { isTmdb: true });
  const unknown = makeRatingEntry("Unknown Critic", "3.5");
  const topCritics = makeRatingEntry("RT Top Critics", "95%");
  const imdbPro = makeRatingEntry("IMDb Pro", "9.0");
  const mcShort = makeRatingEntry("MC", "80");
  const anilistPartial = makeRatingEntry("AniList Manga", "85%");
  const protoKey = makeRatingEntry("toString", "8.0");
  for (const e of [tmdb, unknown, topCritics, imdbPro, mcShort, anilistPartial, protoKey]) {
    body.appendChild(e.wrapper);
  }

  runScript();
  // Loading twice must be idempotent (single <style> tag, single observer).
  runScript();

  const style = document.getElementById("silo-rating-logos-style");
  assert.ok(style, "injects style tag");
  assert.equal(
    document.head.children.filter((c) => c.id === "silo-rating-logos-style").length,
    1,
    "injects style tag only once",
  );

  cases.forEach(([name, score, _size, wantSource, wantSize, wantTier], i) => {
    const { wrapper, markEl, scoreEl } = entries[i];
    assert.equal(wrapper.getAttribute("data-srl-source"), wantSource, `${name} ${score} source`);
    assert.equal(wrapper.getAttribute("data-srl-size"), wantSize, `${name} ${score} size`);
    assert.equal(wrapper.getAttribute("data-srl-tier"), wantTier, `${name} ${score} tier`);
    // React's child spans and text nodes must remain untouched.
    assert.equal(wrapper.children.length, 2);
    assert.equal(markEl.textContent, name);
    assert.equal(scoreEl.textContent, score);
  });

  for (const untouched of [tmdb, unknown, topCritics, imdbPro, mcShort, anilistPartial, protoKey]) {
    assertUntagged(untouched.wrapper);
  }
});

test("reacts to dynamic mounts and reused React DOM nodes without leaving stale attributes", () => {
  const { document, body, makeRatingEntry, runScript } = createDom();
  runScript();

  // Mount a fresh rating entry after initialization (SPA navigation).
  const container = body.appendChild(makeRatingEntry("RT", "92%").wrapper);
  assert.equal(container.getAttribute("data-srl-source"), "rt_critic");
  assert.equal(container.getAttribute("data-srl-tier"), "fresh");
  assert.equal(container.getAttribute("data-srl-size"), "md");

  // React updates score text in place (characterData mutation): 92% -> 41% -> unparseable.
  const scoreTextNode = container.children[1].childNodes[0];
  scoreTextNode.data = "41%";
  assert.equal(container.getAttribute("data-srl-tier"), "rotten");

  // Replacing score text via textContent (childList mutation on scoreEl) also updates tier.
  container.children[1].textContent = "75%";
  assert.equal(container.getAttribute("data-srl-tier"), "fresh");

  container.children[1].childNodes[0].data = "—";
  assert.equal(container.getAttribute("data-srl-source"), "rt_critic");
  assert.equal(container.getAttribute("data-srl-tier"), null);

  // Even if a child span also carries whitespace-nowrap, mutations on it must still update the outer wrapper.
  container.children[0].classList.add("whitespace-nowrap");
  container.children[1].classList.add("whitespace-nowrap");
  container.children[1].childNodes[0].data = "85%";
  assert.equal(container.getAttribute("data-srl-tier"), "fresh");
  assert.equal(container.children[0].getAttribute("data-srl-source"), null);

  // React reuses the node for another logo source without tiers: RT -> Letterboxd.
  const markTextNode = container.children[0].childNodes[0];
  markTextNode.data = "Letterboxd";
  container.children[1].childNodes[0].data = "4.2";
  assert.equal(container.getAttribute("data-srl-source"), "letterboxd");
  assert.equal(container.getAttribute("data-srl-tier"), null);

  // React updates size classes on the reused node: md -> sm -> md.
  container.children[0].classList.remove("text-[0.8125rem]");
  container.children[0].classList.add("text-xs");
  assert.equal(container.getAttribute("data-srl-size"), "sm");

  container.children[0].classList.remove("text-xs");
  container.children[0].classList.add("text-[0.8125rem]");
  assert.equal(container.getAttribute("data-srl-size"), "md");

  // React reuses the node for an unmatched partial name: Letterboxd -> RT Top Critics.
  markTextNode.data = "RT Top Critics";
  assertUntagged(container);

  // Re-tag, then remove tabular-nums from score span: must clear all attributes.
  markTextNode.data = "IMDb";
  assert.equal(container.getAttribute("data-srl-source"), "imdb");
  container.children[1].classList.remove("tabular-nums");
  assertUntagged(container);

  // Restore tabular-nums, then swap mark <span> for TMDB <img>: must clear all attributes.
  container.children[1].classList.add("tabular-nums");
  assert.equal(container.getAttribute("data-srl-source"), "imdb");
  const oldMark = container.children[0];
  const tmdbImg = document.createElement("img");
  tmdbImg.setAttribute("alt", "TMDB");
  container.insertBefore(tmdbImg, oldMark);
  container.removeChild(oldMark);
  assertUntagged(container);

  // Re-create a tagged entry, then strip whitespace-nowrap from wrapper: must clear all attributes.
  const entry2 = body.appendChild(makeRatingEntry("MAL", "8.8").wrapper);
  assert.equal(entry2.getAttribute("data-srl-source"), "myanimelist");
  entry2.classList.remove("whitespace-nowrap");
  assertUntagged(entry2);
});

test("supports document-start userscript loading before head or body exists", () => {
  const { document, body, makeRatingEntry, runScript } = createDom({
    readyState: "loading",
    hasHead: false,
  });

  // Script runs at document-start before <head> or <body> exist; falls back to documentElement.
  runScript();
  const earlyStyle = document.getElementById("silo-rating-logos-style");
  assert.ok(earlyStyle, "injects style early onto documentElement");
  assert.equal(earlyStyle.parentElement, document.documentElement);

  const entry = makeRatingEntry("RT Audience", "78%");
  body.appendChild(entry.wrapper);
  assert.equal(entry.wrapper.getAttribute("data-srl-source"), null);

  // Once DOMContentLoaded fires, existing entries are tagged and observer starts.
  document._fireDOMContentLoaded();
  assert.equal(entry.wrapper.getAttribute("data-srl-source"), "rt_audience");
  assert.equal(entry.wrapper.getAttribute("data-srl-tier"), "fresh");

  // Subsequent SPA mounts are observed too.
  const later = makeRatingEntry("MAL", "8.4");
  body.appendChild(later.wrapper);
  assert.equal(later.wrapper.getAttribute("data-srl-source"), "myanimelist");
});

function jsonResponse(payload, { status = 200, statusText = "OK", headers = {} } = {}) {
  return new Response(JSON.stringify(payload), {
    status,
    statusText,
    headers: {
      "content-type": "application/json; charset=utf-8",
      ...headers,
    },
  });
}

const ALL_CAPABILITY_SOURCES = [
  { source: "imdb", name: "IMDb" },
  { source: "tmdb", name: "TMDB" },
  { source: "letterboxd", name: "Letterboxd" },
  { source: "rt_critic", name: "RT" },
  { source: "rt_audience", name: "RT Audience" },
  { source: "metacritic", name: "Metacritic" },
  { source: "metacritic_user", name: "MC Users" },
  { source: "rogerebert", name: "Roger Ebert" },
  { source: "myanimelist", name: "MAL" },
  { source: "mdblist", name: "MDBList" },
  { source: "anilist", name: "AniList" },
];

test("expands >3 ratings in capability order with exact Silo formatting and tags them via MutationObserver", async () => {
  const calls = [];
  const fetchImpl = async function (input, init) {
    const url = typeof input === "string" ? input : input.url || input.href;
    calls.push({ url, init, thisArg: this });
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      return jsonResponse({ state: "available", sources: ALL_CAPABILITY_SOURCES });
    }
    if (url.endsWith("/api/v2/catalog/items/movie-123")) {
      return jsonResponse(
        {
          id: "movie-123",
          title: "Jaws",
          ratings: [
            { source: "imdb", name: "IMDb", score: 81, display: "8.1" },
            { source: "tmdb", name: "TMDB", score: 76, display: "7.6" },
            { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
          ],
          // Deliberately out of order to prove output follows capabilities.sources order.
          rating_sources: [
            { source: "anilist", score: 87.3, votes: 25000 },
            { source: "mdblist", score: 86.6 },
            { source: "myanimelist", score: 89, votes: 12000 },
            { source: "rogerebert", score: 87.5 },
            { source: "metacritic_user", score: 60.4, votes: 420 },
            { source: "metacritic", score: 87, votes: 21 },
            { source: "rt_audience", score: 59.4, votes: 950000 },
            { source: "rt_critic", score: 93, votes: 102 },
            { source: "letterboxd", score: 80, votes: 876082 },
            { source: "tmdb", score: 76, votes: 10114 },
            { source: "imdb", score: 81, votes: 673852 },
          ],
        },
        {
          headers: {
            "content-length": "999",
            "content-encoding": "br",
            "x-silo-request": "req-1",
          },
        },
      );
    }
    throw new Error(`Unexpected fetch URL: ${url}`);
  };

  const { window, body, makeRatingEntry, runScript } = createDom({ fetchImpl });
  runScript();

  // Warm cache via Silo's own capabilities fetch; Silo's own response stays readable.
  const capRes = await window.fetch("/api/v2/capabilities/ratings");
  assert.equal(capRes.status, 200);
  const capJson = await capRes.json();
  assert.equal(capJson.sources.length, 11);

  // Fetch title detail: should reuse cached capabilities without a second capabilities call.
  const itemRes = await window.fetch("/api/v2/catalog/items/movie-123");
  assert.equal(itemRes.status, 200);
  assert.equal(itemRes.headers.get("content-length"), null, "drops stale content-length");
  assert.equal(itemRes.headers.get("content-encoding"), null, "drops stale content-encoding");
  assert.equal(itemRes.headers.get("x-silo-request"), "req-1", "preserves other headers");
  assert.match(itemRes.headers.get("content-type"), /application\/json/i);

  const item = await itemRes.json();
  assert.equal(item.id, "movie-123");
  assert.equal(item.title, "Jaws");
  assert.deepEqual(item.ratings, [
    { source: "imdb", name: "IMDb", score: 81, display: "8.1" },
    { source: "tmdb", name: "TMDB", score: 76, display: "7.6" },
    { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
    { source: "rt_critic", name: "RT", score: 93, display: "93%" },
    { source: "rt_audience", name: "RT Audience", score: 59.4, display: "59%" },
    { source: "metacritic", name: "Metacritic", score: 87, display: "87" },
    { source: "metacritic_user", name: "MC Users", score: 60.4, display: "6.0" },
    { source: "rogerebert", name: "Roger Ebert", score: 87.5, display: "3.5" },
    { source: "myanimelist", name: "MAL", score: 89, display: "8.9" },
    { source: "mdblist", name: "MDBList", score: 86.6, display: "87" },
    { source: "anilist", name: "AniList", score: 87.3, display: "87%" },
  ]);

  assert.equal(
    calls.filter((c) => c.url.includes("/api/v2/capabilities/ratings")).length,
    1,
    "reuses cached capabilities without an extra request",
  );
  assert.equal(calls[0].thisArg, window, "preserves window as fetch receiver");

  // Render every expanded rating entry as Silo's ScoreRow/RatingEntry does and
  // verify the MutationObserver seamlessly tags all logo sources and tiers.
  const rendered = item.ratings.map((r) => {
    const entry = makeRatingEntry(r.name, r.display, { isTmdb: r.source === "tmdb" });
    body.appendChild(entry.wrapper);
    return { rating: r, wrapper: entry.wrapper };
  });

  const expectedTags = {
    imdb: ["imdb", "md", null],
    tmdb: null,
    letterboxd: ["letterboxd", "md", null],
    rt_critic: ["rt_critic", "md", "fresh"],
    rt_audience: ["rt_audience", "md", "rotten"],
    metacritic: ["metacritic", "md", "high"],
    metacritic_user: ["metacritic_user", "md", "mid"],
    rogerebert: ["rogerebert", "md", null],
    myanimelist: ["myanimelist", "md", null],
    mdblist: ["mdblist", "md", null],
    anilist: ["anilist", "md", null],
  };

  for (const { rating, wrapper } of rendered) {
    const expected = expectedTags[rating.source];
    if (expected === null) {
      assertUntagged(wrapper);
      continue;
    }
    const [wantSource, wantSize, wantTier] = expected;
    assert.equal(wrapper.getAttribute("data-srl-source"), wantSource, `${rating.source} source`);
    assert.equal(wrapper.getAttribute("data-srl-size"), wantSize, `${rating.source} size`);
    assert.equal(wrapper.getAttribute("data-srl-tier"), wantTier, `${rating.source} tier`);
  }
});

test("formats scale 5/4/10/100/percent scores, drops invalid/out-of-range scores, and skips unknown sources", async () => {
  const fetchImpl = async (input) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      return jsonResponse({
        state: "available",
        sources: [
          { source: "imdb", name: "IMDb" },
          { source: "tmdb", name: "TMDB" },
          { source: "rt_critic", name: "RT" },
          { source: "letterboxd", name: "Letterboxd" },
          { source: "rogerebert", name: "Roger Ebert" },
          { source: "trakt", name: "Trakt" },
          { source: "myanimelist", name: "MAL" },
          { source: "metacritic", name: "Metacritic" },
          { source: "metacritic_user", name: "MC Users" },
          { source: "rt_audience", name: "RT Audience" },
          { source: "mdblist", name: "MDBList" },
          { source: "anilist", name: "AniList" },
        ],
      });
    }
    if (url.endsWith("/api/v2/catalog/items/flat-cols-1")) {
      return jsonResponse({
        id: "flat-cols-1",
        // IMDb and TMDB came from flat columns, so rating_sources has <= ratings.length rows.
        ratings: [
          { source: "imdb", name: "IMDb", score: 84, display: "8.4" },
          { source: "tmdb", name: "TMDB", score: 82, display: "8.2" },
          { source: "myanimelist", name: "MAL", score: 88, display: "8.8" },
        ],
        rating_sources: [
          { source: "myanimelist", score: 88 },
          { source: "anilist", score: 87.5 },
        ],
      });
    }
    return jsonResponse({
      id: "edge-1",
      ratings: [
        { source: "imdb", name: "IMDb", score: 80, display: "8.0" },
        { source: "tmdb", name: "TMDB", score: 75, display: "7.5" },
        { source: "rt_critic", name: "RT", score: 90, display: "90%" },
      ],
      rating_sources: [
        { source: "imdb", score: 80 },
        { source: "tmdb", score: 75 },
        { source: "rt_critic", score: 90 },
        { source: "letterboxd", score: 83 }, // 83 * 5 / 100 = 4.15 -> "4.2"
        { source: "rogerebert", score: 100 }, // 100 * 4 / 100 = 4.0 -> "4.0"
        { source: "trakt", score: 91 }, // unknown format -> skip
        { source: "myanimelist", score: -0.1 }, // < 0 -> drop
        { source: "metacritic", score: 100.1 }, // > 100 -> drop
        { source: "metacritic_user", score: null }, // non-number -> drop
        { source: "rt_audience", score: "88" }, // string -> drop
        { source: "mdblist", score: 0 }, // 0 is in [0, 100] -> "0"
        { source: "anilist", score: 87.5 }, // 87.5% -> "88%"
      ],
    });
  };

  const { window, runScript } = createDom({ fetchImpl });
  runScript();

  // Detached fetch call (without window receiver) still works without Illegal invocation.
  const detachedFetch = window.fetch;
  const res = await detachedFetch("/api/v2/catalog/items/edge-1");
  const item = await res.json();
  assert.deepEqual(item.ratings, [
    { source: "imdb", name: "IMDb", score: 80, display: "8.0" },
    { source: "tmdb", name: "TMDB", score: 75, display: "7.5" },
    { source: "rt_critic", name: "RT", score: 90, display: "90%" },
    { source: "letterboxd", name: "Letterboxd", score: 83, display: "4.2" },
    { source: "rogerebert", name: "Roger Ebert", score: 100, display: "4.0" },
    { source: "mdblist", name: "MDBList", score: 0, display: "0" },
    { source: "anilist", name: "AniList", score: 87.5, display: "88%" },
  ]);

  // Also expand when rating_sources has <= ratings.length rows (flat-column IMDb/TMDB).
  const flatRes = await window.fetch("/api/v2/catalog/items/flat-cols-1");
  assert.deepEqual((await flatRes.json()).ratings, [
    { source: "imdb", name: "IMDb", score: 84, display: "8.4" },
    { source: "tmdb", name: "TMDB", score: 82, display: "8.2" },
    { source: "myanimelist", name: "MAL", score: 88, display: "8.8" },
    { source: "anilist", name: "AniList", score: 87.5, display: "88%" },
  ]);

  // Also verify runtime-level NaN and Infinity scores are dropped if produced by response.json().
  const nanFetch = async (input) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      return jsonResponse({
        state: "available",
        sources: [
          { source: "letterboxd", name: "" }, // empty name falls back to SOURCE_FORMATS.letterboxd.name
          { source: "metacritic", name: "Metacritic" },
          { source: "mdblist", name: "MDBList" },
        ],
      });
    }
    const payload = {
      id: "nan-1",
      ratings: [{ source: "imdb", name: "IMDb", score: 80, display: "8.0" }],
      rating_sources: [
        { source: "imdb", score: 80 },
        { source: "letterboxd", score: 80 },
        { source: "metacritic", score: Number.NaN },
        { source: "mdblist", score: Number.POSITIVE_INFINITY },
      ],
    };
    return {
      status: 200,
      statusText: "OK",
      headers: new Headers({ "content-type": "application/json" }),
      clone() {
        return { json: async () => payload };
      },
    };
  };
  const nanDom = createDom({ fetchImpl: nanFetch });
  nanDom.runScript();
  const nanRes = await nanDom.window.fetch("/api/v2/catalog/items/nan-1");
  assert.deepEqual((await nanRes.json()).ratings, [
    { source: "imdb", name: "IMDb", score: 80, display: "8.0" },
    { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
  ]);
});

test("skips unrated 0 scores for built-in IMDb and TMDB while formatting 0 for other sources", async () => {
  const fetchImpl = async (input) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      return jsonResponse({
        state: "available",
        sources: [
          { source: "imdb", name: "IMDb" },
          { source: "tmdb", name: "TMDB" },
          { source: "letterboxd", name: "Letterboxd" },
          { source: "rt_critic", name: "RT" },
          { source: "metacritic", name: "Metacritic" },
        ],
      });
    }
    return jsonResponse({
      id: "zero-builtin-1",
      ratings: [{ source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" }],
      rating_sources: [
        { source: "imdb", score: 0 },
        { source: "tmdb", score: 0 },
        { source: "letterboxd", score: 80 },
        { source: "rt_critic", score: 0 },
        { source: "metacritic", score: 0 },
      ],
    });
  };

  const { window, runScript } = createDom({ fetchImpl });
  runScript();

  const res = await window.fetch("/api/v2/catalog/items/zero-builtin-1");
  assert.deepEqual((await res.json()).ratings, [
    { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
    { source: "rt_critic", name: "RT", score: 0, display: "0%" },
    { source: "metacritic", name: "Metacritic", score: 0, display: "0" },
  ]);
});

test("respects enabled capabilities for admins and leaves disabled rating_sources hidden", async () => {
  let capabilitiesSources = [
    { source: "letterboxd", name: "Letterboxd" },
    { source: "metacritic", name: "Metacritic" },
    { source: "rogerebert", name: "Roger Ebert" },
  ];

  let lastOriginalResponse = null;
  const fetchImpl = async (input) => {
    const url = typeof input === "string" ? input : input.url;
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      return jsonResponse({ state: "available", sources: capabilitiesSources });
    }
    lastOriginalResponse = jsonResponse({
      id: "admin-item",
      ratings: [
        { source: "imdb", name: "IMDb", score: 81, display: "8.1" },
        { source: "tmdb", name: "TMDB", score: 76, display: "7.6" },
        { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
      ],
      // Admin response contains every stored rating source, including disabled ones.
      rating_sources: [
        { source: "imdb", score: 81 },
        { source: "tmdb", score: 76 },
        { source: "letterboxd", score: 80 },
        { source: "rt_critic", score: 93 },
        { source: "rt_audience", score: 88 },
        { source: "metacritic", score: 87 },
        { source: "metacritic_user", score: 82 },
        { source: "rogerebert", score: 75 },
        { source: "myanimelist", score: 89 },
        { source: "mdblist", score: 86 },
      ],
    });
    return lastOriginalResponse;
  };

  const { window, runScript } = createDom({ fetchImpl });
  runScript();

  const res = await window.fetch("/api/v2/catalog/items/admin-item");
  const item = await res.json();
  assert.deepEqual(
    item.ratings.map((r) => [r.source, r.display]),
    [
      ["imdb", "8.1"],
      ["tmdb", "7.6"],
      ["letterboxd", "4.0"],
      ["metacritic", "87"],
      ["rogerebert", "3.0"],
    ],
  );

  // If admin disables everything except Letterboxd (already in the top 3),
  // return the exact original Response object untouched.
  capabilitiesSources = [{ source: "letterboxd", name: "Letterboxd" }];
  await window.fetch("/api/v2/admin/settings/ratings", { method: "PUT", body: "{}" });
  const untouched = await window.fetch("/api/v2/catalog/items/admin-item");
  assert.equal(untouched, lastOriginalResponse, "returns original Response when nothing to append");
  const untouchedJson = await untouched.json();
  assert.equal(untouchedJson.ratings.length, 3);
});

function deferred() {
  let resolve;
  const promise = new Promise((r) => {
    resolve = r;
  });
  return { promise, resolve };
}

function observableJsonResponse(payload, onCloneRead, opts = {}) {
  const res = jsonResponse(payload, opts);
  const origClone = res.clone.bind(res);
  res.clone = () => {
    const cloned = origClone();
    const origJson = cloned.json.bind(cloned);
    cloned.json = async () => {
      const value = await origJson();
      onCloneRead();
      return value;
    };
    return cloned;
  };
  return res;
}

test("deep-link capabilities fetch deduplicates concurrent calls, forwards auth headers, honors TTL, and invalidates on admin writes", async () => {
  let capCalls = [];
  let pendingCapResolve = null;
  let itemCloneGates = new Map();
  let currentEnabled = [
    { source: "letterboxd", name: "Letterboxd" },
    { source: "metacritic", name: "Metacritic" },
  ];

  const makeItemPayload = (id) => ({
    id,
    ratings: [
      { source: "imdb", name: "IMDb", score: 81, display: "8.1" },
      { source: "tmdb", name: "TMDB", score: 76, display: "7.6" },
      { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
    ],
    rating_sources: [
      { source: "imdb", score: 81 },
      { source: "tmdb", score: 76 },
      { source: "letterboxd", score: 80 },
      { source: "metacritic", score: 87 },
      { source: "myanimelist", score: 89 },
    ],
  });

  const fetchImpl = (input, init) => {
    const url = typeof input === "string" ? input : input.url || input.href;
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      capCalls.push({ url, init });
      if (pendingCapResolve) {
        return new Promise((resolve) => {
          pendingCapResolve(resolve);
        });
      }
      return Promise.resolve(jsonResponse({ state: "available", sources: currentEnabled }));
    }
    if (url.includes("/api/v2/admin/")) {
      return Promise.resolve(jsonResponse({ ok: true }));
    }
    const id = url.split("/").pop();
    const onCloneRead = itemCloneGates.get(id);
    if (onCloneRead) {
      itemCloneGates.delete(id);
      return Promise.resolve(observableJsonResponse(makeItemPayload(id), onCloneRead));
    }
    return Promise.resolve(jsonResponse(makeItemPayload(id)));
  };

  const { window, advanceTime, runScript } = createDom({
    fetchImpl,
    href: "https://silo.example.com/movies/item-1",
  });
  runScript();

  // Hold the first deep-link capabilities fetch open while two item requests arrive concurrently.
  const firstCapStarted = deferred();
  const item1Read = deferred();
  const item2Read = deferred();
  itemCloneGates.set("item-1", item1Read.resolve);
  itemCloneGates.set("item-2", item2Read.resolve);
  let releaseFirstCap;
  pendingCapResolve = (resolve) => {
    releaseFirstCap = () => resolve(jsonResponse({ state: "available", sources: currentEnabled }));
    firstCapStarted.resolve();
  };

  const p1 = window.fetch("/api/v2/catalog/items/item-1", {
    headers: {
      Authorization: "Bearer secret-jwt",
      "X-Profile-Id": "profile-42",
      "X-Profile-Token": "profile-tok-9",
      "X-Device-Id": "dev-123",
      "X-Silo-Device-Id": "silo-dev-456",
      "X-Silo-Client": "web",
      "X-Api-Key": "do-not-forward",
      "X-CSRF-Token": "do-not-forward",
      "X-User-Id": "do-not-forward",
      "If-None-Match": '"etag-item-1"',
      "X-Trace-Id": "do-not-forward",
    },
  });
  const p2 = window.fetch(
    new Request("https://silo.example.com/api/v2/catalog/items/item-2", {
      headers: { Authorization: "Bearer secret-jwt" },
    }),
  );

  // Wait deterministically until both item responses are parsed and the capabilities fetch is in flight.
  await Promise.all([firstCapStarted.promise, item1Read.promise, item2Read.promise]);
  await Promise.resolve();
  assert.equal(capCalls.length, 1, "deduplicates concurrent deep-link capabilities calls to 1");
  assert.equal(capCalls[0].url, "https://silo.example.com/api/v2/capabilities/ratings");
  assert.equal(capCalls[0].init.method, "GET");
  assert.equal(capCalls[0].init.credentials, "same-origin");
  assert.equal(capCalls[0].init.redirect, "manual");
  assert.deepEqual(
    { ...capCalls[0].init.headers },
    {
      accept: "application/json",
      authorization: "Bearer secret-jwt",
      "x-profile-id": "profile-42",
      "x-profile-token": "profile-tok-9",
      "x-device-id": "dev-123",
      "x-silo-device-id": "silo-dev-456",
      "x-silo-client": "web",
    },
  );

  pendingCapResolve = null;
  releaseFirstCap();
  const [r1, r2] = await Promise.all([p1, p2]);
  assert.deepEqual(
    (await r1.json()).ratings.map((r) => r.source),
    ["imdb", "tmdb", "letterboxd", "metacritic"],
  );
  assert.deepEqual(
    (await r2.json()).ratings.map((r) => r.source),
    ["imdb", "tmdb", "letterboxd", "metacritic"],
  );

  // Subsequent fetch within 60s TTL reuses cache without another capabilities request.
  advanceTime(59_000);
  const r3 = await window.fetch("/api/v2/catalog/items/item-3");
  assert.equal((await r3.json()).ratings.length, 4);
  assert.equal(capCalls.length, 1);

  // After 60s TTL expires, next item refreshes capabilities.
  advanceTime(2_000);
  const r4 = await window.fetch("/api/v2/catalog/items/item-4");
  assert.equal((await r4.json()).ratings.length, 4);
  assert.equal(capCalls.length, 2);

  // Admin settings write immediately invalidates cache so updated ratings show without waiting for TTL.
  currentEnabled = [
    { source: "letterboxd", name: "Letterboxd" },
    { source: "myanimelist", name: "MAL" },
  ];
  await window.fetch("/api/v2/admin/settings/ratings", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ enabled: ["letterboxd", "myanimelist"] }),
  });
  const r5 = await window.fetch("/api/v2/catalog/items/item-5");
  assert.equal(capCalls.length, 3);
  assert.deepEqual(
    (await r5.json()).ratings.map((r) => r.source),
    ["imdb", "tmdb", "letterboxd", "myanimelist"],
  );

  // Race guard: a capabilities fetch that started BEFORE an admin write must not repopulate cache.
  advanceTime(61_000);
  const staleCapStarted = deferred();
  let releaseStaleCap;
  pendingCapResolve = (resolve) => {
    releaseStaleCap = () =>
      resolve(
        jsonResponse({
          state: "available",
          sources: [{ source: "letterboxd", name: "Letterboxd" }],
        }),
      );
    staleCapStarted.resolve();
  };
  const staleCapPromise = window.fetch("/api/v2/capabilities/ratings");
  await staleCapStarted.promise;
  currentEnabled = [
    { source: "letterboxd", name: "Letterboxd" },
    { source: "metacritic", name: "Metacritic" },
    { source: "myanimelist", name: "MAL" },
  ];
  await window.fetch("/api/v2/admin/settings", { method: "PATCH", body: "{}" });
  pendingCapResolve = null;
  releaseStaleCap();
  await staleCapPromise;

  const r6 = await window.fetch("/api/v2/catalog/items/item-6");
  assert.deepEqual(
    (await r6.json()).ratings.map((r) => r.source),
    ["imdb", "tmdb", "letterboxd", "metacritic", "myanimelist"],
  );

  // Concurrent Silo capabilities fetch + item fetch deduplicate to a single capabilities request.
  advanceTime(61_000);
  const capCountBeforeConcurrent = capCalls.length;
  const siloCapStarted = deferred();
  const item7Read = deferred();
  itemCloneGates.set("item-7", item7Read.resolve);
  let releaseSiloCap;
  pendingCapResolve = (resolve) => {
    releaseSiloCap = () =>
      resolve(
        jsonResponse({
          state: "available",
          sources: [
            { source: "letterboxd", name: "Letterboxd" },
            { source: "metacritic", name: "Metacritic" },
          ],
        }),
      );
    siloCapStarted.resolve();
  };
  const siloCapReq = window.fetch("/api/v2/capabilities/ratings");
  const concurrentItemReq = window.fetch(
    new URL("/api/v2/catalog/items/item-7", "https://silo.example.com"),
    {
      headers: [
        ["Authorization", "Bearer tuple-tok"],
        ["X-Profile-Id", "p-9"],
      ],
    },
  );
  await Promise.all([siloCapStarted.promise, item7Read.promise]);
  await Promise.resolve();
  assert.equal(
    capCalls.length,
    capCountBeforeConcurrent + 1,
    "item fetch joins Silo's in-flight capabilities request instead of issuing a second one",
  );
  pendingCapResolve = null;
  releaseSiloCap();
  const [siloCapRes, concurrentItemRes] = await Promise.all([siloCapReq, concurrentItemReq]);
  assert.equal((await siloCapRes.json()).sources.length, 2);
  assert.deepEqual(
    (await concurrentItemRes.json()).ratings.map((r) => r.source),
    ["imdb", "tmdb", "letterboxd", "metacritic"],
  );

  // Headers instance + explicit credentials: "omit" are respected on deep-link fetch,
  // while non-Silo headers (such as X-Active-Profile or X-CSRF-Token) are dropped.
  advanceTime(61_000);
  const r8 = await window.fetch("/api/v2/catalog/items/item-8", {
    credentials: "omit",
    headers: new Headers({
      Authorization: "Bearer hdr-tok",
      "X-Profile-Token": "ptok-kids",
      "X-Device-Id": "dev-kids",
      "X-Active-Profile": "drop-me",
      "X-CSRF-Token": "drop-me",
      "If-Modified-Since": "Wed, 21 Oct 2015 07:28:00 GMT",
    }),
  });
  assert.equal((await r8.json()).ratings.length, 5);
  const hdrCapCall = capCalls[capCalls.length - 1];
  assert.equal(hdrCapCall.init.credentials, "omit");
  assert.deepEqual(
    { ...hdrCapCall.init.headers },
    {
      accept: "application/json",
      authorization: "Bearer hdr-tok",
      "x-profile-token": "ptok-kids",
      "x-device-id": "dev-kids",
    },
  );

  // Header tuple arrays also forward Silo session headers and drop unrelated headers.
  advanceTime(61_000);
  const r9 = await window.fetch("/api/v2/catalog/items/item-9", {
    headers: [
      ["Authorization", "Bearer tuple-tok"],
      ["X-Profile-Id", "p-9"],
      ["X-Silo-Device-Id", "sdev-9"],
      ["X-Api-Key", "skip-me"],
      ["X-Request-Id", "skip-me"],
    ],
  });
  assert.equal((await r9.json()).ratings.length, 5);
  const tupleCapCall = capCalls[capCalls.length - 1];
  assert.equal(tupleCapCall.init.credentials, "same-origin");
  assert.deepEqual(
    { ...tupleCapCall.init.headers },
    {
      accept: "application/json",
      authorization: "Bearer tuple-tok",
      "x-profile-id": "p-9",
      "x-silo-device-id": "sdev-9",
    },
  );
});

test("refreshes expired capabilities while the title loads instead of after it", async () => {
  const pendingItems = [];
  let capCalls = 0;
  const { window, advanceTime, runScript } = createDom({
    fetchImpl: (input) => {
      if (input.endsWith("/api/v2/capabilities/ratings")) {
        capCalls += 1;
        return Promise.resolve(jsonResponse({ state: "available", sources: ALL_CAPABILITY_SOURCES }));
      }
      const item = deferred();
      pendingItems.push(() =>
        item.resolve(
          jsonResponse({
            ratings: [{ source: "imdb", name: "IMDb", score: 81, display: "8.1" }],
            rating_sources: [
              { source: "imdb", score: 81 },
              { source: "metacritic", score: 87 },
            ],
          }),
        ),
      );
      return item.promise;
    },
  });
  runScript();

  const first = window.fetch("/api/v2/catalog/items/item-1");
  assert.equal(capCalls, 0, "a page that never needed capabilities does not ask early");
  pendingItems.shift()();
  assert.equal((await (await first).json()).ratings.length, 2);
  assert.equal(capCalls, 1);

  advanceTime(61_000);
  const second = window.fetch("/api/v2/catalog/items/item-2");
  assert.equal(capCalls, 2, "asks while the title is still loading");
  pendingItems.shift()();
  assert.equal((await (await second).json()).ratings.length, 2);
  assert.equal(capCalls, 2, "reuses that answer");
});

test("fails open on errors, non-JSON, cross-origin URLs, non-GET requests, and item sub-routes", async () => {
  let capFetches = 0;
  let capMode = "ok";
  const originals = new Map();

  const expandablePayload = {
    id: "123",
    ratings: [
      { source: "imdb", name: "IMDb", score: 81, display: "8.1" },
      { source: "tmdb", name: "TMDB", score: 76, display: "7.6" },
      { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
    ],
    rating_sources: [
      { source: "imdb", score: 81 },
      { source: "tmdb", score: 76 },
      { source: "letterboxd", score: 80 },
      { source: "metacritic", score: 87 },
    ],
  };

  const fetchImpl = async (input, init) => {
    const url = typeof input === "string" ? input : input.url || input.href;
    const method = (init && init.method) || (typeof input === "object" && input.method) || "GET";

    if (url.endsWith("/api/v2/capabilities/ratings")) {
      capFetches += 1;
      if (capMode === "throw") throw new Error("network down");
      if (capMode === "500") return new Response("boom", { status: 500 });
      if (capMode === "unavailable") {
        return jsonResponse({
          state: "unavailable",
          sources: [
            { source: "letterboxd", name: "Letterboxd" },
            { source: "metacritic", name: "Metacritic" },
          ],
        });
      }
      if (capMode === "loading") {
        return jsonResponse({
          state: "loading",
          sources: [
            { source: "letterboxd", name: "Letterboxd" },
            { source: "metacritic", name: "Metacritic" },
          ],
        });
      }
      if (capMode === "omitted-state") {
        return jsonResponse({
          sources: [
            { source: "letterboxd", name: "Letterboxd" },
            { source: "metacritic", name: "Metacritic" },
          ],
        });
      }
      if (capMode === "bad-json") {
        return new Response("<html>error</html>", {
          status: 200,
          headers: { "content-type": "text/html" },
        });
      }
      return jsonResponse({
        state: "available",
        sources: [
          { source: "letterboxd", name: "Letterboxd" },
          { source: "metacritic", name: "Metacritic" },
        ],
      });
    }

    let res;
    if (url.includes("/items/http-500")) {
      res = jsonResponse(expandablePayload, { status: 500, statusText: "Internal Server Error" });
    } else if (url.includes("/items/html-200")) {
      res = new Response("<!doctype html><html></html>", {
        status: 200,
        headers: { "content-type": "text/html; charset=utf-8" },
      });
    } else if (url.includes("/items/bad-json")) {
      res = new Response("{not valid json", {
        status: 200,
        headers: { "content-type": "application/json" },
      });
    } else if (url.includes("/items/no-extra")) {
      res = jsonResponse({
        id: "no-extra",
        ratings: expandablePayload.ratings,
        rating_sources: expandablePayload.rating_sources.slice(0, 3),
      });
    } else if (url.includes("/items/net-fail")) {
      throw new TypeError("Failed to fetch");
    } else {
      res = jsonResponse(expandablePayload);
    }
    originals.set(`${method}:${url}`, res);
    return res;
  };

  const { window, runScript } = createDom({ fetchImpl });
  runScript();

  // 1. Cross-origin requests (absolute & protocol-relative) pass straight through untouched.
  const crossAbs = await window.fetch("https://other.example/api/v2/catalog/items/123");
  assert.equal(crossAbs, originals.get("GET:https://other.example/api/v2/catalog/items/123"));
  const crossProto = await window.fetch("//other.example/api/v2/catalog/items/123");
  assert.equal(crossProto, originals.get("GET://other.example/api/v2/catalog/items/123"));

  // 2. Non-GET requests to catalog items pass straight through untouched.
  const postRes = await window.fetch("/api/v2/catalog/items/123", { method: "POST" });
  assert.equal(postRes, originals.get("POST:/api/v2/catalog/items/123"));
  const delRes = await window.fetch(
    new Request("https://silo.example.com/api/v2/catalog/items/123", { method: "DELETE" }),
  );
  assert.equal(delRes, originals.get("DELETE:https://silo.example.com/api/v2/catalog/items/123"));

  // 3. Sub-routes and non-matching paths pass straight through untouched.
  for (const path of [
    "/api/v2/catalog/items/123/stream",
    "/api/v2/catalog/items/123/episodes",
    "/api/v2/catalog/items/",
    "/api/v2/catalog/items",
    "/api/v2/home",
  ]) {
    const r = await window.fetch(path);
    assert.equal(r, originals.get(`GET:${path}`), `ignores ${path}`);
  }

  // 4. Non-200, HTML 200, malformed JSON, and non-expandable payloads fail open without fetching capabilities.
  const r500 = await window.fetch("/api/v2/catalog/items/http-500");
  assert.equal(r500, originals.get("GET:/api/v2/catalog/items/http-500"));

  const rHtml = await window.fetch("/api/v2/catalog/items/html-200");
  assert.equal(rHtml, originals.get("GET:/api/v2/catalog/items/html-200"));
  assert.equal(await rHtml.text(), "<!doctype html><html></html>");

  const rBadJson = await window.fetch("/api/v2/catalog/items/bad-json");
  assert.equal(rBadJson, originals.get("GET:/api/v2/catalog/items/bad-json"));
  assert.equal(await rBadJson.text(), "{not valid json");

  const rNoExtra = await window.fetch("/api/v2/catalog/items/no-extra");
  assert.equal(rNoExtra, originals.get("GET:/api/v2/catalog/items/no-extra"));

  assert.equal(capFetches, 0, "none of the ignored/invalid requests triggered a capabilities fetch");

  // 5. Network failure on item fetch propagates unchanged.
  await assert.rejects(() => window.fetch("/api/v2/catalog/items/net-fail"), /Failed to fetch/);

  // 6. Deep-link capabilities failures (including non-"available" state) fail open.
  for (const mode of ["throw", "500", "unavailable", "loading", "bad-json"]) {
    capMode = mode;
    const res = await window.fetch("/api/v2/catalog/items/123");
    assert.equal(res, originals.get("GET:/api/v2/catalog/items/123"), `fails open on capMode=${mode}`);
    assert.equal((await res.json()).ratings.length, 3);
  }

  // 7. Omitted `state` in capabilities payload is accepted and expands ratings.
  capMode = "omitted-state";
  const omittedStateRes = await window.fetch("/api/v2/catalog/items/123");
  assert.equal((await omittedStateRes.json()).ratings.length, 4);

  // Invalidate via same-origin admin write, then verify normal state="available" + cross-origin guard.
  await window.fetch("/api/v2/admin/settings", { method: "PUT" });
  capMode = "ok";
  const recovered = await window.fetch("/api/v2/catalog/items/123");
  assert.equal((await recovered.json()).ratings.length, 4);
  const countBeforeCrossAdmin = capFetches;
  await window.fetch("https://other.example/api/v2/admin/settings", { method: "PUT" });
  const stillCached = await window.fetch("/api/v2/catalog/items/123");
  assert.equal((await stillCached.json()).ratings.length, 4);
  assert.equal(capFetches, countBeforeCrossAdmin, "cross-origin admin PUT does not clear cache");
});

test("deep-link non-JSON capabilities response cancels its body without parsing JSON, and observed capabilities rejections propagate cleanly", async () => {
  let htmlJsonCalled = false;
  let htmlBodyCancelled = false;
  let mode = "html-200";
  const originals = new Map();

  const expandablePayload = {
    id: "html-cap-item",
    ratings: [
      { source: "imdb", name: "IMDb", score: 81, display: "8.1" },
      { source: "tmdb", name: "TMDB", score: 76, display: "7.6" },
      { source: "letterboxd", name: "Letterboxd", score: 80, display: "4.0" },
    ],
    rating_sources: [
      { source: "imdb", score: 81 },
      { source: "tmdb", score: 76 },
      { source: "letterboxd", score: 80 },
      { source: "metacritic", score: 87 },
    ],
  };

  let rejectObservedCap = null;
  const observedCapStarted = deferred();
  const itemDuringRejectRead = deferred();

  const fetchImpl = (input) => {
    const url = typeof input === "string" ? input : input.url || input.href;
    if (url.endsWith("/api/v2/capabilities/ratings")) {
      if (mode === "html-200") {
        return Promise.resolve({
          status: 200,
          headers: new Headers({ "content-type": "text/html; charset=utf-8" }),
          body: {
            cancel() {
              htmlBodyCancelled = true;
              return Promise.resolve();
            },
          },
          json() {
            htmlJsonCalled = true;
            return Promise.reject(new SyntaxError("unexpected HTML"));
          },
        });
      }
      return new Promise((_, reject) => {
        rejectObservedCap = () => reject(new TypeError("capabilities network down"));
        observedCapStarted.resolve();
      });
    }
    const res =
      mode === "reject-observed"
        ? observableJsonResponse(expandablePayload, itemDuringRejectRead.resolve)
        : jsonResponse(expandablePayload);
    originals.set(url, res);
    return Promise.resolve(res);
  };

  const { window, runScript } = createDom({ fetchImpl });
  runScript();

  const res = await window.fetch("/api/v2/catalog/items/html-cap-item");
  assert.equal(res, originals.get("/api/v2/catalog/items/html-cap-item"));
  assert.equal(htmlJsonCalled, false, "skips json() when deep-link capabilities returns text/html");
  assert.equal(htmlBodyCancelled, true, "cancels non-JSON deep-link capabilities body");

  // When Silo's capabilities fetch rejects while a concurrent item fetch joins it,
  // Silo receives the rejection and the item fetch fails open untouched.
  mode = "reject-observed";
  const capReq = window.fetch("/api/v2/capabilities/ratings");
  const itemReq = window.fetch("/api/v2/catalog/items/concurrent-reject");
  await Promise.all([observedCapStarted.promise, itemDuringRejectRead.promise]);
  await Promise.resolve();
  rejectObservedCap();
  await assert.rejects(() => capReq, /capabilities network down/);
  const fallbackItemRes = await itemReq;
  assert.equal(fallbackItemRes, originals.get("/api/v2/catalog/items/concurrent-reject"));
  assert.equal((await fallbackItemRes.json()).ratings.length, 3);
});

/** Mounts a title page's rating row the way Silo's DetailHero and ScoreRow nest it. */
function mountScoreRow(dom, ratings, { factsClass = "detail-hero-facts" } = {}) {
  const div = (cls) => {
    const el = dom.document.createElement("div");
    el.setAttribute("class", cls);
    return el;
  };
  const facts = div(factsClass);
  const block = div("mb-4");
  const row = div("text-primary flex flex-wrap");
  const entries = ratings.map(({ name, display }) => {
    const entry = dom.makeRatingEntry(name, display, { isTmdb: name === "TMDB" });
    const item = dom.document.createElement("span");
    item.setAttribute("class", "inline-flex items-center gap-1.5");
    item.appendChild(entry.wrapper);
    row.appendChild(item);
    return { ...entry, item };
  });
  block.appendChild(row);
  facts.appendChild(block);
  dom.body.appendChild(facts);
  return { facts, block, row, entries, votes: () => entries.map((e) => e.wrapper.getAttribute("data-srl-votes")) };
}

function titleFetch(titles) {
  return async (url) => {
    const { pathname } = new URL(url, "https://silo.example.com");
    const id = decodeURIComponent(pathname.split("/").pop());
    return Response.json(titles[id] ?? { state: "available", sources: [] });
  };
}

const rating = (source, name, display) => ({ source, name, display, score: 70 });

test("titles the rating row Reception and shows each score's own vote count", async () => {
  const titles = {
    "movie-1": {
      type: "movie",
      ratings: [rating("imdb", "IMDb", "7.7"), rating("tmdb", "TMDB", "7.9"), rating("rt_critic", "RT", "81%")],
      rating_sources: [
        { source: "imdb", score: 77, votes: 978949 },
        { source: "tmdb", score: 79, votes: 1 },
        { source: "rt_critic", score: 81, votes: 196 },
      ],
    },
    // The same IMDb score as movie-1, and no count for TMDB.
    "movie-2": {
      type: "movie",
      ratings: [rating("imdb", "IMDb", "7.7"), rating("tmdb", "TMDB", "7.9"), rating("rt_critic", "RT", "81%")],
      rating_sources: [{ source: "imdb", score: 77, votes: 12 }, { source: "tmdb", score: 79 }],
    },
  };
  const dom = createDom({ href: "https://silo.example.com/item/movie-1?libraryId=1", fetchImpl: titleFetch(titles) });
  dom.runScript();
  await dom.window.fetch("/api/v2/catalog/items/movie-1?library_id=1");
  const page = mountScoreRow(dom, titles["movie-1"].ratings);

  assert.equal(page.block.getAttribute("data-srl-reception"), "Reception");
  assert.deepEqual(page.entries.map((e) => e.wrapper.getAttribute("data-srl-entry")), ["imdb", "tmdb", "rt_critic"]);
  assert.deepEqual(page.votes(), ["978.9K votes", "1 vote", "196 reviews"]);
  assert.equal(page.entries[0].wrapper.textContent, "IMDb 7.7");

  // React can keep the row's nodes when the next title has the same scores.
  dom.location.href = "https://silo.example.com/item/movie-2";
  await dom.window.fetch("/api/v2/catalog/items/movie-2");
  dom.body.appendChild(dom.document.createElement("div"));
  assert.deepEqual(page.votes(), ["12 votes", null, null]);

  // A count never stands beside a score it does not belong to.
  page.entries[0].scoreEl.childNodes[0].data = "5.0";
  assert.deepEqual(page.votes(), [null, null, null]);
});

test("keeps a series' votes on its season addresses", async () => {
  const titles = {
    "series-1": { type: "series", ratings: [rating("imdb", "IMDb", "6.8")], rating_sources: [{ source: "imdb", score: 68, votes: 435 }] },
    "season-1": { type: "season", series_id: "series-1", ratings: [] },
  };
  const dom = createDom({ href: "https://silo.example.com/item/series-1", fetchImpl: titleFetch(titles) });
  dom.runScript();
  await dom.window.fetch("/api/v2/catalog/items/series-1");
  const page = mountScoreRow(dom, titles["series-1"].ratings);
  assert.deepEqual(page.votes(), ["435 votes"]);

  // Silo opens a season it already knows without loading it.
  dom.location.href = "https://silo.example.com/item/season-1";
  dom.body.appendChild(dom.document.createElement("div"));
  assert.deepEqual(page.votes(), ["435 votes"]);

  // A reload on the season's address loads the season, then its series.
  await dom.window.fetch("/api/v2/catalog/items/season-1");
  const reloaded = mountScoreRow(dom, titles["series-1"].ratings);
  assert.deepEqual(reloaded.votes(), ["435 votes"]);
});

test("shows new counts after a refetch that leaves the scores alone", async () => {
  const titles = {
    "movie-1": { type: "movie", ratings: [rating("imdb", "IMDb", "7.7")], rating_sources: [{ source: "imdb", score: 77 }] },
  };
  const dom = createDom({ href: "https://silo.example.com/item/movie-1", fetchImpl: titleFetch(titles) });
  dom.runScript();
  await dom.window.fetch("/api/v2/catalog/items/movie-1");
  const page = mountScoreRow(dom, titles["movie-1"].ratings);
  assert.deepEqual(page.votes(), [null]);

  titles["movie-1"].rating_sources[0].votes = 120;
  await dom.window.fetch("/api/v2/catalog/items/movie-1");
  assert.deepEqual(page.votes(), ["120 votes"]);
});

test("takes the heading away with the ratings", async () => {
  const titles = { "movie-1": { type: "movie", ratings: [rating("imdb", "IMDb", "7.7")] } };
  const dom = createDom({ href: "https://silo.example.com/item/movie-1", fetchImpl: titleFetch(titles) });
  dom.runScript();
  await dom.window.fetch("/api/v2/catalog/items/movie-1");
  const page = mountScoreRow(dom, titles["movie-1"].ratings);
  assert.equal(page.block.getAttribute("data-srl-reception"), "Reception");

  page.block.removeChild(page.row);
  assert.equal(page.block.getAttribute("data-srl-reception"), null);
});

test("leaves rating rows alone on every page but a library movie's or series'", async () => {
  const ratings = [rating("imdb", "IMDb", "7.7")];
  const titles = { "movie-1": { type: "movie", ratings }, "episode-1": { type: "episode", ratings } };
  for (const [path, factsClass] of [
    ["/item/movie-1", "home-hero"],
    ["/item/episode-1", "detail-hero-facts"],
    ["/title/movie/603", "detail-hero-facts"],
  ]) {
    const dom = createDom({ href: `https://silo.example.com${path}`, fetchImpl: titleFetch(titles) });
    dom.runScript();
    for (const id of Object.keys(titles)) await dom.window.fetch(`/api/v2/catalog/items/${id}`);
    const page = mountScoreRow(dom, ratings, { factsClass });
    assert.equal(page.block.getAttribute("data-srl-reception"), null, path);
    assert.equal(page.entries[0].wrapper.getAttribute("data-srl-entry"), null, path);
  }
});
