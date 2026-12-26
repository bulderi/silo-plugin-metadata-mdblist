"""Build extras/silo-rating-logos.js: self-contained rating logos for Silo web.

Generates a single offline JavaScript file (compatible with both reverse-proxy
<script> injection and browser userscript managers) by combining extras/runtime.js
with embedded SVG data URIs and CSS rules:
  1. Watches Silo's RatingEntry spans without deleting, replacing, or reparenting
     React's nodes, stamping data-srl-source, data-srl-size, and score-derived
     data-srl-tier attributes on matched entries.
  2. Injects a stylesheet drawing the official SVG logos from embedded
     data:image/svg+xml URIs and Metacritic's official score colors, while
     leaving unknown sources and partial names untouched in Silo's native
     typography.
  3. Wraps same-origin window.fetch calls to /api/v2/catalog/items/<id> and
     /api/v2/capabilities/ratings to append enabled rating_sources beyond
     Silo's 3-rating title-page cap, formatted identically to Silo.
  4. Lays a title page's ratings out as a Reception block: a heading, the
     scores with their scale, and the number of votes behind each one.

Display names, scales, and percent flags for declared Rating Sources come
directly from manifest.json so renaming, rescaling, adding, or removing a
source fails fast rather than silently drifting. Companion Rating Sources
declared by other Silo plugins (such as AniList) live alongside Silo's built-in
sources without touching manifest.json.

Uses only the Python standard library.
Run from anywhere: python3 extras/build.py [--check]
"""
from __future__ import annotations

import argparse
import json
import re
import sys
import urllib.parse
import xml.etree.ElementTree as ET
from collections.abc import Callable
from dataclasses import dataclass
from enum import Enum
from pathlib import Path

EXTRAS = Path(__file__).resolve().parent
REPO_ROOT = EXTRAS.parent
DEFAULT_MANIFEST = REPO_ROOT / "manifest.json"
DEFAULT_LOGOS_DIR = EXTRAS / "logos"
DEFAULT_RUNTIME_TEMPLATE = EXTRAS / "runtime.js"
DEFAULT_OUTPUT_JS = EXTRAS / "silo-rating-logos.js"
SCRIPT_VERSION = "2.3.0"

SVG_NS = "http://www.w3.org/2000/svg"
XLINK_NS = "http://www.w3.org/1999/xlink"

ET.register_namespace("", SVG_NS)
ET.register_namespace("xlink", XLINK_NS)

# Wordmarks match TMDB's height (h-2.5 = 0.625rem, h-2 = 0.5rem).
# Compact icons draw slightly taller so they match wordmarks visually.
WORDMARK_HEIGHTS = ("0.625rem", "0.5rem")
ICON_HEIGHTS = ("0.875rem", "0.6875rem")


class TierScheme(Enum):
    RT = "rt"
    METACRITIC = "mc"


class Tier(Enum):
    FRESH = "fresh"
    ROTTEN = "rotten"
    HIGH = "high"
    MID = "mid"
    LOW = "low"


@dataclass(frozen=True)
class _SourceDef:
    id: str
    name: str
    scale: float
    percent: bool = False
    zero_is_unrated: bool = False


@dataclass(frozen=True)
class LogoAsset:
    filename: str
    viewbox: tuple[float, float, float, float]
    transform: Callable[[ET.Element, "LogoAsset"], None] | None = None

    @property
    def aspect_ratio(self) -> float:
        return self.viewbox[2] / self.viewbox[3]


@dataclass(frozen=True)
class SourceSpec:
    logo: str
    wordmark: bool = False
    label_prefix: str | None = None
    tier_scheme: TierScheme | None = None
    tier_logos: tuple[tuple[Tier, str], ...] = ()
    # The score averages professional reviews, so its count is not of votes.
    critics: bool = False

    @property
    def colors_score(self) -> bool:
        return self.tier_scheme is TierScheme.METACRITIC


@dataclass(frozen=True)
class _ResolvedSource:
    id: str
    name: str
    scale: float
    percent: bool
    zero_is_unrated: bool
    spec: SourceSpec | None = None
    label_suffix: str | None = None
    tiers: tuple[tuple[int | float, Tier], ...] = ()

    def to_runtime_json(self) -> dict[str, object]:
        entry: dict[str, object] = {
            "name": self.name,
            "scale": _json_number(self.scale),
            "percent": self.percent,
            "logo": self.spec is not None,
        }
        if self.zero_is_unrated:
            entry["zeroIsUnrated"] = True
        if self.spec is not None and self.spec.critics:
            entry["critics"] = True
        if self.tiers:
            entry["tiers"] = [[_json_number(threshold), tier.value] for threshold, tier in self.tiers]
        return entry


