#!/usr/bin/env python3
"""Submits the first Rivolt Pro subscriptions together with an app version to App Review (GitOps, like asc_subscriptions.py).

  asc_submit.py plan|apply --version 1.5.1 --spec openapi.oas.json [--subscriptions PATH]

Why this exists: Apple requires the FIRST auto-renewable subscription (and its group) to be reviewed together with a new app version
(App Store Connect Help, "Submit an In-App Purchase": "The app version, subscription group, and every subscription or In-App Purchase
you want reviewed together must all be added to the same draft submission before you click Submit for Review." and "Each new
subscription group must be submitted with at least one of its subscriptions"). The App Store Connect API (spec 4.6.1) does this with
one reviewSubmission holding four reviewSubmissionItems: the appStoreVersion, the subscriptionGroupVersion, and a subscriptionVersion
for the monthly and for the yearly product; the last call PATCHes the submission with submitted=true.

Plan reads App Store Connect and prints (1) the app version and its build, (2) the group and both products with their states and
versions, (3) every review submission of the app and every item in it, then every write it would make. It writes nothing. Apply
makes those writes, after the same checks pass, and only from the ios-store-submit workflow (the `testflight` environment the owner
approves). Re-running is safe: items that are already in the draft are skipped.

What it will and will not touch:
- it reuses the one draft submission (state READY_FOR_REVIEW) that already holds items of ours (for example a draft holding only the
  group, which is what a failed "Submit" in the web UI leaves behind) and adds what is missing;
- extra drafts that hold only items of ours (or nothing) are cancelled so no item is in two drafts;
- a draft that holds anything not ours (another app version, an in-app purchase, ...), or a submission already waiting or in review,
  stops the run before any write;
- it never edits the subscriptions, their prices, or the app version's text.
Secrets come from the environment and are never printed: ASC_KEY_P8, ASC_KEY_ID, ASC_ISSUER_ID.
Every call is checked against Apple's OpenAPI spec first. Not seen: a run against the live API.
"""
import argparse
import importlib.util
import os
import sys
from urllib.parse import quote

HERE = os.path.dirname(os.path.abspath(__file__))


def _load(name):
    spec = importlib.util.spec_from_file_location(name, os.path.join(HERE, name + ".py"))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


al = _load("asc_listing")
subs = _load("asc_subscriptions")
BUNDLE_ID = al.BUNDLE_ID
rel = al.rel
NEW = al.NEW
PLATFORM = "IOS"
# Item kinds Apple's reviewSubmissionItems carry for our four items, and the relationship name on the item for each.
KINDS = {"appStoreVersion": "appStoreVersions", "subscriptionGroupVersion": "subscriptionGroupVersions",
         "subscriptionVersion": "subscriptionVersions"}
ACTIVE = {"WAITING_FOR_REVIEW", "IN_REVIEW", "UNRESOLVED_ISSUES", "CANCELING", "COMPLETING"}
DRAFT = "READY_FOR_REVIEW"
# App version states from which a new submission is allowed.
EDITABLE_VERSION = {"PREPARE_FOR_SUBMISSION", "DEVELOPER_REJECTED", "REJECTED", "METADATA_REJECTED"}
# Subscription product states that can go into a submission (Apple's Subscription.state enum, spec 4.6.1).
# Seen Nov 28: a first subscription stayed MISSING_METADATA through the API (and the UI refused "Add for Review": "You must add a
# subscription price") while only the USA had a price. The API writes only what is sent; the App Store Connect UI fills a price in
# every territory (175). ios-store-subscriptions apply (equalized_prices in asc_subscriptions.py) prices every territory, after which
# the products read READY_TO_SUBMIT and this guard passes. So a MISSING_METADATA block here means: run that apply first.
READY_SUB = {"READY_TO_SUBMIT"}
# Version-resource states that mean "still to be submitted".
OPEN_VERSION = {"PREPARE_FOR_SUBMISSION", "READY_FOR_REVIEW"}
USED_OPS = [
    ("GET", "/v1/apps"), ("GET", "/v1/apps/{id}/appStoreVersions"), ("GET", "/v1/appStoreVersions/{id}"),
    ("GET", "/v1/apps/{id}/subscriptionGroups"), ("GET", "/v1/subscriptionGroups/{id}/subscriptions"),
    ("GET", "/v1/subscriptionGroups/{id}/versions"), ("GET", "/v1/subscriptions/{id}/versions"),
    ("GET", "/v1/apps/{id}/reviewSubmissions"), ("GET", "/v1/reviewSubmissions/{id}/items"),
    ("POST", "/v1/reviewSubmissions"), ("POST", "/v1/reviewSubmissionItems"), ("PATCH", "/v1/reviewSubmissions/{id}"),
]


