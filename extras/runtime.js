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
