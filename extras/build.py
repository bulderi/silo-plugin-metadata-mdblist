"""Build extras/silo-rating-logos.js: self-contained rating logos for Silo web.

Combines extras/runtime.js, the logos in extras/logos, and the rating sources
declared in manifest.json. Rating Sources that companion Silo plugins declare
(such as AniList) are listed here. The README's "Rating logos" section says how
the script works.

Uses only the Python standard library.
Run from anywhere: python3 extras/build.py [--check]
"""
from __future__ import annotations

import argparse
import json
import sys
import urllib.parse
import xml.etree.ElementTree as ET
from dataclasses import dataclass
from pathlib import Path

EXTRAS = Path(__file__).resolve().parent
REPO_ROOT = EXTRAS.parent
DEFAULT_MANIFEST = REPO_ROOT / "manifest.json"
DEFAULT_LOGOS_DIR = EXTRAS / "logos"
DEFAULT_RUNTIME_TEMPLATE = EXTRAS / "runtime.js"
DEFAULT_OUTPUT_JS = EXTRAS / "silo-rating-logos.js"
SCRIPT_VERSION = "2.3.1"

# Wordmarks match TMDB's height (h-2.5 = 0.625rem, h-2 = 0.5rem).
# Compact icons draw slightly taller so they match wordmarks visually.
WORDMARK_HEIGHTS = ("0.625rem", "0.5rem")
ICON_HEIGHTS = ("0.875rem", "0.6875rem")


@dataclass(frozen=True)
class _SourceDef:
    id: str
    name: str
    scale: float
    percent: bool = False
    zero_is_unrated: bool = False


@dataclass(frozen=True)
class SourceSpec:
    logo: str
    wordmark: bool = False
    tier_scheme: str | None = None  # "rt" or "metacritic"
    tier_logos: tuple[tuple[str, str], ...] = ()
    # The score averages professional reviews, so its count is not of votes.
    critics: bool = False


@dataclass(frozen=True)
class _ResolvedSource:
    source: _SourceDef
    spec: SourceSpec | None
    tiers: tuple[tuple[int | float, str], ...]

    def to_runtime_json(self) -> dict[str, object]:
        entry: dict[str, object] = {
            "name": self.source.name,
            "scale": _json_number(self.source.scale),
            "percent": self.source.percent,
            "logo": self.spec is not None,
        }
        if self.source.zero_is_unrated:
            entry["zeroIsUnrated"] = True
        if self.spec is not None and self.spec.critics:
            entry["critics"] = True
        if self.tiers:
            entry["tiers"] = [[_json_number(threshold), tier] for threshold, tier in self.tiers]
        return entry


def _fmt_num(value: float) -> str:
    if value == int(value):
        return str(int(value))
    return f"{value:.4f}".rstrip("0").rstrip(".")


def _json_number(value: float) -> int | float:
    return int(value) if value == int(value) else value


# SVG files in extras/logos; each viewBox sets its logo's shape. They are the
# owners' files (originals in git history at v1.4.1), cropped to the icon,
# stripped of metadata, with attributes in single quotes, and recolored where the
# original is unreadable on dark: Metacritic square, Roger Ebert, MDBList.
LOGO_ASSETS: dict[str, str] = {
    "imdb": "IMDb_PrimaryLogo_Gold.svg",
    "letterboxd": "letterboxd-decal-dots-pos-rgb.svg",
    "rt_fresh": "rt-tomatometer-fresh.svg",
    "rt_rotten": "rt-tomatometer-rotten.svg",
    "rt_popcorn_fresh": "rt-popcornmeter-positive.svg",
    "rt_popcorn_rotten": "rt-popcornmeter-negative.svg",
    "metacritic_square": "metacritic-square.svg",
    "metacritic_circle": "metacritic-circle.svg",
    "rogerebert": "rogerebert-logo.svg",
    "myanimelist": "myanimelist-favicon.svg",
    "mdblist": "mdblist-safari-pinned-tab.svg",
    "anilist": "anilist-icon.svg",
}

