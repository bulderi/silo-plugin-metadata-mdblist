"""Tests for extras/build.py through its public module interface."""
import copy
import json
import re
import sys
import tempfile
import unittest
import urllib.parse
import xml.etree.ElementTree as ET
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import build  # noqa: E402


def _write_manifest(tmp_dir: str, doc: dict) -> Path:
    path = Path(tmp_dir) / "manifest.json"
    path.write_text(json.dumps(doc), encoding="utf-8")
    return path


def _load_repo_manifest() -> dict:
    return json.loads(build.DEFAULT_MANIFEST.read_text(encoding="utf-8"))


def _mutate_source(base: dict, source_id: str, **updates) -> dict:
    doc = copy.deepcopy(base)
    for src in doc["capabilities"][0]["metadata"]["rating_sources"]:
        if src["id"] == source_id:
            src.update(updates)
            return doc
    raise AssertionError(f"rating_sources entry {source_id!r} not found")


def _extract_css(js_text: str) -> str:
    match = re.search(r"function embeddedCss\(\) \{\s*return (\[.*?\])\.join\(\"\\n\"\);", js_text, re.S)
    if not match:
        raise AssertionError("generated JS is missing embeddedCss() line array")
    return "\n".join(json.loads(match.group(1)))


def _extract_js_object(js_text: str, const_name: str) -> dict:
    pattern = rf"const {re.escape(const_name)} = Object\.assign\(Object\.create\(null\), (\{{.*?\}})\);"
    match = re.search(pattern, js_text, re.S)
    if not match:
        raise AssertionError(f"generated JS is missing {const_name} map")
    return json.loads(match.group(1))


