"""Tests for extras/build.py across its public module and artifact seams."""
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
    match = re.search(r'\[\s*"\[data-srl-source\]', js_text)
    if not match:
        raise AssertionError("generated JS is missing embedded CSS line array")
    lines, _ = json.JSONDecoder().raw_decode(js_text, match.start())
    return "\n".join(lines)


class RatingLogoBuilderTest(unittest.TestCase):
    def test_committed_js_matches_manifest_and_logos(self):
        build.check_js()
        self.assertEqual(build.main(["--check"]), 0)

    def test_manifest_drift_and_invalid_scales_are_rejected(self):
        base = _load_repo_manifest()

        with tempfile.TemporaryDirectory() as tmp:
            # Redeclaring built-in Rating Source IDs fails loudly through build_js.
            for builtin_id, builtin_name in (("tmdb", "TMDB"), ("imdb", "IMDb")):
                redeclared = copy.deepcopy(base)
                redeclared["capabilities"][0]["metadata"]["rating_sources"].append(
                    {"id": builtin_id, "name": builtin_name, "label": builtin_name, "scale": 10}
                )
                with self.assertRaisesRegex(ValueError, "redeclares built-in id"):
                    build.build_js(manifest_path=_write_manifest(tmp, redeclared))

            # Redeclaring companion plugin Rating Source IDs fails loudly through build_js.
            redeclared_companion = copy.deepcopy(base)
            redeclared_companion["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "anilist", "name": "AniList", "label": "AniList", "scale": 100, "percent": True}
            )
            with self.assertRaisesRegex(ValueError, "redeclares companion id"):
                build.build_js(manifest_path=_write_manifest(tmp, redeclared_companion))

            # Adding an unmapped Rating Source fails loudly.
            added = copy.deepcopy(base)
            added["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "new_source", "name": "New", "label": "New", "scale": 10}
            )
            with self.assertRaisesRegex(ValueError, "unmapped IDs"):
                build.build_js(manifest_path=_write_manifest(tmp, added))

            # Duplicate rating source ID fails loudly.
            dup_id = copy.deepcopy(base)
            dup_id["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "letterboxd", "name": "Letterboxd 2", "label": "Letterboxd 2", "scale": 5}
            )
            with self.assertRaisesRegex(ValueError, "duplicate rating_sources id"):
                build.build_js(manifest_path=_write_manifest(tmp, dup_id))

            # Renaming a labelled Rating Source away from its logo prefix fails.
            renamed = _mutate_source(base, "rt_audience", name="Popcornmeter")
            with self.assertRaisesRegex(ValueError, "logo prefix"):
                build.build_js(manifest_path=_write_manifest(tmp, renamed))

            # Leaving a blank suffix after a logo prefix fails.
            blank_suffix = _mutate_source(base, "rt_audience", name="RT   ")
            with self.assertRaisesRegex(ValueError, "blank suffix"):
                build.build_js(manifest_path=_write_manifest(tmp, blank_suffix))

            # Removing a mapped Rating Source without updating build.py fails.
            removed = copy.deepcopy(base)
            sources = removed["capabilities"][0]["metadata"]["rating_sources"]
            removed["capabilities"][0]["metadata"]["rating_sources"] = [
                src for src in sources if src["id"] != "myanimelist"
            ]
            with self.assertRaisesRegex(ValueError, "absent from manifest"):
                build.build_js(manifest_path=_write_manifest(tmp, removed))

            # Duplicate display names colliding with built-ins, companion sources, or another source fail.
            for colliding_name in ("IMDb", "TMDB", "AniList", "Letterboxd"):
                dup_name = _mutate_source(base, "rogerebert", name=colliding_name)
                with self.assertRaisesRegex(ValueError, "duplicate display name"):
                    build.build_js(manifest_path=_write_manifest(tmp, dup_name))

            # Invalid scales (<= 0 or boolean) fail loudly.
            for bad_scale in (0, -5, True):
                invalid_scale = _mutate_source(base, "letterboxd", scale=bad_scale)
                with self.assertRaisesRegex(ValueError, "invalid scale"):
                    build.build_js(manifest_path=_write_manifest(tmp, invalid_scale))

            # Dropping percent=true or changing scale!=100 on a Rotten Tomatoes source fails.
            bad_rt_pct = _mutate_source(base, "rt_critic", percent=False)
            with self.assertRaisesRegex(ValueError, "percent=true and scale=100"):
                build.build_js(manifest_path=_write_manifest(tmp, bad_rt_pct))

            bad_rt_scale = _mutate_source(base, "rt_audience", scale=10)
            with self.assertRaisesRegex(ValueError, "percent=true and scale=100"):
                build.build_js(manifest_path=_write_manifest(tmp, bad_rt_scale))

            # Setting percent=true on a Metacritic source fails.
            bad_mc = _mutate_source(base, "metacritic", percent=True)
            with self.assertRaisesRegex(ValueError, "must not use percent=true"):
                build.build_js(manifest_path=_write_manifest(tmp, bad_mc))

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

            # Changing a non-tiered source's scale or percent flag updates the catalog and fails check.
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
        # 9 base logos (RT critic & audience share rt_brand) + 4 RT tier logos = 13 distinct SVGs.
        self.assertEqual(len(uris), 13)
        self.assertEqual(len(set(uris)), 13)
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

        # AniList embeds its tight-cropped two-tone AL mark and registers 0-100% formatting.
        al_match = re.search(r'\[data-srl-source="anilist"\][^\{]*\{[^\}]*url\("data:image/svg\+xml,([^"]+)"\)', css)
        self.assertIsNotNone(al_match)
        al_svg = urllib.parse.unquote(al_match.group(1))
        self.assertIn("#02a9ff", al_svg)
        self.assertIn("#fefefe", al_svg)
        self.assertIn("viewBox='18.331 34.792 135.955 102.559'", al_svg)
        self.assertIn('"anilist": {', js_text)
        self.assertIn('"name": "AniList"', js_text)

        # Embedded SVG data lives below runtime logic so the generated JS stays readable at the top.
        first_svg_offset = js_text.index("data:image/svg+xml,")
        self.assertGreater(first_svg_offset, js_text.index("MutationObserver"))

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

        # No bare fetch(...) calls outside the wrapped fetch reference.
        self.assertEqual(re.findall(r"(?<![.\w])fetch\s*\(", executable), [])

        urls = re.findall(r"https?://[^\s'\"`<>)]+", executable)
        allowed_namespaces = {
            "http://www.w3.org/2000/svg",
            "http://www.w3.org/1999/xlink",
        }
        unexpected = [u for u in urls if u not in allowed_namespaces]
        self.assertEqual(unexpected, [], f"unexpected external URLs in generated JS: {unexpected}")


if __name__ == "__main__":
    unittest.main()
