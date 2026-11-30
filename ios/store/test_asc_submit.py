import importlib.util
import os
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))


def _mod(name):
    s = importlib.util.spec_from_file_location(name, os.path.join(HERE, name + ".py"))
    m = importlib.util.module_from_spec(s)
    s.loader.exec_module(m)
    return m


sb = _mod("asc_submit")
SPEC = _mod("asc_spec").load(os.path.join(HERE, "asc-openapi-subset.json"))
with open(os.path.join(HERE, "subscriptions.md"), encoding="utf-8") as _f:
    MD = _f.read()

ITEMS = {  # what the four items point at
    "ver": ("appStoreVersion", "V1"), "grp": ("subscriptionGroupVersion", "GV1"),
    "mon": ("subscriptionVersion", "SVm"), "yr": ("subscriptionVersion", "SVy"),
}


def node(link, iid, state="READY_FOR_REVIEW"):
    kind, id_ = link
    return {"id": iid, "attributes": {"state": state}, "relationships": {kind: {"data": {"type": sb.KINDS.get(kind, kind), "id": id_}}}}


class FakeApi:
    def __init__(self, submissions=None, version_state="PREPARE_FOR_SUBMISSION", build=True, sub_state="READY_TO_SUBMIT",
                 sub_versions=True):
        self.submissions = submissions if submissions is not None else []  # [{id, state, items:[node...]}]
        self.version_state, self.build, self.sub_state, self.sub_versions, self.calls = version_state, build, sub_state, sub_versions, []

    def request(self, method, path, body=None):
        self.calls.append((method, path, body))
        if method != "GET":
            if method == "POST" and path == "/v1/reviewSubmissions":
                return 201, {"data": {"id": "NEWSUB", "attributes": {}}}
            if method == "POST":
                return 201, {"data": {"id": "NEWITEM", "attributes": {}}}
            return 200, {"data": {"id": path.rsplit("/", 1)[1], "attributes": {}}}
        if path.startswith("/v1/apps?filter"):
            return 200, {"data": [{"id": "APP", "attributes": {}}]}
        if path.startswith("/v1/apps/APP/appStoreVersions"):
            doc = {"data": [{"id": "V1", "attributes": {"versionString": "1.5.1", "appVersionState": self.version_state, "appStoreState": self.version_state}}]}
            if self.build:
                doc["included"] = [{"type": "builds", "id": "B", "attributes": {"version": "111"}}]
            return 200, doc
        if path.startswith("/v1/apps/APP/subscriptionGroups"):
            return 200, {"data": [{"id": "G1", "attributes": {}}]}
        if path == "/v1/subscriptionGroups/G1/versions":
            return 200, {"data": [{"id": "GV1", "attributes": {"version": 1, "state": "PREPARE_FOR_SUBMISSION"}}]}
        if path.startswith("/v1/subscriptionGroups/G1/subscriptions"):
            return 200, {"data": [{"id": "Sm", "attributes": {"productId": "dev.rivolt.app.pro.monthly", "state": self.sub_state}},
                                  {"id": "Sy", "attributes": {"productId": "dev.rivolt.app.pro.yearly", "state": self.sub_state}}]}
        if path in ("/v1/subscriptions/Sm/versions", "/v1/subscriptions/Sy/versions"):
            if not self.sub_versions:
                return 200, {"data": []}
            return 200, {"data": [{"id": "SV" + path.split("/")[3][1], "attributes": {"version": 1, "state": "PREPARE_FOR_SUBMISSION"}}]}
        if path.startswith("/v1/apps/APP/reviewSubmissions"):
            return 200, {"data": [{"id": s["id"], "attributes": {"state": s["state"], "platform": "IOS", "submittedDate": None}} for s in self.submissions]}
        if path.startswith("/v1/reviewSubmissions/") and "/items" in path:
            sid = path.split("/")[3]
            return 200, {"data": next(s["items"] for s in self.submissions if s["id"] == sid)}
        raise AssertionError("unexpected GET " + path)

    def writes(self):
        return [c for c in self.calls if c[0] != "GET"]


def do(mode, api, lines=None):
    lines = [] if lines is None else lines
    sb.run(api, mode, MD, "1.5.1", out=lines.append, spec=SPEC)
    return lines