# Single source-of-truth table wiring each handled Rating Source ID to its SVG
# and score-tier scheme.
SOURCE_SPECS: dict[str, SourceSpec] = {
    "imdb": SourceSpec(logo="imdb", wordmark=True),
    "letterboxd": SourceSpec(logo="letterboxd", wordmark=True),
    "rt_critic": SourceSpec(
        logo="rt_fresh",
        tier_scheme="rt",
        tier_logos=(("rotten", "rt_rotten"),),
        critics=True,
    ),
    "rt_audience": SourceSpec(
        logo="rt_popcorn_fresh",
        tier_scheme="rt",
        tier_logos=(("rotten", "rt_popcorn_rotten"),),
    ),
    "metacritic": SourceSpec(
        logo="metacritic_square",
        tier_scheme="metacritic",
        critics=True,
    ),
    "metacritic_user": SourceSpec(
        logo="metacritic_circle",
        tier_scheme="metacritic",
    ),
    "rogerebert": SourceSpec(logo="rogerebert", critics=True),
    "myanimelist": SourceSpec(logo="myanimelist"),
    "mdblist": SourceSpec(logo="mdblist"),
    "anilist": SourceSpec(logo="anilist"),
}

# Built-in Rating Sources Silo provides without a manifest declaration. IMDb and
# TMDB treat a 0 score as unrated in Silo's ratingsources.Build. TMDB renders its
# own <img> logo in Silo. Trakt and TVDB come from NFO files and have no logo here.
_BUILTIN_SOURCES: tuple[_SourceDef, ...] = (
    _SourceDef(id="imdb", name="IMDb", scale=10.0, percent=False, zero_is_unrated=True),
    _SourceDef(id="tmdb", name="TMDB", scale=10.0, percent=False, zero_is_unrated=True),
    _SourceDef(id="trakt", name="Trakt", scale=100.0, percent=True),
    _SourceDef(id="tvdb", name="TVDB", scale=10.0),
)

# Rating Sources declared by companion Silo plugins rather than this plugin's
# manifest.json (Silo caps each capability at eight declared rating_sources).
_COMPANION_SOURCES: tuple[_SourceDef, ...] = (
    _SourceDef(id="anilist", name="AniList", scale=100.0, percent=True),
)

MC_TIER_COLORS: tuple[tuple[str, str], ...] = (
    ("high", "#00CE7A"),
    ("mid", "#FFBD3F"),
    ("low", "#FF6874"),
)

# The Reception block on title pages. Everything it adds is drawn with ::before
# and ::after, so React's own nodes stay as they are.
_RECEPTION_CSS = """[data-srl-reception] {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.5rem 0.75rem;
  width: 100%;
}
[data-srl-reception]::before {
  content: attr(data-srl-reception);
  color: var(--muted-foreground);
  font-size: 0.6875rem;
  font-weight: 600;
  letter-spacing: 0.14em;
  text-transform: uppercase;
}
[data-srl-reception]::after {
  content: "";
  flex: 1 1 0;
  max-width: 10rem;
  height: 1px;
  background: color-mix(in srgb, var(--foreground) 22%, transparent);
}
.detail-hero-facts > [data-srl-reception] {
  margin-block: 0.375rem 0.625rem;
}
.detail-hero-facts > [data-srl-reception] > div {
  order: 1;
  flex: 0 0 100%;
  align-items: flex-start;
  gap: 0.625rem 1.25rem;
}
[data-srl-entry] {
  display: inline-grid;
  grid-template-columns: auto auto;
  justify-content: start;
  align-items: center;
  gap: 0 0.375rem;
}
[data-srl-entry] > span:last-child {
  font-size: 1rem;
  line-height: 1.25rem;
}
[data-srl-entry] > span:last-child::after {
  margin-inline-start: 0.125rem;
  color: var(--muted-foreground);
  font-size: 0.6875rem;
  font-weight: 500;
  line-height: 0;
}
[data-srl-votes]::after {
  content: attr(data-srl-votes);
  grid-column: 1 / -1;
  color: var(--muted-foreground);
  font-size: 0.6875rem;
  line-height: 1rem;
}"""

_SVG_SAFE_CHARS = " !'()*+,-./:;=?@[]^_`~ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"


def _load_manifest_rating_sources(manifest_path: Path) -> dict[str, _SourceDef]:
    """Read declared rating_sources {id: _SourceDef} from manifest.json."""
    manifest = json.loads(Path(manifest_path).read_text(encoding="utf-8"))
    for capability in manifest.get("capabilities", []):
        if capability.get("type") != "metadata_provider.v1":
            continue
        return {
            entry["id"]: _SourceDef(
                id=entry["id"],
                name=entry["name"],
                scale=float(entry["scale"]),
                percent=entry.get("percent", False),
            )
            for entry in capability["metadata"]["rating_sources"]
        }
    raise ValueError(f"{manifest_path}: no metadata_provider.v1 capability found")