def item_payload(submission, kind, id_):
    return {"data": {"type": "reviewSubmissionItems",
                     "relationships": {"reviewSubmission": rel("reviewSubmissions", submission), kind: rel(KINDS[kind], id_)}}}


def submission_payload(app):
    return {"data": {"type": "reviewSubmissions", "attributes": {"platform": PLATFORM}, "relationships": {"app": rel("apps", app)}}}


def submit_payload(submission, **attrs):
    return {"data": {"type": "reviewSubmissions", "id": submission, "attributes": attrs}}


def _data(doc):
    return (doc or {}).get("data") or []


def _latest(versions, what, blockers):
    """The current version resource: the highest version number that is not replaced."""
    live = [v for v in versions if (v.get("attributes") or {}).get("state") != "REPLACED_WITH_NEW_VERSION"]
    if not live:
        blockers.append(f"{what} has no version resource to submit")
        return None
    return max(live, key=lambda v: (v.get("attributes") or {}).get("version") or 0)


def item_link(item):
    """(kind, id) of the thing a review submission item points at; ('other', ...) for kinds we do not handle."""
    for kind in KINDS:
        node = ((item.get("relationships") or {}).get(kind) or {}).get("data")
        if node:
            return kind, node["id"]
    for name, rv in (item.get("relationships") or {}).items():
        node = (rv or {}).get("data")
        if node:
            return name, node["id"]
    return "unknown", item.get("id", "?")


def read_items(r, submission):
    doc = r.get(f"/v1/reviewSubmissions/{submission}/items?limit=200&include=appStoreVersion,subscriptionVersion,subscriptionGroupVersion")
    return [{"id": i["id"], "state": (i.get("attributes") or {}).get("state"), "link": item_link(i)} for i in _data(doc)]


