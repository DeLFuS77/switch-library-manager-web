"""Tests of build_regional_titles.py: the languages of every store and the NSUID of each zone.

Usage: python -m unittest discover -s .github/scripts -p "test_*.py"
"""
import json
import tempfile
import unittest
from pathlib import Path

import build_regional_titles as builder


class RegionalTitlesTest(unittest.TestCase):
    def test_joins_the_languages_and_keeps_an_nsuid_for_each_zone(self):
        titles = {
            "0100a1b002c4e000": {"id": "0100A1B002C4E000", "languages": ["en", "ja"]},
            "0100f2a00d31a000": {"id": "0100F2A00D31A000", "languages": ["en", "ja", "zh-Hans"]},
        }
        stores = [
            ("US.en", {"70010000000001": {"id": "0100A1B002C4E000", "nsuId": 70010000000001, "languages": ["en-US", "ja"]}}),
            ("GB.en", {"70010000000002": {"id": "0100a1b002c4e000", "nsuId": 70010000000002, "languages": ["en", "ja"]},
                       "70010000000003": {"id": "0100A1B002C4F001", "nsuId": 70010000000003}}),
            # a second store of Europe: its NSUID is not kept, its languages are
            ("DE.de", {"70010000000004": {"id": "0100A1B002C4E000", "nsuId": 70010000000004, "languages": ["de"]}}),
            ("HK.zh", {"70010000000005": {"id": "0100A1B002C4E000", "nsuId": 70010000000005, "languages": ["zh-Hant", "zh-CN"]},
                       "70010000000006": {"id": "0100F2A00D31A000", "nsuId": 70010000000006, "languages": ["zh-hans", "en", "ja"]}}),
            # China: languages, but no link
            ("CN.zh", {"70010000000007": {"id": "0100A1B002C4E000", "nsuId": 70010000000007, "languages": ["zh"]}}),
        ]
        result = builder.build(builder.database_languages(titles), stores)
        self.assertEqual(result, {
            "0100A1B002C4E000": {
                "languages": ["de", "en", "ja", "zh", "zh-hans", "zh-hant"],
                "nsuIds": {"GB.en": 70010000000002, "HK.zh": 70010000000005, "US.en": 70010000000001},
            },
            # a DLC has no languages, only its NSUID
            "0100A1B002C4F001": {"nsuIds": {"GB.en": 70010000000003}},
            # the same languages as titles.json are not written
            "0100F2A00D31A000": {"nsuIds": {"HK.zh": 70010000000006}},
        })

    def test_leaves_out_updates_and_what_is_not_a_title(self):
        stores = [("US.en", {
            "70010000000010": {"id": "0100A1B002C4E800", "nsuId": 70010000000010, "languages": ["en"]},
            "70010000000011": {"id": None, "nsuId": 70010000000011},
            "70010000000012": {"id": "XYZ"},
            "x": "not an object",
            # an NSUID that is not one is left out, the languages stay
            "bad": {"id": "0100F2A00D31A000", "nsuId": "70", "languages": ["ko"]},
        })]
        self.assertEqual(builder.build({}, stores), {"0100F2A00D31A000": {"languages": ["ko"]}})

    def test_language_codes_as_the_app_writes_them(self):
        for tag, code in {"en-US": "en", "es-419": "es", "fr-CA": "fr", "pt-BR": "pt", "zh-TW": "zh-hant", "zh-HK": "zh-hant",
                          "zh-Hans": "zh-hans", "zh": "zh", "EN": "en", "": None, "1a": None, None: None}.items():
            self.assertEqual(builder.normalize_language(tag), code, tag)
        self.assertEqual(builder.zone_of("CA"), "US")
        self.assertEqual(builder.zone_of("TW"), "HK")
        self.assertEqual(builder.zone_of("SE"), "EU")
        self.assertEqual(builder.store_order(["SE.sv", "DE.de", "JP.ja", "GB.en", "US.en"]), ["GB.en", "DE.de", "US.en", "JP.ja", "SE.sv"])

    def test_reads_the_stores_of_a_folder(self):
        with tempfile.TemporaryDirectory() as folder:
            folder = Path(folder)
            (folder / "titles.json").write_text(json.dumps({"0100A1B002C4E000": {"id": "0100A1B002C4E000", "languages": ["en"]}}), encoding="utf-8")
            (folder / "SE.sv.json").write_text(json.dumps({"70010000000020": {"id": "0100A1B002C4E000", "nsuId": 70010000000020, "languages": ["sv"]}}), encoding="utf-8")
            (folder / "FR.fr.json").write_text(json.dumps({"70010000000021": {"id": "0100A1B002C4E000", "nsuId": 70010000000021, "languages": ["fr"]}}), encoding="utf-8")
            (folder / "KR.ko.json").write_text("not json", encoding="utf-8")
            stores = list(builder.read_stores(folder))
            self.assertEqual([name for name, _ in stores], ["FR.fr", "SE.sv"])
            result = builder.build({"0100A1B002C4E000": frozenset({"en"})}, iter(stores))
            self.assertEqual(result, {"0100A1B002C4E000": {"languages": ["en", "fr", "sv"], "nsuIds": {"FR.fr": 70010000000021}}})


if __name__ == "__main__":
    unittest.main()
