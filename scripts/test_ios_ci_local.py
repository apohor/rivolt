import json, os, shutil, subprocess, sys, tempfile, unittest
sys.path.insert(0, os.path.dirname(__file__))
import ios_ci_local_run as r

REAL_FRESH, REAL_DELETE, REAL_SWEEP = r.fresh_simulator, r.delete_simulator, r.sweep_fresh_simulators

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def wf(steps, **job):
    return {"env": {"SIM_RUNTIME": "iOS 27.2"}, "jobs": {"j": {"name": "j (${{ matrix.shard }})", "runs-on": "xcode-27", "timeout-minutes": 5,
            "strategy": {"matrix": {"include": [{"shard": "a", "select": "-x"}]}}, "steps": steps, **job}}}


class T(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        r.xcode_dev_dir = lambda app: "/x"
        r.runtime_present = lambda rt, d: True
        # simulators: the sim step's pick is replaced by a fresh device (FreshSimulator below runs the real functions against a fake simctl)
        self.sims = {"created": [], "deleted": []}
        def fresh(udid, label, env):
            self.sims["created"].append((udid, label))
            return "NEW-" + udid, "iPhone 17"
        r.fresh_simulator = fresh
        r.delete_simulator = lambda udid, env: self.sims["deleted"].append(udid) or True
        r.sweep_fresh_simulators = lambda env: None
        self._run = subprocess.run
        real = subprocess.run
        # xcodebuild/xcodegen version probes: answer without those tools
        def fake(cmd, *a, **k):
            if cmd and cmd[0] in ("xcodebuild", "xcodegen"):
                return subprocess.CompletedProcess(cmd, 0, "Xcode 0.0\n" if cmd[0] == "xcodebuild" else "0.0\n", "")
            return real(cmd, *a, **k)
        subprocess.run = fake
        self.addCleanup(lambda: setattr(subprocess, "run", real))

    def go(self, w, name="j (a)"):
        res = os.path.join(self.tmp, "res.json")
        rc = r.run_check(w, name, self.tmp, os.path.join(self.tmp, "t"), res)
        return rc, (json.load(open(res)) if os.path.exists(res) else None)

    def test_expressions(self):
        ctx = {"matrix": {"device": "iPhone 17e"}, "steps": {"sim": {"outputs": {"udid": "U"}}}, "runner": {"temp": "/t"}}
        self.assertEqual(r.subst("${{ matrix.device || 'iPhone' }} ${{ steps.sim.outputs.udid }} ${{runner.temp}}", ctx), "iPhone 17e U /t")
        self.assertEqual(r.subst("${{ matrix.nope || 'iPhone' }}", ctx), "iPhone")
        for bad in ("github.token", "secrets.X", "matrix.a && matrix.b", "format('x')", "env.X"):
            with self.assertRaises(r.Unsupported):
                r.subst("${{ %s }}" % bad, ctx)

    def test_real_workflow_check_names(self):
        import shutil
        if not shutil.which("yq"):
            self.skipTest("no yq")
        w = json.loads(subprocess.check_output(["yq", "-o=json", ".", os.path.join(ROOT, ".github/workflows/ios.yml")]))
        names = [c[0] for c in r.checks(w)]
        for n in ("build-test", "unit-tests-ios-26-compat", "ui-tests (plan)", "ui-tests (rest)"):
            self.assertIn(n, names)
        self.assertNotIn("tools", names)
        self.assertNotIn("screenshots", names)
        self.assertNotIn("appstore", names)
        self.assertFalse([n for n in names if "${{" in n])

    def test_pass_counts_and_outputs(self):
        steps = [{"name": "Pick", "id": "sim", "run": 'echo "udid=ABC" >> "$GITHUB_OUTPUT"'},
                 {"name": "Test", "run": 'echo \'{"passedTests":3,"failedTests":0,"skippedTests":0,"totalTestCount":3}\' > "$RUNNER_TEMP/summary.json"; test "${{ steps.sim.outputs.udid }}" = NEW-ABC'}]
        rc, res = self.go(wf(steps))
        self.assertEqual(rc, 0)
        self.assertEqual((res["state"], res["totalTestCount"], res["passedTests"]), ("success", 3, 3))
        # the steps got a fresh device, not the warm one the sim step picked, and it is deleted after the check
        self.assertEqual(self.sims, {"created": [("ABC", "j (a)")], "deleted": ["NEW-ABC"]})

    def test_fresh_simulator_is_deleted_when_a_step_fails_or_the_run_stops(self):
        steps = [{"name": "Pick", "id": "sim", "run": 'echo "udid=ABC" >> "$GITHUB_OUTPUT"'}, {"name": "Test", "run": "exit 65"}]
        rc, _ = self.go(wf(steps))
        self.assertEqual((rc, self.sims["deleted"]), (1, ["NEW-ABC"]))
        steps = [{"name": "Pick", "id": "sim", "run": 'echo "udid=ABC" >> "$GITHUB_OUTPUT"'}, {"name": "Bad", "run": "true", "shell": "zsh"}]
        with self.assertRaises(r.Unsupported):
            self.go(wf(steps))
        self.assertEqual(self.sims["deleted"], ["NEW-ABC", "NEW-ABC"])

    def test_a_failed_sim_step_creates_nothing(self):
        rc, _ = self.go(wf([{"name": "Pick", "id": "sim", "run": 'echo "udid=ABC" >> "$GITHUB_OUTPUT"; exit 1'}]))
        self.assertEqual((rc, self.sims["created"]), (1, []))

    def test_failure_is_a_verdict_and_summary_step_still_runs(self):
        steps = [{"name": "Pick", "id": "sim", "run": 'echo "udid=ABC" >> "$GITHUB_OUTPUT"'},
                 {"name": "Test", "run": "exit 65"},
                 {"name": "Skipped", "run": "touch " + os.path.join(self.tmp, "should-not-exist")},
                 {"name": "Summary", "if": "always() && steps.sim.outcome == 'success'",
                  "run": 'echo \'{"passedTests":1,"failedTests":2,"skippedTests":0,"totalTestCount":3}\' > "$RUNNER_TEMP/summary.json"'}]
        rc, res = self.go(wf(steps))
        self.assertEqual(rc, 1)
        self.assertEqual((res["state"], res["failedTests"], res["failed_step"]), ("failure", 2, "Test"))
        self.assertFalse(os.path.exists(os.path.join(self.tmp, "should-not-exist")))

    def test_step_timeout_kills_and_fails(self):
        marker = os.path.join(self.tmp, "child-survived")
        # a child process (as xcodebuild spawns) must die with the step, not keep running
        steps = [{"name": "Hang", "timeout-minutes": 0.01, "run": f"(sleep 3; touch {marker}) & sleep 30"}]
        rc, res = self.go(wf(steps))
        self.assertEqual(rc, 1)
        self.assertEqual(res["failed_step"], "Hang")
        import time; time.sleep(4)
        self.assertFalse(os.path.exists(marker))

    def test_steps_run_with_pipefail_like_github(self):
        rc, res = self.go(wf([{"name": "Pipe", "run": "false | cat"}]))
        self.assertEqual(rc, 1)
        self.assertEqual(res["failed_step"], "Pipe")

    def test_script_refuses_fork_and_api_errors(self):
        for out, want_rc in (("true", 2), ("", 2)):
            d = tempfile.mkdtemp()
            with open(os.path.join(d, "gh"), "w") as f:
                f.write("#!/bin/sh\n" + ("echo true\n" if out else "exit 1\n"))
            os.chmod(os.path.join(d, "gh"), 0o755)
            env = dict(os.environ, PATH=d + ":" + os.environ["PATH"])
            p = self._run(["bash", os.path.join(ROOT, "scripts", "ios-ci-local.sh"), "123"], env=env, capture_output=True, text=True)
            self.assertEqual(p.returncode, want_rc)
            self.assertIn("refusing PR #123", p.stderr)

    def test_unsupported_features_refuse(self):
        for steps in ([{"name": "x", "run": "true", "if": "github.event_name == 'push'"}],
                      [{"name": "x", "run": "echo ${{ secrets.KEY }}"}],
                      [{"name": "x", "run": "true", "continue-on-error": True}],
                      [{"name": "x", "uses": "evil/action@v1"}]):
            with self.assertRaises(r.Unsupported):
                self.go(wf(steps))

    def test_build_cache_steps_are_skipped(self):
        marker = os.path.join(self.tmp, "ran")
        steps = [{"name": "Restore", "uses": "actions/cache/restore@abc", "with": {"path": "x", "key": "k"}},
                 {"name": "Run", "run": f"touch {marker}"},
                 {"name": "Save", "if": "success() && github.event_name == 'push'", "uses": "actions/cache/save@abc", "with": {"path": "x", "key": "k"}}]
        rc, res = self.go(wf(steps))
        self.assertEqual(rc, 0)
        self.assertTrue(os.path.exists(marker))

    def test_self_hosted_cleanup_is_skipped(self):
        marker = os.path.join(self.tmp, "cleanup")
        rc, _ = self.go(wf([{"name": "Delete sim", "if": "always() && runner.environment == 'self-hosted'", "run": f"touch {marker}"}]))
        self.assertEqual(rc, 0)
        self.assertFalse(os.path.exists(marker))

    def test_secrets_not_passed_to_steps(self):
        os.environ["GH_TOKEN"] = "sekrit-value"
        self.addCleanup(lambda: os.environ.pop("GH_TOKEN", None))
        out = os.path.join(self.tmp, "env.txt")
        steps = [{"name": "Env", "run": f"env > {out}"}]
        self.go(wf(steps))
        self.assertNotIn("sekrit-value", open(out).read())

    def test_xcode_fallback_only_to_pinned_or_newer(self):
        import importlib
        importlib.reload(r)   # setUp replaced xcode_dev_dir with a stub; use the real one here
        for have, ok in (("26.2", False), ("26.3", True), ("27.2", True)):
            r.selected_xcode = lambda have=have: ("/sel", have)
            if ok:
                self.assertEqual(r.xcode_dev_dir("/Applications/Xcode_26.3_missing.app".replace("_missing", "")), "/sel")
            else:
                with self.assertRaises(r.Unsupported):
                    r.xcode_dev_dir("/Applications/Xcode_26.3.app")
        r.selected_xcode = lambda: (None, None)
        with self.assertRaises(r.Unsupported):
            r.xcode_dev_dir("/Applications/Xcode_26.3.app")

    def test_missing_runtime_cannot_run(self):
        r.runtime_present = lambda rt, d: False
        with self.assertRaises(r.Unsupported):
            self.go(wf([{"name": "x", "run": "true"}]))


class FreshSimulator(unittest.TestCase):
    """The real simctl calls, against a fake xcrun that keeps a device list in a JSON file."""
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.db = os.path.join(self.d, "devices.json")
        self.log = os.path.join(self.d, "calls")
        dead = subprocess.Popen(["true"]); dead.wait()
        self.devices = {"com.apple.CoreSimulator.SimRuntime.iOS-27-2": [
            {"udid": "11111111-1111-1111-1111-111111111111", "name": "iPhone 17", "deviceTypeIdentifier": "com.apple.CoreSimulator.SimDeviceType.iPhone-17", "state": "Booted"},
            {"udid": "22222222-2222-2222-2222-222222222222", "name": f"rivolt-ci-local-{dead.pid}-ui-tests-plan", "deviceTypeIdentifier": "x", "state": "Shutdown"},
            {"udid": "33333333-3333-3333-3333-333333333333", "name": f"rivolt-ci-local-{os.getppid()}-build-test", "deviceTypeIdentifier": "x", "state": "Booted"}]}
        json.dump({"devices": self.devices}, open(self.db, "w"))
        with open(os.path.join(self.d, "xcrun"), "w") as f:
            f.write(f"""#!/usr/bin/env python3
import json, sys
db = {self.db!r}; a = sys.argv[1:]
open({self.log!r}, "a").write(" ".join(a) + "\\n")
d = json.load(open(db))
if a[:3] == ["simctl", "list", "devices"]:
    print(json.dumps(d))
elif a[:2] == ["simctl", "create"]:
    if a[3] == "bad-type":
        sys.exit("Invalid device type")
    d["devices"][a[4]].append({{"udid": "44444444-4444-4444-4444-444444444444", "name": a[2], "deviceTypeIdentifier": a[3], "state": "Shutdown"}})
    json.dump(d, open(db, "w")); print("44444444-4444-4444-4444-444444444444")
elif a[:2] == ["simctl", "delete"]:
    for k in d["devices"]:
        d["devices"][k] = [x for x in d["devices"][k] if x["udid"] != a[2]]
    json.dump(d, open(db, "w"))
""")
        os.chmod(os.path.join(self.d, "xcrun"), 0o755)
        self.env = dict(os.environ, PATH=self.d + ":" + os.environ["PATH"])

    def calls(self):
        return open(self.log).read().splitlines() if os.path.exists(self.log) else []

    def test_creates_a_new_device_of_the_same_type_and_runtime(self):
        new, was = REAL_FRESH("11111111-1111-1111-1111-111111111111", "ui-tests (plan)", self.env)
        self.assertEqual((new, was), ("44444444-4444-4444-4444-444444444444", "iPhone 17"))
        self.assertIn(f"simctl create rivolt-ci-local-{os.getpid()}-ui-tests-plan com.apple.CoreSimulator.SimDeviceType.iPhone-17 "
                      "com.apple.CoreSimulator.SimRuntime.iOS-27-2", self.calls())
        self.assertTrue(REAL_DELETE(new, self.env))
        self.assertIn(f"simctl shutdown {new}", self.calls())
        self.assertIn(f"simctl delete {new}", self.calls())

    def test_unknown_or_uncreatable_device_cannot_run(self):
        with self.assertRaises(r.Unsupported):
            REAL_FRESH("99999999-9999-9999-9999-999999999999", "x", self.env)
        self.devices["com.apple.CoreSimulator.SimRuntime.iOS-27-2"][0]["deviceTypeIdentifier"] = "bad-type"
        json.dump({"devices": self.devices}, open(self.db, "w"))
        with self.assertRaises(r.Unsupported):
            REAL_FRESH("11111111-1111-1111-1111-111111111111", "x", self.env)

    def test_sweep_skips_this_runs_own_devices(self):
        d = self.devices["com.apple.CoreSimulator.SimRuntime.iOS-27-2"]
        d[1]["name"] = f"rivolt-ci-local-{os.getpid()}-ui-tests-plan"
        json.dump({"devices": self.devices}, open(self.db, "w"))
        orig = r.os.kill
        r.os.kill = lambda pid, sig: (_ for _ in ()).throw(ProcessLookupError())   # every other pid looks gone
        try:
            REAL_SWEEP(self.env)
        finally:
            r.os.kill = orig
        left = [x["name"] for x in json.load(open(self.db))["devices"]["com.apple.CoreSimulator.SimRuntime.iOS-27-2"]]
        self.assertIn(f"rivolt-ci-local-{os.getpid()}-ui-tests-plan", left)

    def test_sweep_deletes_only_devices_of_gone_runs(self):
        REAL_SWEEP(self.env)
        left = [x["name"] for x in json.load(open(self.db))["devices"]["com.apple.CoreSimulator.SimRuntime.iOS-27-2"]]
        self.assertEqual(left, ["iPhone 17", f"rivolt-ci-local-{os.getppid()}-build-test"])  # the warm device and a live run's device stay
        self.assertEqual([c for c in self.calls() if "delete" in c], ["simctl delete 22222222-2222-2222-2222-222222222222"])


class Stop(unittest.TestCase):
    """TERM to a running check (ios-ci-local.sh stopped): the running step dies first, then the fresh simulator is deleted."""
    def test_term_kills_the_step_then_deletes_the_simulator(self):
        d = tempfile.mkdtemp()
        db, pidf = os.path.join(d, "devices.json"), os.path.join(d, "step.pid")
        json.dump({"devices": {"com.apple.CoreSimulator.SimRuntime.iOS-27-2": [
            {"udid": "11111111-1111-1111-1111-111111111111", "name": "iPhone 17", "deviceTypeIdentifier": "t", "state": "Booted"}]}}, open(db, "w"))
        # the fake runs on this interpreter: /usr/bin/python3 is an Xcode shim that fails under the fake DEVELOPER_DIR the runner sets
        for name, body in (("xcrun", f"""#!{sys.executable}
import json, sys
a = sys.argv[1:]; d = json.load(open({db!r}))
if a[:3] == ["simctl", "list", "runtimes"]:
    print(json.dumps({{"runtimes": [{{"identifier": "com.apple.CoreSimulator.SimRuntime.iOS-27-2", "isAvailable": True}}]}}))
elif a[:3] == ["simctl", "list", "devices"]:
    print(json.dumps(d))
elif a[:2] == ["simctl", "create"]:
    d["devices"][a[4]].append({{"udid": "44444444-4444-4444-4444-444444444444", "name": a[2], "deviceTypeIdentifier": a[3]}})
    json.dump(d, open({db!r}, "w")); print("44444444-4444-4444-4444-444444444444")
elif a[:2] == ["simctl", "delete"]:
    for k in d["devices"]:
        d["devices"][k] = [x for x in d["devices"][k] if x["udid"] != a[2]]
    json.dump(d, open({db!r}, "w"))
"""), ("xcodebuild", "#!/bin/sh\necho Xcode 27.2\n"), ("xcodegen", "#!/bin/sh\necho 2.49.0\n")):
            with open(os.path.join(d, name), "w") as f:
                f.write(body)
            os.chmod(os.path.join(d, name), 0o755)
        os.makedirs(os.path.join(d, "Xcode_27.2.app"))
        w = wf([{"name": "Pick", "id": "sim", "run": 'echo "udid=11111111-1111-1111-1111-111111111111" >> "$GITHUB_OUTPUT"'},
                {"name": "Test", "run": f'echo $$ > {pidf}; sleep 60'}])
        w["env"]["XCODE_APP"] = os.path.join(d, "Xcode_27.2.app")
        json.dump(w, open(os.path.join(d, "wf.json"), "w"))
        p = subprocess.Popen([sys.executable, os.path.join(os.path.dirname(os.path.abspath(__file__)), "ios_ci_local_run.py"), "run", os.path.join(d, "wf.json"), "j (a)",
                              "--checkout", d, "--temp", os.path.join(d, "t"), "--result", os.path.join(d, "res.json")],
                             env=dict(os.environ, PATH=d + ":" + os.environ["PATH"]), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        import time
        for _ in range(200):
            if os.path.exists(pidf) and open(pidf).read().strip():
                break
            time.sleep(0.05)
        step = int(open(pidf).read())
        self.addCleanup(lambda: subprocess.run(["kill", "-9", str(step)], capture_output=True))
        names = lambda: [x["name"] for x in json.load(open(db))["devices"]["com.apple.CoreSimulator.SimRuntime.iOS-27-2"]]
        self.assertEqual(len(names()), 2)   # the fresh device exists while the step runs
        p.terminate()
        out, _ = p.communicate(timeout=30)
        self.assertEqual(p.returncode, 143, out)
        self.assertEqual(names(), ["iPhone 17"], out)   # deleted
        gone = subprocess.run(["kill", "-0", str(step)], capture_output=True).returncode != 0
        self.assertTrue(gone, "the step outlived the stopped run")
        self.assertIn("the step was killed", open(os.path.join(d, "t", "job.log")).read())


class DiffBusy(unittest.TestCase):
    """The iOS run holds the Mac lock and waits for infra diff-preview slots (ops/ci-local/lock.sh in rivolt-infra) to end."""

    def run_fn(self, slots, clusters, kind_loop=False):
        import re
        src = open(os.path.join(ROOT, "scripts", "ios-ci-local.sh")).read()
        fn = re.search(r"(?ms)^diff_busy\(\) \{.*?^\}", src).group(0)
        t = tempfile.mkdtemp()
        os.makedirs(os.path.join(t, "bin"))
        with open(os.path.join(t, "bin", "docker"), "w") as f:
            f.write("#!/bin/sh\nprintf '%s\\n' " + " ".join(f"'{c}'" for c in clusters) + "\n")
        os.chmod(os.path.join(t, "bin", "docker"), 0o755)
        with open(os.path.join(t, "bin", "colima"), "w") as f:  # `colima list`: the kind loop's own profile is rivolt-kind
            f.write("#!/bin/sh\necho 'PROFILE STATUS ARCH'\necho 'default Stopped aarch64'\necho 'rivolt-kind " + ("Running" if kind_loop else "Stopped") + " aarch64'\n")
        os.chmod(os.path.join(t, "bin", "colima"), 0o755)
        lock = os.path.join(t, "lock")
        for k, pid in slots.items():
            os.makedirs(f"{lock}.slots/{k}")
            open(f"{lock}.slots/{k}/owner", "w").write(f"x pid {pid} args 1 since 0\n")
        env = dict(os.environ, PATH=os.path.join(t, "bin") + ":" + os.environ["PATH"])
        return subprocess.run(["bash", "-c", f'LOCK="{lock}"\n{fn}\ndiff_busy; echo rc=$?'], env=env, capture_output=True, text=True).stdout.strip()

    def test_idle(self):
        self.assertEqual(self.run_fn({}, ["unrelated"]), "rc=1")

    def test_live_slot_is_busy(self):
        self.assertEqual(self.run_fn({"1": os.getpid()}, []), "rc=0")

    def test_dead_slot_is_not_busy(self):
        self.assertEqual(self.run_fn({"1": 999999}, []), "rc=1")

    def test_per_run_cluster_is_busy_only_while_its_pid_is_alive(self):
        self.assertEqual(self.run_fn({}, [f"argocd-diff-preview-880-{os.getpid()}"]), "rc=0")
        self.assertEqual(self.run_fn({}, ["argocd-diff-preview-880-999999"]), "rc=1")

    def test_running_kind_loop_profile_is_busy(self):
        self.assertEqual(self.run_fn({}, [], kind_loop=True), "rc=0")
        self.assertEqual(self.run_fn({}, [], kind_loop=False), "rc=1")

    def test_legacy_cluster_name_is_busy(self):
        self.assertEqual(self.run_fn({}, ["argocd-diff-preview"]), "rc=0")


class PendingStatuses(unittest.TestCase):
    """The script announces every check as pending first, and never leaves one pending (wake false-green, Dec 6)."""

    def setUp(self):
        t = self.t = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, t, True)
        os.makedirs(os.path.join(t, "bin")); os.makedirs(os.path.join(t, "home", "rivolt-worktrees")); os.makedirs(os.path.join(t, "scr"))
        sh = open(os.path.join(ROOT, "scripts", "ios-ci-local.sh")).read()
        open(os.path.join(t, "scr", "ios-ci-local.sh"), "w").write(sh)
        # the fake runner: "list" prints the checks, "run" ends per RESULTS (check=rc) and writes a result file
        open(os.path.join(t, "scr", "ios_ci_local_run.py"), "w").write(
            "import sys, json, os\n"
            "if sys.argv[1] == 'list':\n    print('build-test'); print('ui-tests (plan)'); print('ui-tests (rest)')\n"
            "else:\n"
            "    check = sys.argv[3]; res = sys.argv[sys.argv.index('--result') + 1]\n"
            "    if os.environ.get('HANG') == check:\n        os.kill(os.getppid(), 15); import time; time.sleep(5)\n"
            "    rc = int(dict(x.split('=') for x in os.environ['RESULTS'].split(';') if x).get(check, '0'))\n"
            "    json.dump({'passedTests': 1, 'failedTests': 0, 'skippedTests': 0, 'totalTestCount': 1, 'seconds': 60, 'xcode': 'x', 'xcodegen': 'y'}, open(res, 'w'))\n"
            "    sys.exit(rc)\n")
        for tool in ("yq", "xcodegen", "xcodebuild"):
            open(os.path.join(t, "bin", tool), "w").write("#!/bin/sh\necho '{}'\n")
            os.chmod(os.path.join(t, "bin", tool), 0o755)
        # gh: same-repo PR, a fixed head, and every statuses call appended to a log as "context state"
        open(os.path.join(t, "bin", "gh"), "w").write(
            "#!/bin/sh\n"
            "case \"$*\" in\n"
            "  *isCrossRepository*) echo false;;\n"
            "  *headRefOid*) cat \"$T/head\";;\n"
            "  api*statuses*) c=''; s=''; while [ $# -gt 0 ]; do case $1 in -f) shift; case $1 in context=*) c=${1#context=};; state=*) s=${1#state=};; esac;; esac; shift; done; echo \"$c $s\" >> \"$T/log\";;\n"
            "esac\n")
        os.chmod(os.path.join(t, "bin", "gh"), 0o755)
        # a repo whose refs/pull/7/head is a commit that has the workflow file
        repo = os.path.join(t, "scr")
        g = lambda *a: subprocess.run(["git", "-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", *a], check=True, capture_output=True, text=True).stdout.strip()
        g("init", "-q"); os.makedirs(os.path.join(repo, ".github", "workflows"))
        open(os.path.join(repo, ".github", "workflows", "ios.yml"), "w").write("jobs: {}\n")
        g("add", ".github"); g("commit", "-q", "-m", "x")
        sha = g("rev-parse", "HEAD"); g("update-ref", "refs/pull/7/head", sha); g("remote", "add", "origin", repo)
        open(os.path.join(t, "head"), "w").write(sha + "\n")

    def run_script(self, extra=(), results="", hang="", slow_gh=0, second_term=False):
        t = self.t
        env = dict(os.environ, PATH=os.path.join(t, "bin") + ":" + os.environ["PATH"], HOME=os.path.join(t, "home"), T=t,
                   CI_LOCAL_LOCK=os.path.join(t, "lock"), RESULTS=results, HANG=hang)
        self.proc = subprocess.run(["bash", os.path.join(t, "scr", "ios-ci-local.sh"), "7", *extra], env=env, capture_output=True, text=True, timeout=60)
        try:
            return [l.split() for l in open(os.path.join(t, "log")).read().splitlines()]
        except OSError:
            return []

    def states(self, log, check):
        return [l[-1] for l in log if " ".join(l[:-1]) == "local/" + check]

    def test_pending_first_then_terminal(self):
        log = self.run_script()
        self.assertEqual([" ".join(l[:-1]) for l in log[:3]], ["local/build-test", "local/ui-tests (plan)", "local/ui-tests (rest)"])
        self.assertEqual([l[-1] for l in log[:3]], ["pending"] * 3)
        for c in ("build-test", "ui-tests (plan)", "ui-tests (rest)"):
            self.assertEqual(self.states(log, c), ["pending", "success"])

    def test_only_limits_the_pending_set(self):
        log = self.run_script(extra=["--only", "build-test"])
        self.assertEqual(self.states(log, "build-test"), ["pending", "success"])
        self.assertEqual(self.states(log, "ui-tests (plan)"), [])

    def test_cannot_run_is_error_not_pending(self):
        log = self.run_script(results="ui-tests (plan)=2;ui-tests (rest)=1")
        self.assertEqual(self.states(log, "ui-tests (plan)"), ["pending", "error"])
        self.assertEqual(self.states(log, "ui-tests (rest)"), ["pending", "failure"])

    def test_interrupt_resolves_pending_to_error(self):
        log = self.run_script(hang="ui-tests (plan)")
        self.assertEqual(self.states(log, "build-test"), ["pending", "success"])
        self.assertEqual(self.states(log, "ui-tests (plan)"), ["pending", "error"])
        self.assertEqual(self.states(log, "ui-tests (rest)"), ["pending", "error"])

    def test_only_trims_spaces_and_unknown_names_stop_before_posting(self):
        log = self.run_script(extra=["--only", "build-test, ui-tests (rest)"])
        self.assertEqual(self.states(log, "build-test"), ["pending", "success"])
        self.assertEqual(self.states(log, "ui-tests (rest)"), ["pending", "success"])
        self.assertEqual(self.states(log, "ui-tests (plan)"), [])
        os.remove(os.path.join(self.t, "log"))
        log = self.run_script(extra=["--only", "build-test,ui-tests (nope)"])
        self.assertEqual((log, self.proc.returncode), ([], 2))
        self.assertIn("unknown check in --only: 'ui-tests (nope)'", self.proc.stderr)

    def test_a_second_signal_during_cleanup_does_not_cut_it_short(self):
        # The runner TERMs the script (its parent), then a slow gh gives a second TERM time to land while cleanup is posting.
        t = self.t
        gh = os.path.join(t, "bin", "gh")
        src = open(gh).read().replace("  api*statuses*)", "  api*statuses*) [ -f \"$T/term1\" ] && [ ! -f \"$T/term2\" ] && { touch \"$T/term2\"; kill -TERM $PPID 2>/dev/null; sleep 1; };", 1)
        # first status after the interrupt: mark term1 so the next call sends the second TERM
        open(gh, "w").write(src)
        open(os.path.join(t, "scr", "ios_ci_local_run.py"), "a").write("")
        runner = os.path.join(t, "scr", "ios_ci_local_run.py")
        r = open(runner).read().replace("os.kill(os.getppid(), 15);", "open(os.path.join(os.environ['T'], 'term1'), 'w').close(); os.kill(os.getppid(), 15);")
        open(runner, "w").write(r)
        log = self.run_script(hang="ui-tests (plan)")
        self.assertEqual(self.states(log, "ui-tests (plan)"), ["pending", "error"])
        self.assertEqual(self.states(log, "ui-tests (rest)"), ["pending", "error"])
        self.assertFalse(os.path.exists(os.path.join(t, "lock")), "the lock is released")

    def test_no_status_flag_posts_nothing(self):
        self.assertEqual(self.run_script(extra=["--no-status"]), [])


if __name__ == "__main__":
    unittest.main()