def lookups(r, d, version, out, blockers):
    docs = r.get(f"/v1/apps?filter[bundleId]={BUNDLE_ID}")["data"]
    if len(docs) != 1:
        raise SystemExit(f"expected one app for {BUNDLE_ID}, found {len(docs)}")
    app = docs[0]["id"]
    L = {"app": app}

    out(f"app version {version}")
    found = r.get(f"/v1/apps/{app}/appStoreVersions?filter[versionString]={quote(version)}&filter[platform]={PLATFORM}&include=build")
    if len(_data(found)) != 1:
        raise SystemExit(f"expected one {PLATFORM} app version {version}, found {len(_data(found))}")
    v = found["data"][0]
    attrs = v.get("attributes") or {}
    state = attrs.get("appVersionState") or attrs.get("appStoreState")
    builds = [b for b in (found.get("included") or []) if b.get("type") == "builds"]
    L["version"] = v["id"]
    out(f"  appStoreVersion {v['id']}: state {state} (appStoreState {attrs.get('appStoreState')}), build {', '.join((b.get('attributes') or {}).get('version', '?') for b in builds) or 'NONE'}")
    # Every iOS version on record, so a reader can tell whether any earlier build was ever on the App Store (read only, no blocker).
    hist = r.get(f"/v1/apps/{app}/appStoreVersions?filter[platform]={PLATFORM}&limit=200")
    out("  versions on record: " + (", ".join(f"{(h.get('attributes') or {}).get('versionString', '?')} "
                                              f"{(h.get('attributes') or {}).get('appVersionState') or (h.get('attributes') or {}).get('appStoreState')}"
                                              for h in _data(hist)) or "none"))
    if state not in EDITABLE_VERSION:
        blockers.append(f"app version {version} is {state}: only {sorted(EDITABLE_VERSION)} can go into a new submission")
    if not builds:
        blockers.append(f"app version {version} has no build chosen")

    out("subscription group and products")
    groups = r.get(f"/v1/apps/{app}/subscriptionGroups?filter[referenceName]={quote(d['Group']['Reference name'])}")["data"]
    if len(groups) != 1:
        raise SystemExit(f"expected one subscription group named {d['Group']['Reference name']}, found {len(groups)}")
    group = groups[0]["id"]
    gvers = _data(r.get(f"/v1/subscriptionGroups/{group}/versions"))
    gv = _latest(gvers, "the subscription group", blockers)
    out(f"  group {group}: versions " + (", ".join(f"{x['id']}=v{(x.get('attributes') or {}).get('version')} {(x.get('attributes') or {}).get('state')}" for x in gvers) or "none"))
    L["group_version"] = gv["id"] if gv else None
    by_product = {x["attributes"]["productId"]: x for x in _data(r.get(f"/v1/subscriptionGroups/{group}/subscriptions?limit=200"))}
    L["sub_versions"] = {}
    L["all_ours"] = {("subscriptionGroupVersion", x["id"]) for x in gvers}
    for key in ("Monthly", "Yearly"):
        pid = d[key]["Product ID"]
        sub = by_product.get(pid)
        if not sub:
            blockers.append(f"{pid} is not in the group: run ios-store-subscriptions apply first")
            continue
        sstate = (sub.get("attributes") or {}).get("state")
        vers = _data(r.get(f"/v1/subscriptions/{sub['id']}/versions"))
        out(f"  {pid} {sub['id']}: state {sstate}; versions " + (", ".join(f"{x['id']}=v{(x.get('attributes') or {}).get('version')} {(x.get('attributes') or {}).get('state')}" for x in vers) or "none"))
        if sstate not in READY_SUB:
            blockers.append(f"{pid} is {sstate}, not {sorted(READY_SUB)}: complete its metadata (ios-store-subscriptions apply, review screenshot) before submitting")
        sv = _latest(vers, pid, blockers)
        if sv:
            L["sub_versions"][pid] = sv["id"]
            if (sv.get("attributes") or {}).get("state") not in OPEN_VERSION:
                blockers.append(f"{pid} version {sv['id']} is {(sv.get('attributes') or {}).get('state')}: nothing left to submit")
        L["all_ours"] |= {("subscriptionVersion", x["id"]) for x in vers}

    out("review submissions of the app (every one, with its items)")
    subs_doc = r.get(f"/v1/apps/{app}/reviewSubmissions?limit=200")
    L["submissions"] = []
    for s in _data(subs_doc):
        a = s.get("attributes") or {}
        entry = {"id": s["id"], "state": a.get("state"), "platform": a.get("platform"), "submitted": a.get("submittedDate"), "items": []}
        out(f"  submission {s['id']}: {entry['platform']} state {entry['state']} submitted {entry['submitted'] or '-'}")
        if entry["state"] != "COMPLETE":
            entry["items"] = read_items(r, s["id"])
            for it in entry["items"]:
                out(f"    item {it['id']}: {it['link'][0]} {it['link'][1]} state {it['state']}")
            if not entry["items"]:
                out("    (no items)")
        L["submissions"].append(entry)
    if not L["submissions"]:
        out("  none")
    return L


