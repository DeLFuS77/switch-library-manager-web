"""Adds to the titles of a store what another copy of titledb knows of it.

Usage: merge_titles.py STORE OTHER TARGET

blawar/titledb and borntohonk/titledb have the same files, one for each store and language
(US.en.json), made from the store: {"70010000000001": {"id": "0100000000010000", "name": ...}},
by the NSUID of each product. Neither has everything: a new game or DLC reaches one of them
weeks before the other, and at times one has the product without its title ID, which is as not
having it. So the file of the one changed last (STORE) gets from the other (OTHER):
- the products it does not have, with a title ID and a name;
- the title IDs of the products it has without one.
Everything else stays as the first one says. The other file is optional: one that is missing or
cannot be read is left out, and TARGET, which can be STORE itself, has the titles of the first.
"""
import json
import re
import sys

TITLE_ID = re.compile(r"[0-9a-fA-F]{16}")
NO_TITLE = "0" * 16
# what tells which titles a product has: they go together
ID_FIELDS = ("id", "ids", "rightsId")


def has_title(entry):
    title_id = entry.get("id")
    return isinstance(title_id, str) and bool(TITLE_ID.fullmatch(title_id)) and title_id != NO_TITLE


def merge(store, other):
    """Adds to store what other knows; tells how many products and title IDs were added."""
    products = ids = 0
    for nsu_id, entry in other.items():
        if not isinstance(entry, dict) or not has_title(entry):
            continue
        known = store.get(nsu_id)
        if known is None:
            name = entry.get("name")
            if nsu_id.isdigit() and isinstance(name, str) and name.strip():
                store[nsu_id] = entry
                products += 1
        elif isinstance(known, dict) and not has_title(known):
            for field in ID_FIELDS:
                if entry.get(field):
                    known[field] = entry[field]
            ids += 1
    return products, ids


def read_store(path):
    with open(path, encoding="utf-8-sig") as f:
        store = json.load(f)
    if not isinstance(store, dict) or not store:
        raise ValueError("not a JSON object with titles")
    return store


def main():
    if len(sys.argv) != 4:
        raise SystemExit(__doc__)
    path, other_path, target = sys.argv[1:]
    store = read_store(path)
    try:
        other = read_store(other_path)
    except (OSError, ValueError) as error:
        print(f"::warning::{other_path} is left out: {error}")
        other = {}
    products, ids = merge(store, other)
    # written whole at once: json.dump writes a file of 100 MB piece by piece, far slower
    text = json.dumps(store, ensure_ascii=False, separators=(",", ":"))
    with open(target, "w", encoding="utf-8", newline="\n") as f:
        f.write(text)
    print(f"{target}: {len(store)} products, {products} added and {ids} with the title ID of the other")


if __name__ == "__main__":
    main()