def _local_tag(tag: str) -> str:
    return tag.rsplit("}", 1)[-1]


def _fmt_num(value: float) -> str:
    if value == int(value):
        return str(int(value))
    return f"{value:.4f}".rstrip("0").rstrip(".")


def _json_number(value: float) -> int | float:
    return int(value) if value == int(value) else value


def _transform_imdb(root: ET.Element, _asset: LogoAsset) -> None:
    """Drop the invisible clear-space helper rectangle outside the cropped viewBox."""
    for child in list(root):
        if _local_tag(child.tag) == "rect" and child.get("id") == "Clear_Space":
            root.remove(child)


def _transform_letterboxd(root: ET.Element, _asset: LogoAsset) -> None:
    """Keep only Letterboxd's three overlapping dots on a transparent background."""
    for parent in root.iter():
        for child in list(parent):
            tag = _local_tag(child.tag)
            if tag in ("title", "desc") or (tag == "circle" and child.get("id") == "Circle"):
                parent.remove(child)


def _metacritic_icon_paths(root: ET.Element, asset: LogoAsset) -> list[ET.Element]:
    paths = [c for c in list(root) if _local_tag(c.tag) == "path"]
    if len(paths) < 3:
        raise ValueError(f"{asset.filename}: expected at least 3 icon paths, found {len(paths)}")
    return paths


def _transform_metacritic_circle(root: ET.Element, asset: LogoAsset) -> None:
    """Keep only the 3 circular icon paths inside 0 0 40 40; drop the wordmark path."""
    for extra in _metacritic_icon_paths(root, asset)[3:]:
        root.remove(extra)


def _transform_metacritic_square(root: ET.Element, asset: LogoAsset) -> None:
    """Frame Metacritic's official tilted M in a rounded square for critic Metascores."""
    m_path = _metacritic_icon_paths(root, asset)[1]
    for child in list(root):
        if child is not m_path:
            root.remove(child)
    frame = ET.Element(
        f"{{{SVG_NS}}}rect",
        {
            "x": "2",
            "y": "2",
            "width": "36",
            "height": "36",
            "rx": "7",
            "fill": "#000000",
            "stroke": "#ffbd3f",
            "stroke-width": "4",
        },
    )
    root.insert(0, frame)


def _transform_rogerebert(root: ET.Element, asset: LogoAsset) -> None:
    """Drop <title>/<desc> and lighten the black RE monogram for Silo's dark surfaces."""
    recolored = False
    for parent in root.iter():
        for child in list(parent):
            tag = _local_tag(child.tag)
            if tag in ("title", "desc"):
                parent.remove(child)
            elif tag == "path" and (child.get("fill") or "").lower() in ("#000", "#000000"):
                child.set("fill", "#f8f6f1")
                recolored = True
    if not recolored:
        raise ValueError(f"{asset.filename}: expected a black monogram path to recolor")


def _transform_mdblist(root: ET.Element, asset: LogoAsset) -> None:
    """Color the monochrome pinned-tab icon in MDBList blue with white behind the cutout M."""
    g = next((c for c in root if _local_tag(c.tag) == "g"), None)
    if g is None:
        raise ValueError(f"{asset.filename}: expected a <g> element")
    g.set("fill", "#4284CA")
    backing = ET.Element(
        f"{{{SVG_NS}}}rect",
        {"x": "80", "y": "100", "width": "352", "height": "312", "fill": "#FFFFFF"},
    )
    root.insert(list(root).index(g), backing)


