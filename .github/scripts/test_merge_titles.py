"""Tests of merge_titles.py: what a store gets from the other copy of titledb.

Usage: python -m unittest discover -s .github/scripts -p "test_*.py"
"""
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import merge_titles as merger


class MergeTitlesTest(unittest.TestCase):
    def test_adds_the_products_and_the_title_ids_missing(self):
        store = {
            "70010000000001": {"id": "0100A1B002C4E000", "name": "Comet", "size": 1},
            # known without its title ID, as a game just announced
            "70010000000002": {"id": None, "ids": None, "name": "Harbour", "releaseDate": 20260101},
            "70010000000003": {"id": merger.NO_TITLE, "name": "Lantern"},
        }
        other = {
            "70010000000001": {"id": "0100A1B002C4E000", "name": "Another name", "size": 2},
            "70010000000002": {"id": "0100F2A00D31A000", "ids": ["0100F2A00D31A000"], "name": "Harbour!", "releaseDate": 20250101},
            "70010000000003": {"id": "0100C3D004E6A000", "name": "Lantern"},
            "70050000000004": {"id": "0100A1B002C4F001", "name": "Comet Pack"},
        }
        self.assertEqual(merger.merge(store, other), (1, 2))
        self.assertEqual(store, {
            # what the first one knows stays
            "70010000000001": {"id": "0100A1B002C4E000", "name": "Comet", "size": 1},
            "70010000000002": {"id": "0100F2A00D31A000", "ids": ["0100F2A00D31A000"], "name": "Harbour", "releaseDate": 20260101},
            "70010000000003": {"id": "0100C3D004E6A000", "name": "Lantern"},
            "70050000000004": {"id": "0100A1B002C4F001", "name": "Comet Pack"},
        })

    def test_leaves_out_what_is_not_a_title(self):
        store = {"70010000000001": {"id": None, "name": "Comet"}, "70010000000002": "not an object"}
        before = json.loads(json.dumps(store))
        self.assertEqual(merger.merge(store, {
            "70010000000001": {"id": "XYZ", "name": "Comet"},
            "70010000000002": {"id": "0100F2A00D31A000", "name": "Harbour"},
            "70010000000003": {"id": None, "name": "No ID"},
            "70010000000004": {"id": "0100C3D004E6A000", "name": " "},
            "70010000000005": "not an object",
            "not an NSUID": {"id": "0100C3D004E6A000", "name": "Lantern"},
        }), (0, 0))
        self.assertEqual(store, before)

    def test_a_store_the_other_does_not_have_stays_as_it_is(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "US.en.json"
            broken = Path(folder) / "broken.json"
            store = {"70010000000001": {"id": "0100A1B002C4E000", "name": "Comète"}}
            broken.write_text("{", encoding="utf-8")
            for other in (Path(folder) / "missing.json", broken):
                path.write_text(json.dumps(store), encoding="utf-8")
                with mock.patch("sys.argv", ["merge_titles.py", str(path), str(other), str(path)]), \
                        contextlib.redirect_stdout(io.StringIO()) as output:
                    merger.main()
                self.assertIn("::warning::", output.getvalue())
                self.assertEqual(json.loads(path.read_text(encoding="utf-8")), store)


if __name__ == "__main__":
    unittest.main()
