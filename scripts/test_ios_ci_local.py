import json, os, subprocess, sys, tempfile, unittest
sys.path.insert(0, os.path.dirname(__file__))
import ios_ci_local_run as r

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def wf(steps, **job):
    return {"env": {"SIM_RUNTIME": "iOS 27.2"}, "jobs": {"j": {"name": "j (${{ matrix.shard }})", "runs-on": "xcode-27", "timeout-minutes": 5,
            "strategy": {"matrix": {"include": [{"shard": "a", "select": "-x"}]}}, "steps": steps, **job}}}


class T(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp()
        r.xcode_dev_dir = lambda app: "/x"
        r.runtime_present = lambda rt, d: True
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
                 {"name": "Test", "run": 'echo \'{"passedTests":3,"failedTests":0,"skippedTests":0,"totalTestCount":3}\' > "$RUNNER_TEMP/summary.json"; test "${{ steps.sim.outputs.udid }}" = ABC'}]
        rc, res = self.go(wf(steps))
        self.assertEqual(rc, 0)
        self.assertEqual((res["state"], res["totalTestCount"], res["passedTests"]), ("success", 3, 3))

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


class DiffBusy(unittest.TestCase):
    """The iOS run holds the Mac lock and waits for infra diff-preview slots (ops/ci-local/lock.sh in rivolt-infra) to end."""

    def run_fn(self, slots, clusters):
        import re
        src = open(os.path.join(ROOT, "scripts", "ios-ci-local.sh")).read()
        fn = re.search(r"(?ms)^diff_busy\(\) \{.*?^\}", src).group(0)
        t = tempfile.mkdtemp()
        os.makedirs(os.path.join(t, "bin"))
        with open(os.path.join(t, "bin", "docker"), "w") as f:
            f.write("#!/bin/sh\nprintf '%s\\n' " + " ".join(f"'{c}'" for c in clusters) + "\n")
        os.chmod(os.path.join(t, "bin", "docker"), 0o755)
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

    def test_legacy_cluster_name_is_busy(self):
        self.assertEqual(self.run_fn({}, ["argocd-diff-preview"]), "rc=0")


if __name__ == "__main__":
    unittest.main()