def group_only_draft():
    return {"id": "D1", "state": "READY_FOR_REVIEW", "items": [node(ITEMS["grp"], "I1")]}


class Plan(unittest.TestCase):
    def test_the_owners_group_only_draft_is_reused_and_a_plan_writes_nothing(self):
        api = FakeApi([group_only_draft()])
        lines = do("plan", api)
        text = "\n".join(lines)
        self.assertEqual([c for c in api.calls if c[0] != "GET"], [])
        self.assertIn("submission D1: IOS state READY_FOR_REVIEW", text)
        self.assertIn("item I1: subscriptionGroupVersion GV1", text)
        self.assertIn("reuse draft D1", text)
        self.assertIn("versions on record: 1.5.1 PREPARE_FOR_SUBMISSION", text)
        self.assertIn("already in the draft: subscriptionGroupVersion GV1", text)
        for want in ("add appStoreVersion V1", "add subscriptionVersion SVm", "add subscriptionVersion SVy"):
            self.assertIn("WOULD POST /v1/reviewSubmissionItems " + want, text)
        self.assertIn("WOULD PATCH /v1/reviewSubmissions/D1 submit for review (only with dry_run=false)", text)
        self.assertNotIn("add subscriptionGroupVersion", text)

    def test_every_planned_call_matches_the_spec_and_the_plan_never_posts_a_group_twice(self):
        api = FakeApi([])
        text = "\n".join(do("plan", api))  # raises SystemExit on a call the spec does not allow
        self.assertIn("no draft: create one", text)
        self.assertEqual(text.count("WOULD POST /v1/reviewSubmissionItems"), 4)

    def test_states_versions_and_the_build_are_printed(self):
        text = "\n".join(do("plan", FakeApi([])))
        self.assertIn("state PREPARE_FOR_SUBMISSION", text)
        self.assertIn("build 111", text)
        self.assertIn("dev.rivolt.app.pro.monthly Sm: state READY_TO_SUBMIT", text)
        self.assertIn("SVm=v1 PREPARE_FOR_SUBMISSION", text)

    def test_a_missing_metadata_product_blocks_and_nothing_is_planned(self):
        text = "\n".join(do("plan", FakeApi([], sub_state="MISSING_METADATA")))
        self.assertIn("BLOCKED: dev.rivolt.app.pro.monthly is MISSING_METADATA", text)
        self.assertIn("no writes planned", text)
        self.assertNotIn("WOULD POST", text)

    def test_a_version_that_is_not_editable_or_has_no_build_blocks(self):
        self.assertIn("BLOCKED: app version 1.5.1 is READY_FOR_SALE", "\n".join(do("plan", FakeApi([], version_state="READY_FOR_SALE"))))
        self.assertIn("has no build chosen", "\n".join(do("plan", FakeApi([], build=False))))

    def test_a_submission_in_review_blocks(self):
        busy = {"id": "R9", "state": "WAITING_FOR_REVIEW", "items": [node(ITEMS["ver"], "I9", "READY_FOR_REVIEW")]}
        text = "\n".join(do("plan", FakeApi([busy])))
        self.assertIn("BLOCKED: submission R9 is WAITING_FOR_REVIEW and already holds items of ours", text)

    def test_a_draft_with_someone_elses_item_is_never_touched(self):
        draft = {"id": "D2", "state": "READY_FOR_REVIEW", "items": [node(("inAppPurchaseVersion", "IAP1"), "I2")]}
        api = FakeApi([draft])
        text = "\n".join(do("plan", api))
        self.assertIn("BLOCKED: draft D2 holds items that are not ours (inAppPurchaseVersion IAP1)", text)
        with self.assertRaises(SystemExit):
            do("apply", FakeApi([draft]))

    def test_a_missing_subscription_version_blocks(self):
        self.assertIn("has no version resource to submit", "\n".join(do("plan", FakeApi([], sub_versions=False))))


