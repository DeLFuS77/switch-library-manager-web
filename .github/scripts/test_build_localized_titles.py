import json
import os
import subprocess
import sys
import tempfile
import unittest

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "build_localized_titles.py")


class LocalizedCoversTest(unittest.TestCase):
    """A cover of the store that differs from the one of titles.json is kept, the same is not."""

    def run_script(self, base):
        with tempfile.TemporaryDirectory() as folder:
            store = os.path.join(folder, "KR.ko.json")
            with open(store, "w", encoding="utf-8") as f:
                json.dump({
                    "70010000000001": {"id": "0100000000AB0000", "name": "Game A", "iconUrl": "https://img.example/ko-a.jpg", "bannerUrl": "https://img.example/ko-a-banner.jpg", "releaseDate": 20200101},
                    "70010000000002": {"id": "0100000000CD0000", "name": "Game B", "iconUrl": "https://img.example/b.jpg", "bannerUrl": "https://img.example/b-banner.jpg", "releaseDate": 20200101},
                }, f)
            env = dict(os.environ)
            env.pop("BASE_TITLES", None)
            if base is not None:
                path = os.path.join(folder, "titles.json")
                with open(path, "w", encoding="utf-8") as f:
                    json.dump(base, f)
                env["BASE_TITLES"] = path
            target = os.path.join(folder, "titles.ko.json")
            subprocess.run([sys.executable, "-I", SCRIPT, store, target], check=True, env=env, capture_output=True)
            with open(target, encoding="utf-8") as f:
                return json.load(f)

    def test_covers_that_differ(self):
        result = self.run_script({
            "1": {"id": "0100000000AB0000", "iconUrl": "https://img.example/us-a.jpg", "bannerUrl": "https://img.example/us-a-banner.jpg"},
            "2": {"id": "0100000000CD0000", "iconUrl": "https://img.example/b.jpg", "bannerUrl": "https://img.example/b-banner.jpg"},
        })
        self.assertEqual(result["0100000000AB0000"]["iconUrl"], "https://img.example/ko-a.jpg")
        self.assertEqual(result["0100000000AB0000"]["bannerUrl"], "https://img.example/ko-a-banner.jpg")
        self.assertNotIn("iconUrl", result["0100000000CD0000"])
        self.assertNotIn("bannerUrl", result["0100000000CD0000"])

    def test_no_covers_without_base(self):
        result = self.run_script(None)
        self.assertNotIn("iconUrl", result["0100000000AB0000"])
        self.assertNotIn("bannerUrl", result["0100000000AB0000"])


if __name__ == "__main__":
    unittest.main()