def _build_tiers(src: _SourceDef, scheme: str) -> tuple[tuple[int | float, str], ...]:
    if scheme == "rt":
        return ((60, "fresh"), (0, "rotten"))
    return (
        (round(src.scale * 0.61, 4), "high"),
        (round(src.scale * 0.40, 4), "mid"),
        (0, "low"),
    )


def _resolve_sources(manifest_path: Path) -> list[_ResolvedSource]:
    """Read manifest.json once and return the validated built-in + declared + companion catalog.

    Enforces that every declared Rating Source has a matching SOURCE_SPECS entry
    (and vice versa), and that no two sources share a display name.
    """
    declared = _load_manifest_rating_sources(manifest_path)

    builtin_ids = {src.id for src in _BUILTIN_SOURCES}
    companion_ids = {src.id for src in _COMPANION_SOURCES}
    expected_declared = set(SOURCE_SPECS) - builtin_ids - companion_ids
    unknown = sorted(set(declared) - expected_declared)
    if unknown:
        raise ValueError(
            f"{manifest_path}: rating_sources declares unmapped IDs {unknown}; "
            "add each to SOURCE_SPECS"
        )
    missing = sorted(expected_declared - set(declared))
    if missing:
        raise ValueError(
            f"{manifest_path}: build.py maps rating_sources IDs absent from manifest: {missing}"
        )

    resolved: list[_ResolvedSource] = []
    seen_names: dict[str, str] = {}

    for src in (*_BUILTIN_SOURCES, *declared.values(), *_COMPANION_SOURCES):
        if src.name in seen_names:
            raise ValueError(
                f"{manifest_path}: duplicate display name {src.name!r} "
                f"(shared by {seen_names[src.name]!r} and {src.id!r})"
            )
        seen_names[src.name] = src.id

        spec = SOURCE_SPECS.get(src.id)
        tiers: tuple[tuple[int | float, str], ...] = ()

        if spec is not None and spec.tier_scheme is not None:
            tiers = _build_tiers(src, spec.tier_scheme)

        resolved.append(_ResolvedSource(src, spec, tiers))

    return resolved


def _read_logo(filename: str) -> tuple[str, str]:
    """Return a logo as a data URI and its aspect ratio."""
    svg_text = (DEFAULT_LOGOS_DIR / filename).read_text(encoding="utf-8").strip()
    _, _, width, height = map(float, ET.fromstring(svg_text).attrib["viewBox"].split())
    return f"data:image/svg+xml,{urllib.parse.quote(svg_text, safe=_SVG_SAFE_CHARS)}", _fmt_num(width / height)


