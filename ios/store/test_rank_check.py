import importlib.util
import os
import unittest

spec = importlib.util.spec_from_file_location("rank_check", os.path.join(os.path.dirname(os.path.abspath(__file__)), "rank_check.py"))
rc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rc)

R = [{"trackId": 1, "trackName": "A", "sellerName": "S", "version": "1"}, {"trackId": rc.RIVOLT_ID, "trackName": "Rivolt", "sellerName": "Z", "userRatingCount": 3, "version": "1.5"}]


class RankCheck(unittest.TestCase):
    def test_rank(self):
        self.assertEqual(rc.rank_of(R), 2)
        self.assertIsNone(rc.rank_of(R[:1]))

    def test_top_lines(self):
        self.assertEqual(rc.fmt_top(R)[1], "2. Rivolt | Z | 3 ratings | v1.5")

    def test_url(self):
        u = rc.url("rivian")
        self.assertIn("country=us", u)
        self.assertIn("term=rivian", u)


if __name__ == "__main__":
    unittest.main()
