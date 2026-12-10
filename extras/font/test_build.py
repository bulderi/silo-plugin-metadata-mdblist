"""Tests for extras/font/build.py through its public module interface."""
import copy
import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import build  # noqa: E402


def _write_manifest(tmp_dir: str, doc: dict) -> Path:
    path = Path(tmp_dir) / "manifest.json"
    path.write_text(json.dumps(doc), encoding="utf-8")
    return path


def _load_repo_manifest() -> dict:
    return json.loads(build.DEFAULT_MANIFEST.read_text(encoding="utf-8"))


def _apply_lookup(lookups, lookup_index: int, glyphs: list[str]) -> list[str]:
    """Minimal GSUB evaluator for the lookup types our logo rules compile to
    (SingleSubst=1, LigatureSubst=4, ChainContextSubst=6 Format 3).
    """
    lookup = lookups[lookup_index]
    ltype = lookup.LookupType

    def run_at(seq: list[str], pos: int) -> tuple[list[str], int] | None:
        for subtable in lookup.SubTable:
            if ltype == 1:
                replacement = subtable.mapping.get(seq[pos])
                if replacement is not None:
                    return seq[:pos] + [replacement] + seq[pos + 1:], pos + 1
            elif ltype == 4:
                for lig in subtable.ligatures.get(seq[pos], []):
                    comp = list(lig.Component)
                    if seq[pos + 1:pos + 1 + len(comp)] == comp:
                        return seq[:pos] + [lig.LigGlyph] + seq[pos + 1 + len(comp):], pos + 1
            elif ltype == 6 and subtable.Format == 3:
                back = subtable.BacktrackCoverage
                inp = subtable.InputCoverage
                ahead = subtable.LookAheadCoverage
                if pos < len(back) or pos + len(inp) + len(ahead) > len(seq):
                    continue
                if any(seq[pos - 1 - i] not in cov.glyphs for i, cov in enumerate(back)):
                    continue
                if any(seq[pos + i] not in cov.glyphs for i, cov in enumerate(inp)):
                    continue
                if any(seq[pos + len(inp) + i] not in cov.glyphs for i, cov in enumerate(ahead)):
                    continue
                if not subtable.SubstLookupRecord:
                    # Ignore rule matched: leave input untouched and advance.
                    return seq, pos + 1
                updated = list(seq)
                for rec in subtable.SubstLookupRecord:
                    target_pos = pos + rec.SequenceIndex
                    nested = _apply_lookup_at(lookups, rec.LookupListIndex, updated, target_pos)
                    if nested is not None:
                        updated = nested
                return updated, pos + 1
        return None

    out = list(glyphs)
    pos = 0
    while pos < len(out):
        step = run_at(out, pos)
        if step is None:
            pos += 1
        else:
            out, pos = step
    return out


def _apply_lookup_at(lookups, lookup_index: int, seq: list[str], pos: int) -> list[str] | None:
    lookup = lookups[lookup_index]
    if lookup.LookupType != 4:
        return None
    for subtable in lookup.SubTable:
        for lig in subtable.ligatures.get(seq[pos], []):
            comp = list(lig.Component)
            if seq[pos + 1:pos + 1 + len(comp)] == comp:
                return seq[:pos] + [lig.LigGlyph] + seq[pos + 1 + len(comp):]
    return None


def _shape_feature(font, feature_tag: str, text: str) -> list[str]:
    cmap = font.getBestCmap()
    glyphs = [cmap[ord(ch)] for ch in text]
    gsub = font["GSUB"].table
    lookups = gsub.LookupList.Lookup
    for record in gsub.FeatureList.FeatureRecord:
        if record.FeatureTag != feature_tag:
            continue
        for idx in record.Feature.LookupListIndex:
            glyphs = _apply_lookup(lookups, idx, glyphs)
    return glyphs


