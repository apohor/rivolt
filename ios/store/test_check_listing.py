import importlib.util
import os
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
_spec = importlib.util.spec_from_file_location("check_listing", os.path.join(HERE, "check_listing.py"))
cl = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(cl)


def good():
    with open(os.path.join(HERE, "listing.md"), encoding="utf-8") as f:
        return f.read()


def replace_section(text, name, body):
    s = cl.sections(text)
    return text.replace(f"## {name}\n{s[name]}", f"## {name}\n{body}")


class ListingTests(unittest.TestCase):
    def test_the_committed_listing_is_clean(self):
        self.assertEqual(cl.check(good()), [])

    def test_whats_new_equal_to_the_previous_versions_fails(self):
        same = cl.sections(good())["What's New"]
        self.assertTrue(any("What's New" in p and "previous" in p for p in cl.check(good(), previous_whats_new=same + "\n")))
        self.assertTrue(any("previous" in p for p in cl.check(good(), previous_whats_new=" ".join(same.split()))))
        self.assertEqual(cl.check(good(), previous_whats_new="Something else."), [])
        self.assertEqual(cl.check(good()), [])

    def test_over_a_limit_fails(self):
        for name, limit in cl.LIMITS.items():
            bad = replace_section(good(), name, "x" * (limit + 1))
            self.assertTrue(any(name in p and "limit" in p for p in cl.check(bad)), name)

    def test_at_the_limit_passes(self):
        for name, limit in (("Name", 30), ("Subtitle", 30), ("Promotional text", 170)):
            self.assertEqual(cl.check(replace_section(good(), name, "x" * limit)), [], name)

    def test_review_notes_never_carry_credentials(self):
        a = replace_section(good(), "Review notes", "Sign in as the test account, password hunter2.")
        self.assertTrue(any("password" in p for p in cl.check(a)))
        b = replace_section(good(), "Review notes", "Sign in as someone@example.com.")
        self.assertTrue(any("email" in p for p in cl.check(b)))
        # The description may say what the app never sees; only the review notes are checked.
        self.assertIn("password", cl.sections(good())["Description"])

    def test_keywords_have_no_spaces_after_commas(self):
        self.assertTrue(any("Keywords" in p for p in cl.check(replace_section(good(), "Keywords", "EV, truck"))))

    def test_a_missing_section_fails(self):
        self.assertTrue(any("Subtitle" in p for p in cl.check(good().replace("## Subtitle", "## Subtitl"))))

    def test_captions_keep_out_banned_words(self):
        bad = replace_section(good(), "Screenshot captions", "1. A secure view of your truck\n2. Exact numbers")
        probs = cl.check(bad)
        self.assertTrue(any("'secure'" in p for p in probs))
        self.assertTrue(any("'exact'" in p for p in probs))

    def test_captions_keep_out_banned_phrases(self):
        for cap in ("Charges priced at your own rate", "An unofficial Rivian app"):
            bad = replace_section(good(), "Screenshot captions", f"1. {cap}\n")
            self.assertTrue(any("banned phrase" in p for p in cl.check(bad)), cap)

    def test_the_captions_match_the_shots_the_pipeline_frames_and_uploads(self):
        """listing.md's numbered captions, store_shots.py's SHOTS (names and headlines) and asc_listing.py's SHOT_ORDER are one
        list in one order: a shot added in one place and not the others would upload under the wrong caption. store_shots.py needs
        Pillow, so its SHOTS are read from the source rather than imported."""
        import ast
        import re
        caps = [re.sub(r"^\d+\.\s*", "", l) for l in cl.sections(good())["Screenshot captions"].splitlines() if re.match(r"^\d+\.\s", l)]
        src = open(os.path.join(HERE, "..", "tools", "store_shots.py"), encoding="utf-8").read()
        shots = next(n.value for n in ast.parse(src).body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "SHOTS")
        names = [c.args[0].value for c in shots.elts]
        def caption(c):
            pro = any(k.arg == "pro" and k.value.value for k in c.keywords)
            return ("Pro · " if pro else "") + c.args[2].value.replace("{", "").replace("}", "")
        heads = [caption(c) for c in shots.elts]
        al_spec = importlib.util.spec_from_file_location("asc_listing", os.path.join(HERE, "asc_listing.py"))
        al = importlib.util.module_from_spec(al_spec)
        al_spec.loader.exec_module(al)
        self.assertEqual(heads, caps)
        self.assertEqual(names, al.SHOT_ORDER)

    def test_the_pro_tag_text_reads_on_its_accent_in_both_themes(self):
        """store_shots.py's "Pro" pill: on_accent text on the accent fill is at least 4.5:1 (WCAG AA for small text) in each palette."""
        import ast
        src = open(os.path.join(HERE, "..", "tools", "store_shots.py"), encoding="utf-8").read()
        node = next(n.value for n in ast.parse(src).body if isinstance(n, ast.Assign) and getattr(n.targets[0], "id", "") == "PALETTE")
        palette = ast.literal_eval(node)

        def lum(c):
            def ch(v):
                v /= 255
                return v / 12.92 if v <= 0.03928 else ((v + 0.055) / 1.055) ** 2.4
            return 0.2126 * ch(c[0]) + 0.7152 * ch(c[1]) + 0.0722 * ch(c[2])

        for mode, pal in palette.items():
            hi, lo = sorted([lum(pal["accent"]), lum(pal["on_accent"])], reverse=True)
            self.assertGreaterEqual((hi + 0.05) / (lo + 0.05), 4.5, mode)


if __name__ == "__main__":
    unittest.main()