# Source SVG files in extras/logos and their tight display viewBoxes.
LOGO_ASSETS: dict[str, LogoAsset] = {
    "imdb": LogoAsset("IMDb_PrimaryLogo_Gold.svg", (130.5, 122.5, 640.5, 259.0), _transform_imdb),
    "letterboxd": LogoAsset("letterboxd-decal-dots-pos-rgb.svg", (61.0, 180.0, 378.0, 140.0), _transform_letterboxd),
    "rt_brand": LogoAsset("rt-tomato-logo.svg", (0.0, 0.0, 32.0, 32.0)),
    "rt_fresh": LogoAsset("rt-tomatometer-fresh.svg", (0.0, 0.0, 80.0, 80.0)),
    "rt_rotten": LogoAsset("rt-tomatometer-rotten.svg", (0.0, 0.0, 80.0, 80.0)),
    "rt_popcorn_fresh": LogoAsset("rt-popcornmeter-positive.svg", (10.0, 0.0, 60.0, 80.0)),
    "rt_popcorn_rotten": LogoAsset("rt-popcornmeter-negative.svg", (0.0, 0.0, 74.0, 80.0)),
    "metacritic_square": LogoAsset("metacritic-logo.svg", (0.0, 0.0, 40.0, 40.0), _transform_metacritic_square),
    "metacritic_circle": LogoAsset("metacritic-logo.svg", (0.0, 0.0, 40.0, 40.0), _transform_metacritic_circle),
    "rogerebert": LogoAsset("rogerebert-logo.svg", (0.0, 0.0, 528.68, 484.67), _transform_rogerebert),
    "myanimelist": LogoAsset("myanimelist-favicon.svg", (0.0, 0.0, 192.0, 192.0)),
    "mdblist": LogoAsset("mdblist-safari-pinned-tab.svg", (0.0, 0.0, 512.0, 512.0), _transform_mdblist),
    "anilist": LogoAsset("anilist-icon.svg", (18.331, 34.792, 135.955, 102.559)),
}

# Single source-of-truth table wiring each handled Rating Source ID to its SVG,
# label suffix behavior, and score-tier scheme.
SOURCE_SPECS: dict[str, SourceSpec] = {
    "imdb": SourceSpec(logo="imdb", wordmark=True),
    "letterboxd": SourceSpec(logo="letterboxd", wordmark=True),
    "rt_critic": SourceSpec(
        logo="rt_brand",
        tier_scheme=TierScheme.RT,
        tier_logos=((Tier.FRESH, "rt_fresh"), (Tier.ROTTEN, "rt_rotten")),
        critics=True,
    ),
    "rt_audience": SourceSpec(
        logo="rt_brand",
        label_prefix="RT",
        tier_scheme=TierScheme.RT,
        tier_logos=((Tier.FRESH, "rt_popcorn_fresh"), (Tier.ROTTEN, "rt_popcorn_rotten")),
    ),
    "metacritic": SourceSpec(
        logo="metacritic_square",
        tier_scheme=TierScheme.METACRITIC,
        critics=True,
    ),
    "metacritic_user": SourceSpec(
        logo="metacritic_circle",
        tier_scheme=TierScheme.METACRITIC,
    ),
    "rogerebert": SourceSpec(logo="rogerebert", critics=True),
    "myanimelist": SourceSpec(logo="myanimelist"),
    "mdblist": SourceSpec(logo="mdblist"),
    "anilist": SourceSpec(logo="anilist"),
}

# Built-in Rating Sources Silo provides without a manifest declaration.
# Both treat a 0 score as unrated in Silo's ratingsources.Build.
# TMDB renders its own <img> logo in Silo, so only IMDb appears in SOURCE_SPECS.
_BUILTIN_SOURCES: tuple[_SourceDef, ...] = (
    _SourceDef(id="imdb", name="IMDb", scale=10.0, percent=False, zero_is_unrated=True),
    _SourceDef(id="tmdb", name="TMDB", scale=10.0, percent=False, zero_is_unrated=True),
)

# Rating Sources declared by companion Silo plugins rather than this plugin's
# manifest.json (Silo caps each capability at eight declared rating_sources).
_COMPANION_SOURCES: tuple[_SourceDef, ...] = (
    _SourceDef(id="anilist", name="AniList", scale=100.0, percent=True),
)