class RatingLogoBuilderTest(unittest.TestCase):
    def test_committed_css_matches_manifest_and_logos(self):
        build.check_css()
        self.assertEqual(build.main(["--check"]), 0)

    def test_resolve_marks_reads_declared_names_from_manifest(self):
        marks = build.resolve_marks()
        self.assertEqual(
            marks,
            {
                "IMDb": ("IMDb", "imdb"),
                "Letterboxd": ("Letterboxd", "letterboxd"),
                "RT": ("RT", "rt"),
                "RT Audience": ("RT", "rt"),
                "Metacritic": ("Metacritic", "metacritic"),
                "MC Users": ("MC", "metacritic"),
                "MAL": ("MAL", "mal"),
                "MDBList": ("MDBList", "mdblist"),
            },
        )

    def test_manifest_drift_is_rejected(self):
        base = _load_repo_manifest()

        with tempfile.TemporaryDirectory() as tmp:
            # Adding an unmapped Rating Source fails loudly.
            added = copy.deepcopy(base)
            added["capabilities"][0]["metadata"]["rating_sources"].append(
                {"id": "new_source", "name": "New", "label": "New", "scale": 10}
            )
            with self.assertRaisesRegex(ValueError, "unmapped IDs"):
                build.resolve_marks(_write_manifest(tmp, added))

            # Renaming a labelled Rating Source away from its logo prefix fails.
            renamed = copy.deepcopy(base)
            for src in renamed["capabilities"][0]["metadata"]["rating_sources"]:
                if src["id"] == "rt_audience":
                    src["name"] = "Popcornmeter"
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

    def test_check_css_detects_stale_rules_and_stale_font(self):
        with tempfile.TemporaryDirectory() as tmp:
            stale_css = Path(tmp) / "stale.css"
            stale_css.write_text(
                build.DEFAULT_OUTPUT_CSS.read_text(encoding="utf-8").replace(
                    'font-feature-settings: "ss01";',
                    'font-feature-settings: "ss02";',
                ),
                encoding="utf-8",
            )
            with self.assertRaisesRegex(ValueError, "CSS rules or header differ"):
                build.check_css(css_path=stale_css)

            # Changing a direct Rating Source display name changes the GSUB table.
            mutated = _load_repo_manifest()
            for src in mutated["capabilities"][0]["metadata"]["rating_sources"]:
                if src["id"] == "myanimelist":
                    src["name"] = "MyAnimeList"
            with self.assertRaisesRegex(ValueError, "embedded font table"):
                build.check_css(manifest_path=_write_manifest(tmp, mutated))

    def test_built_font_shapes_whole_names_and_preserves_partial_marks(self):
        font = build.build_font()
        cmap = font.getBestCmap()

        expected_keys = {"imdb", "letterboxd", "rt", "metacritic", "mal", "mdblist"}
        colr_layers = font["COLR"].ColorLayers
        for key in expected_keys:
            for suffix in ("", ".sm"):
                glyph_name = f"logo.{key}{suffix}"
                self.assertIn(glyph_name, colr_layers)
                self.assertGreater(len(colr_layers[glyph_name]), 0)
                self.assertGreater(font["glyf"][glyph_name].numberOfContours, 0)

        # Whole names replace cleanly under both liga and rlig.
        for feature in ("liga", "rlig"):
            for text, want_logo in [
                ("IMDb", "logo.imdb"),
                ("Letterboxd", "logo.letterboxd"),
                ("RT", "logo.rt"),
                ("Metacritic", "logo.metacritic"),
                ("MAL", "logo.mal"),
                ("MDBList", "logo.mdblist"),
            ]:
                self.assertEqual(_shape_feature(font, feature, text), [want_logo], (feature, text))

            # Labelled marks replace only the brand prefix and keep the suffix.
            self.assertEqual(
                _shape_feature(font, feature, "RT Audience"),
                ["logo.rt"] + [cmap[ord(c)] for c in " Audience"],
            )
            self.assertEqual(
                _shape_feature(font, feature, "MC Users"),
                ["logo.metacritic"] + [cmap[ord(c)] for c in " Users"],
            )

            # Partial names, prefixed names, and text-only sources keep plain text.
            for plain in ("RT Top Critics", "My RT", "MC", "Roger Ebert", "IMDb Pro"):
                self.assertEqual(
                    _shape_feature(font, feature, plain),
                    [cmap[ord(c)] for c in plain],
                    (feature, plain),
                )

        # ss01 maps every logo glyph to its small variant.
        gsub = font["GSUB"].table
        ss01_lookups = [
            idx
            for rec in gsub.FeatureList.FeatureRecord
            if rec.FeatureTag == "ss01"
            for idx in rec.Feature.LookupListIndex
        ]
        self.assertTrue(ss01_lookups)
        for key in expected_keys:
            glyphs = [f"logo.{key}"]
            for idx in ss01_lookups:
                glyphs = _apply_lookup(gsub.LookupList.Lookup, idx, glyphs)
            self.assertEqual(glyphs, [f"logo.{key}.sm"])


if __name__ == "__main__":
    unittest.main()
