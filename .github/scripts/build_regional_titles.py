"""Builds titles.regions.json: what the stores of every region tell of each title, apart from titles.json.

titles.json is made by NUT from the US store: a title takes the data of the first store that has it,
so its languages are the ones of a single store. The same game often comes in more languages in
another store (Chinese in Hong Kong, Korean in Korea), and each store sells it with its own NSUID,
the number of its page in the eShop.

This file has, by the title ID of each game and DLC, upper case:
- "languages": the languages of the game in every store together, with the ones of titles.json,
  written as the app writes them (en, ja, zh-hans, zh-hant); only when they are more than the ones
  of titles.json, and never for a DLC (the app keeps no languages of DLC).
- "nsuIds": the NSUID of the title in one store of each zone of Nintendo (Europe, the Americas,
  Australia, Japan, Korea, Hong Kong), by the store it is in ("GB.en": 70010000012345), for links
  to its page in the eShop. China is left out: its eShop is not the one of Nintendo.
A title with neither is left out.

{"0100A1B002C4E000": {"languages": ["en", "ja", "zh-hans"], "nsuIds": {"GB.en": 70010000012345, "JP.ja": 70010000012346}}}

The stores are read one at a time and only what is kept of them stays: the biggest are of over
100 MB.

Usage: python build_regional_titles.py titles.json titledb-folder output.json
"""
import gc
import json
import re
import sys
from pathlib import Path

STORE_FILE = re.compile(r"^([A-Z]{2})\.([a-z]{2})\.json$")

# the store of each zone whose NSUID is kept, in order of preference; another store of the zone
# when the title is in none of them
PREFERRED_STORES = {
    "EU": ["GB.en", "DE.de", "FR.fr", "ES.es", "IT.it", "NL.nl"],
    "US": ["US.en", "CA.en", "MX.es", "BR.pt"],
    "AU": ["AU.en", "NZ.en"],
    "JP": ["JP.ja"],
    "KR": ["KR.ko"],
    "HK": ["HK.zh", "TW.zh"],
}


def zone_of(country):
    """The zone of Nintendo of a country, as the app gives it (web/regions.go regionZone)."""
    if country in ("US", "CA", "MX", "BR", "AR", "CL", "CO", "PE"):
        return "US"
    if country in ("AU", "NZ"):
        return "AU"
    if country in ("JP", "KR", "CN"):
        return country
    if country in ("HK", "TW"):
        return "HK"
    return "EU"


def normalize_language(language):
    """A language as the app writes it (db.NormalizeLanguage): the main language in lower case,
    apart from the two written forms of Chinese; None when it is not a language code."""
    if not isinstance(language, str):
        return None
    language = language.strip().lower().replace("_", "-")
    if not 2 <= len(language) <= 10:
        return None
    primary, _, rest = language.partition("-")
    if not 2 <= len(primary) <= 3 or not primary.isascii() or not primary.isalpha():
        return None
    if primary == "zh" and rest:
        script = rest.partition("-")[0]
        if script in ("hans", "cn", "sg"):
            return "zh-hans"
        if script in ("hant", "tw", "hk", "mo"):
            return "zh-hant"
    return primary


def normalize_languages(languages):
    if not isinstance(languages, list):
        return set()
    return {code for code in map(normalize_language, languages) if code}


def kind_of(title_id):
    """"game", "dlc" or None (an update, or not a title ID)."""
    if len(title_id) != 16:
        return None
    try:
        value = int(title_id, 16)
    except ValueError:
        return None
    if value & 0x1000:
        return "dlc" if value & 0xFFF else None
    return "game" if not value & 0x1FFF else None


def nsu_id_of(value):
    """The NSUID of an entry, a number of 14 digits, or None."""
    if isinstance(value, str) and value.isdigit():
        value = int(value)
    if isinstance(value, int) and not isinstance(value, bool) and 10**13 <= value < 10**14:
        return value
    return None


def store_order(stores):
    """The stores in the order they are read: the preferred one of each zone first."""
    preferred = [store for zone in PREFERRED_STORES.values() for store in zone]
    return sorted(stores, key=lambda store: (preferred.index(store) if store in preferred else len(preferred), store))


def database_languages(titles):
    """The languages of each game of titles.json, by upper case title ID."""
    result = {}
    for key, entry in titles.items():
        if not isinstance(entry, dict):
            continue
        title_id = str(entry.get("id") or key or "").upper()
        if kind_of(title_id) == "game":
            result[title_id] = frozenset(normalize_languages(entry.get("languages")))
    return result


def add_store(store, regional, languages, nsu_ids):
    """Adds what a store tells: the languages of its games and the NSUID of its titles."""
    country = store.split(".")[0]
    zone = zone_of(country)
    for key, entry in regional.items():
        if not isinstance(entry, dict):
            continue
        title_id = str(entry.get("id") or "").upper()
        kind = kind_of(title_id)
        if kind is None:
            continue
        if kind == "game":
            found = normalize_languages(entry.get("languages"))
            if found:
                languages.setdefault(title_id, set()).update(found)
        nsu_id = nsu_id_of(entry.get("nsuId")) or nsu_id_of(key)
        if nsu_id is None or zone == "CN":
            continue
        zones = nsu_ids.setdefault(title_id, {})
        # the first store read of each zone is kept: the preferred one
        if zone not in zones:
            zones[zone] = (store, nsu_id)


def build(database, stores):
    """titles.regions.json from the languages of titles.json (database_languages) and the stores,
    an iterable of (name, store) read one at a time ("GB.en", its entries)."""
    languages, nsu_ids = {}, {}
    for name, regional in stores:
        add_store(name, regional, languages, nsu_ids)
    result = {}
    for title_id in sorted(set(languages) | set(nsu_ids)):
        item = {}
        known = database.get(title_id, frozenset())
        merged = languages.get(title_id, set()) | known
        if merged != known:
            item["languages"] = sorted(merged)
        zones = nsu_ids.get(title_id)
        if zones:
            item["nsuIds"] = {store: nsu_id for store, nsu_id in sorted(zones.values())}
        if item:
            result[title_id] = item
    return result


def read_stores(folder):
    """The stores of a titledb folder, read one at a time, the preferred ones first."""
    names = {}
    for path in folder.glob("*.json"):
        match = STORE_FILE.match(path.name)
        if match:
            names[f"{match.group(1)}.{match.group(2)}"] = path
    for name in store_order(names):
        with open(names[name], encoding="utf-8") as source:
            try:
                regional = json.load(source)
            except ValueError as error:
                print(f"{name}: cannot be read ({error}), left out")
                continue
        if isinstance(regional, dict):
            print(f"{name}: {len(regional)} entries")
            yield name, regional
        del regional
        gc.collect()


def main():
    if len(sys.argv) != 4:
        raise SystemExit(__doc__)
    titles_path, folder, target = sys.argv[1], Path(sys.argv[2]), sys.argv[3]
    with open(titles_path, encoding="utf-8") as source:
        titles = json.load(source)
    database = database_languages(titles)
    del titles
    gc.collect()
    result = build(database, read_stores(folder))
    with open(target, "w", encoding="utf-8") as output:
        json.dump(result, output, separators=(",", ":"), sort_keys=True)
    with_languages = sum(1 for item in result.values() if "languages" in item)
    print(f"{len(result)} titles written to {target}: {with_languages} with more languages")


if __name__ == "__main__":
    main()