MC_TIER_COLORS: tuple[tuple[Tier, str], ...] = (
    (Tier.HIGH, "#00CE7A"),
    (Tier.MID, "#FFBD3F"),
    (Tier.LOW, "#FF6874"),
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
        raw_sources = capability.get("metadata", {}).get("rating_sources")
        if not isinstance(raw_sources, list) or not raw_sources:
            raise ValueError(f"{manifest_path}: capability has no rating_sources")
        declared: dict[str, _SourceDef] = {}
        for entry in raw_sources:
            source_id = entry.get("id")
            name = entry.get("name")
            scale = entry.get("scale")
            percent = bool(entry.get("percent", False))
            if not source_id or not name:
                raise ValueError(f"{manifest_path}: rating_sources entry missing id or name: {entry!r}")
            if not isinstance(scale, (int, float)) or isinstance(scale, bool) or scale <= 0:
                raise ValueError(f"{manifest_path}: rating_sources[{source_id!r}] has invalid scale {scale!r}")
            if source_id in declared:
                raise ValueError(f"{manifest_path}: duplicate rating_sources id {source_id!r}")
            declared[source_id] = _SourceDef(
                id=source_id,
                name=name,
                scale=float(scale),
                percent=percent,
            )
        return declared
    raise ValueError(f"{manifest_path}: no metadata_provider.v1 capability found")


def _build_tiers(manifest_path: Path, src: _SourceDef, scheme: TierScheme) -> tuple[tuple[int | float, Tier], ...]:
    if scheme is TierScheme.RT:
        if not src.percent or src.scale != 100:
            raise ValueError(
                f"{manifest_path}: rating_sources[{src.id!r}] must use percent=true and scale=100"
            )
        return ((60, Tier.FRESH), (0, Tier.ROTTEN))
    if scheme is TierScheme.METACRITIC:
        if src.percent:
            raise ValueError(
                f"{manifest_path}: rating_sources[{src.id!r}] must not use percent=true"
            )
        return (
            (round(src.scale * 0.61, 4), Tier.HIGH),
            (round(src.scale * 0.40, 4), Tier.MID),
            (0, Tier.LOW),
        )
    raise ValueError(f"unknown tier scheme {scheme!r} for {src.id!r}")


def _resolve_sources(manifest_path: Path) -> list[_ResolvedSource]:
    """Read manifest.json once and return the validated built-in + declared + companion catalog.

    Enforces that no built-in or companion ID is redeclared, every declared
    Rating Source has a matching SOURCE_SPECS entry (and vice versa), every
    companion source maps to a SOURCE_SPECS entry, no display names collide
    across built-in, declared, or companion sources, labelled sources keep
    their brand prefix, and tiered sources declare valid scales and percent
    flags.
    """
    declared = _load_manifest_rating_sources(manifest_path)

    builtin_ids = {src.id for src in _BUILTIN_SOURCES}
    companion_ids = {src.id for src in _COMPANION_SOURCES}
    if builtin_ids & companion_ids:
        raise ValueError(
            f"build.py companion sources overlap built-in id(s) {sorted(builtin_ids & companion_ids)}"
        )
    unmapped_companion = sorted(companion_ids - set(SOURCE_SPECS))
    if unmapped_companion:
        raise ValueError(
            f"build.py companion sources missing SOURCE_SPECS entries: {unmapped_companion}"
        )

    redeclared_builtin = sorted(set(declared) & builtin_ids)
    if redeclared_builtin:
        raise ValueError(
            f"{manifest_path}: rating_sources redeclares built-in id(s) {redeclared_builtin}"
        )
    redeclared_companion = sorted(set(declared) & companion_ids)
    if redeclared_companion:
        raise ValueError(
            f"{manifest_path}: rating_sources redeclares companion id(s) {redeclared_companion}"
        )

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
        label_suffix: str | None = None
        tiers: tuple[tuple[int | float, Tier], ...] = ()

        if spec is not None:
            if spec.label_prefix is not None:
                prefix = spec.label_prefix
                if not src.name.startswith(prefix) or len(src.name) <= len(prefix):
                    raise ValueError(
                        f"{manifest_path}: rating_sources[{src.id!r}] has name {src.name!r}, "
                        f"expected it to start with logo prefix {prefix!r} followed by a suffix"
                    )
                suffix = src.name[len(prefix):].strip()
                if not suffix:
                    raise ValueError(
                        f"{manifest_path}: rating_sources[{src.id!r}] has blank suffix after {prefix!r}"
                    )
                label_suffix = suffix

            if spec.tier_scheme is not None:
                tiers = _build_tiers(manifest_path, src, spec.tier_scheme)

        resolved.append(
            _ResolvedSource(
                id=src.id,
                name=src.name,
                scale=src.scale,
                percent=src.percent,
                zero_is_unrated=src.zero_is_unrated,
                spec=spec,
                label_suffix=label_suffix,
                tiers=tiers,
            )
        )

    return resolved


def _strip_metadata_and_ws(elem: ET.Element) -> None:
    """Remove <metadata> children and collapse insignificant XML indentation."""
    for child in list(elem):
        if _local_tag(child.tag) == "metadata":
            elem.remove(child)
        else:
            _strip_metadata_and_ws(child)
    if _local_tag(elem.tag) == "style":
        if elem.text:
            elem.text = re.sub(r"\s+", " ", elem.text).strip()
    elif elem.text is not None and not elem.text.strip():
        elem.text = None
    if elem.tail is not None and not elem.tail.strip():
        elem.tail = None


def _prepare_svg(logos_dir: Path, asset: LogoAsset) -> str:
    """Load an upstream SVG, apply its optional transform, and return a data URI."""
    root = ET.parse(Path(logos_dir) / asset.filename).getroot()
    _strip_metadata_and_ws(root)

    # Let CSS control rendered size via the tight viewBox.
    for attr in ("width", "height", "version", "id", "data-name", "class", "style", "aria-hidden", "role", "data-testid", "type"):
        root.attrib.pop(attr, None)
    vb = " ".join(_fmt_num(v) for v in asset.viewbox)
    root.set("viewBox", vb)
    root.set("preserveAspectRatio", "xMidYMid meet")

    if asset.transform is not None:
        asset.transform(root, asset)

    svg_text = ET.tostring(root, encoding="unicode", method="xml")
    svg_text = re.sub(r">\s+<", "><", svg_text).strip()
    if "'" not in svg_text:
        svg_text = svg_text.replace('"', "'")
    encoded = urllib.parse.quote(svg_text, safe=_SVG_SAFE_CHARS)
    return f"data:image/svg+xml,{encoded}"


def _css_string_literal(text: str) -> str:
    escaped = text.replace("\\", "\\\\").replace('"', '\\"')
    return f'"{escaped}"'


def _build_css(logos_dir: Path, resolved: list[_ResolvedSource]) -> str:
    logo_sources = [src for src in resolved if src.spec is not None]

    referenced_assets: set[str] = set()
    for src in logo_sources:
        assert src.spec is not None
        referenced_assets.add(src.spec.logo)
        for _, logo_key in src.spec.tier_logos:
            referenced_assets.add(logo_key)

    unused_assets = sorted(set(LOGO_ASSETS) - referenced_assets)
    if unused_assets:
        raise ValueError(f"build.py declares unused LOGO_ASSETS entries: {unused_assets}")

    uris = {key: _prepare_svg(logos_dir, LOGO_ASSETS[key]) for key in LOGO_ASSETS if key in referenced_assets}
    ratios = {key: _fmt_num(LOGO_ASSETS[key].aspect_ratio) for key in LOGO_ASSETS if key in referenced_assets}

    wordmark_md, wordmark_sm = WORDMARK_HEIGHTS
    icon_md, icon_sm = ICON_HEIGHTS

    wordmark_ids = [src.id for src in logo_sources if src.spec is not None and src.spec.wordmark]
    labelled = [src for src in logo_sources if src.label_suffix is not None]
    colored_score_ids = [src.id for src in logo_sources if src.spec is not None and src.spec.colors_score]

    def _label_sel(sid: str, size_attr: str = "") -> str:
        return f'[data-srl-source="{sid}"]{size_attr}:not([data-srl-tier]) > span:first-child::after'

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

    if labelled:
        blocks.append(
            ",\n".join(_label_sel(src.id) for src in labelled)
            + " {\n  margin-inline-start: 0.25rem;\n  font-size: 0.8125rem;\n  line-height: 1;\n  letter-spacing: -0.025em;\n}"
        )
        blocks.append(
            ",\n".join(_label_sel(src.id, '[data-srl-size="sm"]') for src in labelled)
            + " {\n  font-size: 0.75rem;\n}"
        )

    # Group base logo rules by asset key so shared assets (e.g. rt_brand) embed once.
    by_logo: dict[str, list[str]] = {}
    for src in logo_sources:
        assert src.spec is not None
        by_logo.setdefault(src.spec.logo, []).append(src.id)

    for logo_key, sids in by_logo.items():
        blocks.append(
            ",\n".join(f'[data-srl-source="{sid}"] > span:first-child' for sid in sids)
            + f' {{\n  --srl-ar: {ratios[logo_key]};\n  --srl-img: url("{uris[logo_key]}");\n}}'
        )

    for src in logo_sources:
        assert src.spec is not None
        for tier, logo_key in src.spec.tier_logos:
            blocks.append(
                f'[data-srl-source="{src.id}"][data-srl-tier="{tier.value}"] > span:first-child {{\n'
                f'  --srl-ar: {ratios[logo_key]};\n'
                f'  --srl-img: url("{uris[logo_key]}");\n}}'
            )

    for src in labelled:
        assert src.label_suffix is not None
        lit = _css_string_literal(src.label_suffix)
        blocks.append(
            f"{_label_sel(src.id)} {{\n  content: {lit};\n  content: {lit} / \"\";\n}}"
        )

    if colored_score_ids:
        blocks.append(
            ",\n".join(f'[data-srl-source="{sid}"][data-srl-tier] > span:last-child' for sid in colored_score_ids)
            + " {\n  color: var(--srl-mc-color);\n}"
        )
        for tier, color in MC_TIER_COLORS:
            blocks.append(f'[data-srl-tier="{tier.value}"] > span:last-child {{\n  --srl-mc-color: {color};\n}}')

    blocks.append(_RECEPTION_CSS)
    for src in resolved:
        if not src.percent:
            blocks.append(
                f'[data-srl-entry="{src.id}"] > span:last-child::after {{\n  content: "/{_fmt_num(src.scale)}";\n}}'
            )

    return "\n".join(blocks)


def _render_runtime(
    runtime_template_path: Path,
    resolved: list[_ResolvedSource],
    css: str,
) -> str:
    template = Path(runtime_template_path).read_text(encoding="utf-8")
    catalog = {src.id: src.to_runtime_json() for src in resolved}
    css_lines = json.dumps(css.splitlines(), ensure_ascii=True, indent=2)
    replacements = {
        "__RATING_SOURCES_JSON__": json.dumps(catalog, ensure_ascii=True, indent=2).replace("\n", "\n  "),
        "__CSS_LINES_JSON__": css_lines.replace("\n", "\n    "),
    }
    for placeholder, value in replacements.items():
        if placeholder not in template:
            raise ValueError(f"{runtime_template_path}: missing placeholder {placeholder}")
        template = template.replace(placeholder, value, 1)
    return template


def build_js(
    manifest_path: Path = DEFAULT_MANIFEST,
    logos_dir: Path = DEFAULT_LOGOS_DIR,
    runtime_template_path: Path = DEFAULT_RUNTIME_TEMPLATE,
) -> str:
    """Render the complete self-contained extras/silo-rating-logos.js."""
    resolved = _resolve_sources(manifest_path)
    css = _build_css(logos_dir, resolved)
    body = _render_runtime(runtime_template_path, resolved, css)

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
 * Rating logos and full enabled ratings for the Silo web app: IMDb, Letterboxd,
 * Rotten Tomatoes (Tomatometer fresh/rotten and Popcornmeter upright/spilled),
 * Metacritic (square critic icon, circular user icon, and official score
 * colors), Roger Ebert, MyAnimeList, MDBList, and AniList.
 * Generated by extras/build.py from extras/runtime.js; edit those files, not this one.
 *
 * Self-contained with zero external egress: embeds every SVG as a
 * data:image/svg+xml URI and only ever touches strictly same-origin /api/v2/
 * requests.
 *
 * Load it through your reverse proxy (<script defer src="...">) or as a
 * browser userscript (Tampermonkey, Violentmonkey, Safari Userscripts); the
 * README's "Rating logos" section shows how.
 *
 * How it works:
 * - Wraps same-origin window.fetch calls to /api/v2/capabilities/ratings and
 *   /api/v2/catalog/items/<id>, appending any missing enabled sources from
 *   rating_sources into ratings in Silo's exact capability order and score
 *   format (failing open to the untouched response on any error).
 * - Watches Silo's RatingEntry spans with a MutationObserver without deleting,
 *   replacing, or reparenting React-managed DOM nodes.
 * - Stamps data-srl-source, data-srl-size, and score-derived data-srl-tier
 *   attributes onto matched wrappers, clearing stale attributes when React
 *   reuses a node for another source, score, or size.
 * - Injects a <style> tag drawing each SVG on ::before while keeping the
 *   original text node intact for React, screen readers, and copy-paste.
 * - Marks a library title's rating row with data-srl-reception,
 *   data-srl-entry, and data-srl-votes; CSS draws the heading, scales, and vote
 *   counts from them.
 * - Leaves unknown sources and partial names (such as "RT Top Critics")
 *   untouched in Silo's native typography.
 */
"""
    return header + body


def check_js(
    js_path: Path = DEFAULT_OUTPUT_JS,
    manifest_path: Path = DEFAULT_MANIFEST,
    logos_dir: Path = DEFAULT_LOGOS_DIR,
    runtime_template_path: Path = DEFAULT_RUNTIME_TEMPLATE,
) -> None:
    """Verify js_path matches the output built now from manifest.json, SVGs, and runtime.js."""
    existing = Path(js_path).read_text(encoding="utf-8")
    expected = build_js(
        manifest_path=manifest_path,
        logos_dir=logos_dir,
        runtime_template_path=runtime_template_path,
    )
    if existing != expected:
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
