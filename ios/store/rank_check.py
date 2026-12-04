#!/usr/bin/env python3
"""Where does Rivolt rank for a search term in the US App Store? Anyone can rerun it: python3 -I ios/store/rank_check.py [term]

Uses Apple's public iTunes Search API (no key): https://itunes.apple.com/search?term=rivian&country=us&entity=software&limit=200.
Its order follows the App Store's search closely but is not guaranteed to equal what the App Store app shows on a given phone
(personalisation, caching), so record this method and the full top-10 list with every reading, and check by hand in the App Store app too.
Prints the top 10 (rank, name, seller, rating count, version) and Rivolt's rank, or "not in the first N".
"""
import json
import sys
import urllib.parse
import urllib.request

RIVOLT_ID = 6825161352
LIMIT = 200


def url(term, limit=LIMIT):
    q = urllib.parse.urlencode({"term": term, "country": "us", "entity": "software", "limit": limit})
    return "https://itunes.apple.com/search?" + q


def rank_of(results, track_id=RIVOLT_ID):
    """1-based position of track_id in results, or None."""
    for i, r in enumerate(results, 1):
        if r.get("trackId") == track_id:
            return i
    return None


def fmt_top(results, n=10):
    return ["%d. %s | %s | %s ratings | v%s" % (i, r.get("trackName"), r.get("sellerName"), r.get("userRatingCount", 0), r.get("version"))
            for i, r in enumerate(results[:n], 1)]


def main(argv):
    term = argv[0] if argv else "rivian"
    with urllib.request.urlopen(url(term), timeout=30) as f:
        results = json.load(f)["results"]
    print("term=%r storefront=us source=iTunes Search API, %d results" % (term, len(results)))
    print("\n".join(fmt_top(results)))
    r = rank_of(results)
    print("Rivolt rank: %s" % (r if r else "not in the first %d" % len(results)))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