def _build_css(resolved: list[_ResolvedSource]) -> str:
    logo_sources = [src for src in resolved if src.spec is not None]

    logos = {key: _read_logo(filename) for key, filename in LOGO_ASSETS.items()}

    wordmark_md, wordmark_sm = WORDMARK_HEIGHTS
    icon_md, icon_sm = ICON_HEIGHTS

    wordmark_ids = [src.source.id for src in logo_sources if src.spec is not None and src.spec.wordmark]
    colored_score_ids = [src.source.id for src in logo_sources if src.spec is not None and src.spec.tier_scheme == "metacritic"]

    blocks: list[str] = [
        f"""[data-srl-source] > span:first-child {{
  display: inline-flex;
  align-items: center;
  flex-shrink: 0;
  font-size: 0;
  line-height: 0;
  --srl-h: {icon_md};
}}""",
        f"""[data-srl-source][data-srl-size="sm"] > span:first-child {{
  --srl-h: {icon_sm};
}}""",
        ",\n".join(f'[data-srl-source="{sid}"] > span:first-child' for sid in wordmark_ids)
        + f" {{\n  --srl-h: {wordmark_md};\n}}",
        ",\n".join(f'[data-srl-source="{sid}"][data-srl-size="sm"] > span:first-child' for sid in wordmark_ids)
        + f" {{\n  --srl-h: {wordmark_sm};\n}}",
        """[data-srl-source] > span:first-child::before {
  content: "";
  display: block;
  flex-shrink: 0;
  height: var(--srl-h);
  width: calc(var(--srl-h) * var(--srl-ar, 1));
  background: var(--srl-img) no-repeat center / contain;
}""",
    ]

    for src in logo_sources:
        blocks.append(
            f'[data-srl-source="{src.source.id}"] > span:first-child {{\n'
            f'  --srl-ar: {logos[src.spec.logo][1]};\n  --srl-img: url("{logos[src.spec.logo][0]}");\n}}'
        )
        for tier, logo_key in src.spec.tier_logos:
            blocks.append(
                f'[data-srl-source="{src.source.id}"][data-srl-tier="{tier}"] > span:first-child {{\n'
                f'  --srl-ar: {logos[logo_key][1]};\n'
                f'  --srl-img: url("{logos[logo_key][0]}");\n}}'
            )

    if colored_score_ids:
        blocks.append(
            ",\n".join(f'[data-srl-source="{sid}"][data-srl-tier] > span:last-child' for sid in colored_score_ids)
            + " {\n  color: var(--srl-mc-color);\n}"
        )
        for tier, color in MC_TIER_COLORS:
            blocks.append(f'[data-srl-tier="{tier}"] > span:last-child {{\n  --srl-mc-color: {color};\n}}')

    blocks.append(_RECEPTION_CSS)
    for src in resolved:
        if not src.source.percent:
            blocks.append(
                f'[data-srl-entry="{src.source.id}"] > span:last-child::after {{\n  content: "/{_fmt_num(src.source.scale)}";\n}}'
            )

    return "\n".join(blocks)


def _render_runtime(resolved: list[_ResolvedSource], css: str) -> str:
    template = DEFAULT_RUNTIME_TEMPLATE.read_text(encoding="utf-8")
    catalog = {src.source.id: src.to_runtime_json() for src in resolved}
    css_lines = json.dumps(css.splitlines(), ensure_ascii=True, indent=2)
    replacements = {
        "__RATING_SOURCES_JSON__": json.dumps(catalog, ensure_ascii=True, indent=2).replace("\n", "\n  "),
        "__CSS_LINES_JSON__": css_lines.replace("\n", "\n    "),
    }
    for placeholder, value in replacements.items():
        template = template.replace(placeholder, value, 1)
    return template


def build_js(manifest_path: Path = DEFAULT_MANIFEST) -> str:
    """Render the complete self-contained extras/silo-rating-logos.js."""
    resolved = _resolve_sources(manifest_path)
    css = _build_css(resolved)
    body = _render_runtime(resolved, css)

    header = f"""// ==UserScript==
// @name         Silo Rating Logos (MDBList Ratings Plus)
// @namespace    https://github.com/bulderi/silo-plugin-metadata-mdblist
// @version      {SCRIPT_VERSION}
// @description  Show all enabled Silo rating sources on title pages with embedded SVG logos (zero external network requests).
// @match        https://silo.example.com/*
// @run-at       document-start
// @grant        none
// ==/UserScript==
/*
 * Shows every enabled rating, with logos, in the Silo web app.
 * Generated by extras/build.py from extras/runtime.js; edit those files, not this one.
 * No external requests: the logos are embedded, and only same-origin /api/v2/ is read.
 * Install and behavior: "Rating logos" in the README at the @namespace address.
 */
"""
    return header + body


def check_js(js_path: Path = DEFAULT_OUTPUT_JS, manifest_path: Path = DEFAULT_MANIFEST) -> None:
    """Verify js_path matches the output built now from manifest.json, SVGs, and runtime.js."""
    existing = Path(js_path).read_text(encoding="utf-8")
    if existing != build_js(manifest_path):
        raise ValueError(f"{js_path} differs from build.py output; run 'make logos'")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Build or verify extras/silo-rating-logos.js.")
    parser.add_argument(
        "--check",
        action="store_true",
        help="Verify the committed JS matches manifest.json, extras/runtime.js, and extras/logos without writing.",
    )
    args = parser.parse_args(argv)

    if args.check:
        try:
            check_js()
        except ValueError as err:
            print(f"build.py: {err}", file=sys.stderr)
            return 1
        return 0

    DEFAULT_OUTPUT_JS.write_text(build_js(), encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
