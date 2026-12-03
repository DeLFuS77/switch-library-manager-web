"""Builds a compact titles.<lang>.json (title ID -> name/description) from titledb regional files.

Usage: build_localized_titles.py SOURCE TARGET [MORE_SOURCES...]
With BASE_TITLES set to titles.json, a title whose cover in the store differs from the one of
titles.json (the US store) keeps it as iconUrl, for covers in the language of the interface
(#218); covers that are the same are left out, to keep the file small.
A language sold in several stores (Chinese: mainland China, Hong Kong, Taiwan) takes the titles of
all of them; a title found in several keeps the one of the first store.
"""
import json
import os
import sys

target = sys.argv[2]
sources = [path for path in [sys.argv[1]] + sys.argv[3:] if os.path.isfile(path)]

# Several store entries can share a title ID (bundles, "retail only" listings). Prefer the
# original listing: the one with a release date and the lowest store ID.
def preference(item):
    nsu_id, entry = item
    try:
        store_id = int(entry.get("nsuId") or nsu_id)
    except ValueError:
        store_id = float("inf")
    return (not entry.get("releaseDate"), store_id)


def base_icons(path):
    """The cover of each title of titles.json, by upper case title ID."""
    if not path or not os.path.isfile(path):
        return {}
    with open(path, encoding="utf-8") as f:
        titles = json.load(f)
    icons = {}
    for key, entry in titles.items():
        if isinstance(entry, dict):
            title_id = (entry.get("id") or key or "").upper()
            icons[title_id] = (entry.get("iconUrl") or "").strip()
    return icons


def titles_of(path, icons=None):
    with open(path, encoding="utf-8") as f:
        regional = json.load(f)
    titles = {}
    for _, entry in sorted(regional.items(), key=preference, reverse=True):
        title_id = (entry.get("id") or "").upper()
        name = (entry.get("name") or "").strip()
        if len(title_id) != 16 or not name:
            continue
        # sorted from least to most preferred, so the preferred entry is written last
        item = {"name": name}
        description = (entry.get("description") or "").strip()
        if description:
            item["description"] = description
        icon = (entry.get("iconUrl") or "").strip()
        if icons is not None and icon.startswith("https://") and icon != icons.get(title_id, ""):
            item["iconUrl"] = icon
        titles[title_id] = item
    return titles


icons = base_icons(os.environ.get("BASE_TITLES")) or None
result = {}
for path in sources:
    titles = titles_of(path, icons)
    added = 0
    for title_id, item in titles.items():
        if title_id not in result:
            result[title_id] = item
            added += 1
    print(f"{path}: {len(titles)} titles, {added} new")

if not result:
    raise SystemExit("no localized titles found in " + ", ".join(sources or sys.argv[1:2]))
with open(target, "w", encoding="utf-8") as f:
    json.dump(result, f, ensure_ascii=False, separators=(",", ":"))
print(f"{len(result)} localized titles written to {target}")