class RatingLogoBuilderTest(unittest.TestCase):
    def test_committed_js_matches_manifest_and_logos(self):
        build.check_js()
        self.assertEqual(build.main(["--check"]), 0)

    def test_resolve_marks_reads_declared_names_suffixes_and_tier_rules_from_manifest(self):
        marks, suffixes, tier_rules = build.resolve_marks()
        self.assertEqual(
            marks,
            {
                "IMDb": "imdb",
                "Letterboxd": "letterboxd",
                "RT": "rt_critic",
                "RT Audience": "rt_audience",
                "Metacritic": "metacritic",
                "MC Users": "metacritic_user",
                "Roger Ebert": "rogerebert",
                "MAL": "myanimelist",
                "MDBList": "mdblist",
            },
        )
        self.assertEqual(
            suffixes,
            {
                "rt_audience": "Audience",
            },
        )
        self.assertEqual(
            tier_rules,
            {
                "rt_critic": {"percent": True, "max": 100, "tiers": [[60, "fresh"], [0, "rotten"]]},
                "rt_audience": {"percent": True, "max": 100, "tiers": [[60, "fresh"], [0, "rotten"]]},
                "metacritic": {"percent": False, "max": 100, "tiers": [[61.0, "high"], [40.0, "mid"], [0, "low"]]},
                "metacritic_user": {"percent": False, "max": 10, "tiers": [[6.1, "high"], [4.0, "mid"], [0, "low"]]},
            },
        )

    def test_resolve_source_formats_reads_builtins_and_manifest_sources(self):
        self.assertTrue(all(isinstance(src, build.ManifestSource) for src in build.BUILTIN_SOURCES))
        self.assertEqual(build.BUILTIN_MARKS, {"imdb": "IMDb"})

        formats = build.resolve_source_formats()
        self.assertEqual(
            formats,
            {
                "imdb": {"name": "IMDb", "scale": 10, "percent": False},
                "tmdb": {"name": "TMDB", "scale": 10, "percent": False},
                "letterboxd": {"name": "Letterboxd", "scale": 5, "percent": False},
                "rt_critic": {"name": "RT", "scale": 100, "percent": True},
                "rt_audience": {"name": "RT Audience", "scale": 100, "percent": True},
                "metacritic": {"name": "Metacritic", "scale": 100, "percent": False},
                "metacritic_user": {"name": "MC Users", "scale": 10, "percent": False},
                "rogerebert": {"name": "Roger Ebert", "scale": 4, "percent": False},
                "myanimelist": {"name": "MAL", "scale": 10, "percent": False},
                "mdblist": {"name": "MDBList", "scale": 100, "percent": False},
            },
        )

        # Emitted JS embeds the exact same SOURCE_FORMATS table.
        self.assertEqual(_extract_js_object(build.build_js(), "SOURCE_FORMATS"), formats)

        # Redeclaring a built-in ID in manifest.json fails loudly.
        base = _load_repo_manifest()
        with tempfile.TemporaryDirectory() as tmp:
            redeclared = copy.deepcopy(base)
            redeclared["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "tmdb", "name": "TMDB", "label": "TMDB", "scale": 10}
            )
            with self.assertRaisesRegex(ValueError, "redeclares built-in id"):
                build.resolve_source_formats(_write_manifest(tmp, redeclared))

    def test_manifest_drift_and_invalid_scales_are_rejected(self):
        base = _load_repo_manifest()

        with tempfile.TemporaryDirectory() as tmp:
            # Adding an unmapped Rating Source fails loudly.
            added = copy.deepcopy(base)
            added["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "new_source", "name": "New", "label": "New", "scale": 10}
            )
            with self.assertRaisesRegex(ValueError, "unmapped IDs"):
                build.resolve_marks(_write_manifest(tmp, added))

            # Duplicate rating source ID fails loudly.
            dup_id = copy.deepcopy(base)
            dup_id["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "letterboxd", "name": "Letterboxd 2", "label": "Letterboxd 2", "scale": 5}
            )
            with self.assertRaisesRegex(ValueError, "duplicate rating_sources id"):
                build.resolve_marks(_write_manifest(tmp, dup_id))

            # Renaming a labelled Rating Source away from its logo prefix fails.
            renamed = _mutate_source(base, "rt_audience", name="Popcornmeter")
            with self.assertRaisesRegex(ValueError, "logo prefix"):
                build.resolve_marks(_write_manifest(tmp, renamed))

            # Removing a mapped Rating Source without updating build.py fails.
            removed = copy.deepcopy(base)
            sources = removed["capabilities"][0]["metadata"]["rating_sources"]
            removed["capabilities"][0]["metadata"]["rating_sources"] = [
                src for src in sources if src["id"] != "myanimelist"
            ]
            with self.assertRaisesRegex(ValueError, "absent from manifest"):
                build.resolve_marks(_write_manifest(tmp, removed))

            # Duplicate display name colliding with a built-in mark fails.
            dup_name = _mutate_source(base, "rogerebert", name="IMDb")
            with self.assertRaisesRegex(ValueError, "duplicate mark display name"):
                build.resolve_marks(_write_manifest(tmp, dup_name))

            # Invalid scale (<= 0) fails loudly.
            zero_scale = _mutate_source(base, "letterboxd", scale=0)
            with self.assertRaisesRegex(ValueError, "invalid scale"):
                build.resolve_marks(_write_manifest(tmp, zero_scale))

            # Dropping percent=true or changing scale!=100 on a Rotten Tomatoes source fails.
            bad_rt_pct = _mutate_source(base, "rt_critic", percent=False)
            with self.assertRaisesRegex(ValueError, "percent=true and scale=100"):
                build.resolve_marks(_write_manifest(tmp, bad_rt_pct))

            bad_rt_scale = _mutate_source(base, "rt_audience", scale=10)
            with self.assertRaisesRegex(ValueError, "percent=true and scale=100"):
                build.resolve_marks(_write_manifest(tmp, bad_rt_scale))

            # Setting percent=true on a Metacritic source fails.
            bad_mc = _mutate_source(base, "metacritic", percent=True)
            with self.assertRaisesRegex(ValueError, "must not use percent=true"):
                build.resolve_marks(_write_manifest(tmp, bad_mc))

    def test_check_js_detects_name_scale_and_file_drift_but_ignores_plugin_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            # Bumping plugin version alone should not require regenerating logos.
            bumped = _load_repo_manifest()
            bumped["version"] = "9.9.9"
            build.check_js(manifest_path=_write_manifest(tmp, bumped))

            # Changing a Rating Source display name must be detected.
            mutated = _mutate_source(_load_repo_manifest(), "myanimelist", name="MyAnimeList")
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(manifest_path=_write_manifest(tmp, mutated))

            # Changing a Metacritic scale in manifest.json updates tier thresholds and fails check.
            rescaled = _mutate_source(_load_repo_manifest(), "metacritic_user", scale=100)
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(manifest_path=_write_manifest(tmp, rescaled))

            # Changing a non-tiered source's scale or percent flag updates SOURCE_FORMATS and fails check.
            rescaled_lb = _mutate_source(_load_repo_manifest(), "letterboxd", scale=10)
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(manifest_path=_write_manifest(tmp, rescaled_lb))

            rescaled_ebert = _mutate_source(_load_repo_manifest(), "rogerebert", scale=5)
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(manifest_path=_write_manifest(tmp, rescaled_ebert))

            pct_mdblist = _mutate_source(_load_repo_manifest(), "mdblist", percent=True)
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(manifest_path=_write_manifest(tmp, pct_mdblist))

            # Stale generated JS file must be detected.
            stale = Path(tmp) / "stale.js"
            stale.write_text(
                build.DEFAULT_OUTPUT_JS.read_text(encoding="utf-8").replace(
                    "silo-rating-logos-style",
                    "stale-style-id",
                ),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(js_path=stale)

    def test_embedded_svgs_and_css_features(self):
        js_text = build.build_js()
        css = _extract_css(js_text)
        uris = re.findall(r'url\("data:image/svg\+xml,([^"]+)"\)', css)
        # Each asset in LOGO_ASSETS should appear exactly once.
        self.assertEqual(len(uris), len(build.LOGO_ASSETS))
        self.assertEqual(len(set(uris)), len(build.LOGO_ASSETS))
        for raw_uri in uris:
            svg_xml = urllib.parse.unquote(raw_uri)
            root = ET.fromstring(svg_xml)
            self.assertTrue(root.tag.endswith("svg"))
            self.assertTrue(root.get("viewBox"))
            self.assertIsNone(root.get("width"))
            self.assertIsNone(root.get("height"))

        # Letterboxd renders its three dots on a transparent background with mask rects intact.
        lb_match = re.search(r'\[data-srl-source="letterboxd"\][^\{]*\{[^\}]*url\("data:image/svg\+xml,([^"]+)"\)', css)
        self.assertIsNotNone(lb_match)
        lb_svg = urllib.parse.unquote(lb_match.group(1))
        self.assertNotIn("#202830", lb_svg)
        self.assertIn("129.847328", lb_svg)

        # Roger Ebert keeps its golden thumbs-up and lightens the RE monogram for dark surfaces.
        re_match = re.search(r'\[data-srl-source="rogerebert"\][^\{]*\{[^\}]*url\("data:image/svg\+xml,([^"]+)"\)', css)
        self.assertIsNotNone(re_match)
        re_svg = urllib.parse.unquote(re_match.group(1))
        self.assertIn("#b99b68", re_svg)
        self.assertIn("#f8f6f1", re_svg)
        self.assertNotIn("#000", re_svg)

        # Embedded CSS/SVG data lives below runtime logic so the JS stays readable at the top.
        self.assertLess(js_text.index("function start()"), js_text.index("function embeddedCss()"))

        # Fallback suffix ::after rule provides empty CSS alt text to prevent screen-reader duplication.
        self.assertIn('content: "Audience" / "";', css)
        self.assertNotIn('content: "Users"', css)

        # Metacritic high/mid/low score tiers color the score text without background boxes.
        self.assertIn("color: var(--srl-mc-color);", css)
        for tier in ("high", "mid", "low"):
            self.assertIn(f'[data-srl-tier="{tier}"]', css)

    def test_generated_script_makes_no_external_requests(self):
        js_text = build.build_js()
        self.assertIn("// @grant        none", js_text)

        # Strip the leading userscript metadata and header comment before checking executable code.
        iife_start = js_text.index("(() => {")
        executable = js_text[iife_start:]

        for forbidden in (
            "XMLHttpRequest",
            "sendBeacon",
            "WebSocket",
            "EventSource",
            "GM_",
            "GM.",
            "importScripts",
        ):
            self.assertNotIn(forbidden, executable)

        # No bare fetch(...) or origFetch(...) calls — only wrapped origFetch passthrough
        # and the single strictly same-origin /api/v2/capabilities/ratings lookup.
        self.assertEqual(re.findall(r"(?<![.\w])fetch\s*\(", executable), [])
        self.assertEqual(re.findall(r"\borigFetch\s*\(", executable), [])

        orig_fetch_calls = re.findall(r"\borigFetch\.[A-Za-z]+\([^;)\n]*(?:\)|\{)", executable)
        allowed_passthrough = "origFetch.apply(scope, arguments)"
        allowed_capabilities = "origFetch.call(scope, origin + CAPABILITIES_PATH, {"
        self.assertTrue(orig_fetch_calls, "expected wrapped origFetch calls")
        for call in orig_fetch_calls:
            self.assertIn(
                call,
                (allowed_passthrough, allowed_capabilities),
                f"unexpected origFetch call: {call!r}",
            )
        self.assertEqual(
            orig_fetch_calls.count(allowed_capabilities),
            1,
            "expected exactly one same-origin capabilities fetch call site",
        )
        self.assertIn('const CAPABILITIES_PATH = "/api/v2/capabilities/ratings";', executable)
        self.assertIn("if (parsed.origin !== origin)", executable)
        self.assertIn('redirect: "manual"', executable)

        urls = re.findall(r"https?://[^\s'\"`<>)]+", executable)
        allowed_namespaces = {
            "http://www.w3.org/2000/svg",
            "http://www.w3.org/1999/xlink",
        }
        unexpected = [u for u in urls if u not in allowed_namespaces]
        self.assertEqual(unexpected, [], f"unexpected external URLs in generated JS: {unexpected}")


if __name__ == "__main__":
    unittest.main()