def plan_writes(r, L, blockers, out):
    """Decide from what was read; every decision is printed. Returns the chosen draft id (or None)."""
    wanted = [("appStoreVersion", L["version"])]
    if L["group_version"]:
        wanted.append(("subscriptionGroupVersion", L["group_version"]))
    wanted += [("subscriptionVersion", vid) for vid in L["sub_versions"].values()]
    ours = set(wanted) | L["all_ours"]
    out("decision")
    live = [s for s in L["submissions"] if s["state"] in ACTIVE]
    for s in live:
        hit = [it for it in s["items"] if it["link"] in set(wanted)]
        blockers.append(f"submission {s['id']} is {s['state']}" + (" and already holds items of ours" if hit else "") + ": nothing is added while one is in flight")
    drafts = [s for s in L["submissions"] if s["state"] == DRAFT and s.get("platform") in (None, PLATFORM)]
    for s in drafts:
        foreign = [it for it in s["items"] if it["link"] not in ours]
        if foreign:
            names = ", ".join(i["link"][0] + " " + i["link"][1] for i in foreign)
            blockers.append(f"draft {s['id']} holds items that are not ours ({names}): not touching it")
    if blockers:
        for b in blockers:
            out(f"  BLOCKED: {b}")
        out("  no writes planned")
        return None

    def score(s):
        have = {it["link"] for it in s["items"]}
        return (("appStoreVersion", L["version"]) in have, len(have & set(wanted)))
    chosen = max(drafts, key=score) if drafts else None
    if chosen:
        out(f"  reuse draft {chosen['id']} ({len(chosen['items'])} item(s))")
        sub_id = chosen["id"]
    else:
        out("  no draft: create one")
        sub_id, _ = r.write("POST", "/v1/reviewSubmissions", submission_payload(L["app"]), "create the draft submission")
    for s in drafts:
        if s is not chosen:
            out(f"  extra draft {s['id']} holds only items of ours: cancel it so no item is in two drafts")
            r.write("PATCH", f"/v1/reviewSubmissions/{s['id']}", submit_payload(s["id"], canceled=True), "cancel the extra draft")
    # Items that sat in a cancelled draft are free again; the chosen draft keeps what it has.
    have = {it["link"] for it in (chosen["items"] if chosen else [])}
    for kind, id_ in wanted:
        if (kind, id_) in have:
            out(f"  already in the draft: {kind} {id_}")
        else:
            r.write("POST", "/v1/reviewSubmissionItems", item_payload(sub_id, kind, id_), f"add {kind} {id_}")
    return sub_id


def run_pass(api, dry, d, version, out, spec):
    r = al.Run(api, dry, out, spec)
    blockers = []
    L = lookups(r, d, version, out, blockers)
    sub_id = plan_writes(r, L, blockers, out)
    if blockers:
        return blockers
    if not dry:
        wanted = {("appStoreVersion", L["version"]), ("subscriptionGroupVersion", L["group_version"])} | {("subscriptionVersion", v) for v in L["sub_versions"].values()}
        got = {it["link"] for it in read_items(r, sub_id)}
        if not wanted <= got:
            raise SystemExit("the draft does not hold all four items after adding them: " + ", ".join(f"{k} {i}" for k, i in sorted(wanted - got)) + ": not submitting")
        out(f"  draft {sub_id} holds all {len(wanted)} items")
    r.write("PATCH", f"/v1/reviewSubmissions/{sub_id}", submit_payload(sub_id, submitted=True),
            "SUBMIT FOR REVIEW" if not dry else "submit for review (only with dry_run=false)")
    return blockers


def run(api, mode, md, version, out=print, spec=None):
    d = subs.parse(md)
    problems = subs.check(d)
    if problems:
        raise SystemExit("subscriptions.md fails its checks: " + "; ".join(problems))
    if spec is not None:
        out(f"every call is checked against the App Store Connect OpenAPI spec {_load('asc_spec').version(spec)}")
    out(f"{'PLAN (nothing is written)' if mode != 'apply' else 'APPLY'} for {BUNDLE_ID} {version}")
    if mode == "apply":
        blockers = run_pass(api, True, d, version, lambda *_: None, spec)
        if blockers:
            run_pass(api, True, d, version, out, spec)
            raise SystemExit("blocked: " + "; ".join(blockers))
        out("checks passed; writing")
    return run_pass(api, mode != "apply", d, version, out, spec)


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("mode", choices=["plan", "apply"], help="plan writes nothing; apply writes and submits")
    ap.add_argument("--version", required=True, help="the app version the subscriptions go with, for example 1.5.1")
    ap.add_argument("--spec", required=True)
    ap.add_argument("--subscriptions", default=os.path.join(HERE, "subscriptions.md"))
    a = ap.parse_args(argv)
    for n in ("ASC_KEY_P8", "ASC_KEY_ID", "ASC_ISSUER_ID"):
        if not os.environ.get(n):
            raise SystemExit(f"missing secret {n}")
    api = al.Api(os.environ["ASC_KEY_P8"], os.environ["ASC_KEY_ID"], os.environ["ASC_ISSUER_ID"])
    with open(a.subscriptions, encoding="utf-8") as f:
        run(api, a.mode, f.read(), a.version, spec=_load("asc_spec").load(a.spec))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
