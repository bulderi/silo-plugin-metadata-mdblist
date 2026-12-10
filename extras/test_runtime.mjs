import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const EXTRAS_DIR = path.dirname(fileURLToPath(import.meta.url));
const SCRIPT_PATH = path.join(EXTRAS_DIR, "silo-rating-logos.js");
const SCRIPT_SOURCE = fs.readFileSync(SCRIPT_PATH, "utf8");

/** Minimal DOM + MutationObserver harness to test the emitted browser script verbatim. */
function createDom({ readyState = "complete", hasHead = true } = {}) {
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
    throw new Error("Rating logos script must never perform network requests");
  };

  const context = vm.createContext({
    document,
    MutationObserver: MockMutationObserver,
    fetch: forbiddenNetwork,
    XMLHttpRequest: forbiddenNetwork,
    WebSocket: forbiddenNetwork,
    navigator: { sendBeacon: forbiddenNetwork },
    Set,
    Object,
    Number,
    Boolean,
  });

  function runScript() {
    vm.runInContext(SCRIPT_SOURCE, context, { filename: SCRIPT_PATH });
  }

  return { document, body, head, makeRatingEntry, runScript, observers };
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
    ["MAL", "8.9", "md", "myanimelist", "md", null],
    ["MDBList", "86", "md", "mdblist", "md", null],
  ];

  const entries = cases.map(([name, score, size]) => {
    const entry = makeRatingEntry(name, score, { size });
    body.appendChild(entry.wrapper);
    return entry;
  });

  // Unmatched / text-only / TMDB / prototype-key entries must stay untouched.
  const tmdb = makeRatingEntry("TMDB", "7.6", { isTmdb: true });
  const ebert = makeRatingEntry("Roger Ebert", "3.5");
  const topCritics = makeRatingEntry("RT Top Critics", "95%");
  const imdbPro = makeRatingEntry("IMDb Pro", "9.0");
  const mcShort = makeRatingEntry("MC", "80");
  const protoKey = makeRatingEntry("toString", "8.0");
  for (const e of [tmdb, ebert, topCritics, imdbPro, mcShort, protoKey]) {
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

  for (const untouched of [tmdb, ebert, topCritics, imdbPro, mcShort, protoKey]) {
    assert.equal(untouched.wrapper.getAttribute("data-srl-source"), null);
    assert.equal(untouched.wrapper.getAttribute("data-srl-size"), null);
    assert.equal(untouched.wrapper.getAttribute("data-srl-tier"), null);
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

  // React reuses the node for a text-only source: Letterboxd -> Roger Ebert.
  markTextNode.data = "Roger Ebert";
  assert.equal(container.getAttribute("data-srl-source"), null);
  assert.equal(container.getAttribute("data-srl-size"), null);
  assert.equal(container.getAttribute("data-srl-tier"), null);

  // Re-tag, then remove tabular-nums from score span: must clear all attributes.
  markTextNode.data = "IMDb";
  assert.equal(container.getAttribute("data-srl-source"), "imdb");
  container.children[1].classList.remove("tabular-nums");
  assert.equal(container.getAttribute("data-srl-source"), null);
  assert.equal(container.getAttribute("data-srl-size"), null);
  assert.equal(container.getAttribute("data-srl-tier"), null);

  // Restore tabular-nums, then swap mark <span> for TMDB <img>: must clear all attributes.
  container.children[1].classList.add("tabular-nums");
  assert.equal(container.getAttribute("data-srl-source"), "imdb");
  const oldMark = container.children[0];
  const tmdbImg = document.createElement("img");
  tmdbImg.setAttribute("alt", "TMDB");
  container.insertBefore(tmdbImg, oldMark);
  container.removeChild(oldMark);
  assert.equal(container.getAttribute("data-srl-source"), null);
  assert.equal(container.getAttribute("data-srl-size"), null);
  assert.equal(container.getAttribute("data-srl-tier"), null);

  // Re-create a tagged entry, then strip whitespace-nowrap from wrapper: must clear all attributes.
  const entry2 = body.appendChild(makeRatingEntry("MAL", "8.8").wrapper);
  assert.equal(entry2.getAttribute("data-srl-source"), "myanimelist");
  entry2.classList.remove("whitespace-nowrap");
  assert.equal(entry2.getAttribute("data-srl-source"), null);
  assert.equal(entry2.getAttribute("data-srl-size"), null);
  assert.equal(entry2.getAttribute("data-srl-tier"), null);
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
