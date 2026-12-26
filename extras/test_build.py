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
    def test_manifest_drift_is_rejected(self):
        base = _load_repo_manifest()

        with tempfile.TemporaryDirectory() as tmp:
            # Adding an unmapped Rating Source fails loudly.
            added = copy.deepcopy(base)
            added["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "new_source", "name": "New", "label": "New", "scale": 10}
            )
            with self.assertRaisesRegex(ValueError, "unmapped IDs"):
                build.build_js(manifest_path=_write_manifest(tmp, added))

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

    def test_check_js_detects_name_and_file_drift_but_ignores_plugin_version(self):
        with tempfile.TemporaryDirectory() as tmp:
            # Bumping plugin version alone should not require regenerating logos.
            bumped = _load_repo_manifest()
            bumped["version"] = "9.9.9"
            build.check_js(manifest_path=_write_manifest(tmp, bumped))

            # Changing a Rating Source display name must be detected.
            mutated = _mutate_source(_load_repo_manifest(), "myanimelist", name="MyAnimeList")
            with self.assertRaisesRegex(ValueError, "differs from build.py"):
                build.check_js(manifest_path=_write_manifest(tmp, mutated))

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
        # 10 base logos + 2 rotten RT logos = 12 distinct SVGs.
        self.assertEqual(len(uris), 12)
        self.assertEqual(len(set(uris)), 12)
        for raw_uri in uris:
            svg_xml = urllib.parse.unquote(raw_uri)
            root = ET.fromstring(svg_xml)
            self.assertTrue(root.tag.endswith("svg"))
            self.assertTrue(root.get("viewBox"))
            self.assertIsNone(root.get("width"))
            self.assertIsNone(root.get("height"))

    def test_generated_script_makes_no_external_requests(self):
        js_text = build.build_js()
        self.assertIn("// @grant        none", js_text)

        # Strip the leading userscript metadata and header comment before checking executable code.
        executable = js_text[js_text.index("(() => {"):]
        urls = re.findall(r"https?://[^\s'\"`<>)]+", executable)
        allowed_namespaces = {
            "http://www.w3.org/2000/svg",
            "http://www.w3.org/1999/xlink",
        }
        unexpected = [u for u in urls if u not in allowed_namespaces]
        self.assertEqual(unexpected, [], f"unexpected external URLs in generated JS: {unexpected}")


if __name__ == "__main__":
    unittest.main()