class Apply(unittest.TestCase):
    def test_apply_adds_the_missing_items_then_checks_then_submits(self):
        class Api(FakeApi):
            def request(self, method, path, body=None):
                status, doc = super().request(method, path, body)
                if method == "POST" and path == "/v1/reviewSubmissionItems":
                    kind = next(k for k in body["data"]["relationships"] if k != "reviewSubmission")
                    self.submissions[0]["items"].append(node((kind, body["data"]["relationships"][kind]["data"]["id"]), "N" + str(len(self.submissions[0]["items"]))))
                return status, doc
        api = Api([group_only_draft()])
        do("apply", api)
        w = api.writes()
        self.assertEqual([(m, p) for m, p, _ in w], [("POST", "/v1/reviewSubmissionItems")] * 3 + [("PATCH", "/v1/reviewSubmissions/D1")])
        self.assertEqual(w[-1][2]["data"]["attributes"], {"submitted": True})
        kinds = [next(k for k in b["data"]["relationships"] if k != "reviewSubmission") for _, _, b in w[:3]]
        self.assertEqual(kinds, ["appStoreVersion", "subscriptionVersion", "subscriptionVersion"])

    def test_apply_with_no_draft_creates_one_with_the_platform_and_all_four_items(self):
        class Api(FakeApi):
            def request(self, method, path, body=None):
                status, doc = super().request(method, path, body)
                if method == "POST" and path == "/v1/reviewSubmissions":
                    self.submissions.append({"id": "NEWSUB", "state": "READY_FOR_REVIEW", "items": []})
                if method == "POST" and path == "/v1/reviewSubmissionItems":
                    kind = next(k for k in body["data"]["relationships"] if k != "reviewSubmission")
                    self.submissions[0]["items"].append(node((kind, body["data"]["relationships"][kind]["data"]["id"]), "N" + str(len(self.submissions[0]["items"]))))
                return status, doc
        api = Api([])
        do("apply", api)
        w = api.writes()
        self.assertEqual(w[0][1], "/v1/reviewSubmissions")
        self.assertEqual(w[0][2]["data"]["attributes"], {"platform": "IOS"})
        self.assertEqual(len([c for c in w if c[1] == "/v1/reviewSubmissionItems"]), 4)
        self.assertEqual(w[-1][1], "/v1/reviewSubmissions/NEWSUB")

    def test_apply_does_not_submit_when_the_draft_lacks_an_item(self):
        api = FakeApi([group_only_draft()])  # the fake never records the posted items
        with self.assertRaises(SystemExit) as c:
            do("apply", api)
        self.assertIn("not submitting", str(c.exception))
        self.assertNotIn("PATCH", [m for m, _, _ in api.writes()])

    def test_apply_stops_on_a_blocker_before_any_write(self):
        api = FakeApi([], sub_state="MISSING_METADATA")
        with self.assertRaises(SystemExit) as c:
            do("apply", api)
        self.assertIn("blocked", str(c.exception))
        self.assertEqual(api.writes(), [])

    def test_a_full_draft_is_only_submitted(self):
        full = {"id": "D3", "state": "READY_FOR_REVIEW", "items": [node(ITEMS[k], "I" + k) for k in ("ver", "grp", "mon", "yr")]}
        api = FakeApi([full])
        do("apply", api)
        self.assertEqual([(m, p) for m, p, _ in api.writes()], [("PATCH", "/v1/reviewSubmissions/D3")])

    def test_an_extra_draft_of_ours_is_cancelled_before_items_are_added(self):
        extra = {"id": "D4", "state": "READY_FOR_REVIEW", "items": []}
        full = {"id": "D5", "state": "READY_FOR_REVIEW", "items": [node(ITEMS[k], "I" + k) for k in ("ver", "grp", "mon", "yr")]}
        lines = do("plan", FakeApi([extra, full]))
        text = "\n".join(lines)
        self.assertIn("reuse draft D5", text)
        self.assertIn("WOULD PATCH /v1/reviewSubmissions/D4 cancel the extra draft", text)


class Wiring(unittest.TestCase):
    def test_every_used_call_is_in_the_vendored_subset(self):
        for method, template in sb.USED_OPS:
            self.assertIn(method.lower(), SPEC["paths"].get(template, {}), f"{method} {template} missing: regenerate asc-openapi-subset.json")

    def test_main_stops_without_the_secrets(self):
        for n in ("ASC_KEY_P8", "ASC_KEY_ID", "ASC_ISSUER_ID"):
            os.environ.pop(n, None)
        with self.assertRaises(SystemExit) as c:
            sb.main(["apply", "--version", "1.5.1", "--spec", "x"])
        self.assertIn("missing secret", str(c.exception))


if __name__ == "__main__":
    unittest.main()
