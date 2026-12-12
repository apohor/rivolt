#!/usr/bin/env python3
"""Run one job of .github/workflows/ios.yml on this Mac (helper of scripts/ios-ci-local.sh).

  ios_ci_local_run.py list    WORKFLOW.json
  ios_ci_local_run.py run     WORKFLOW.json CHECK --checkout DIR --temp DIR --result FILE

WORKFLOW.json is `yq -o=json '.' ios.yml`. A check is a macOS job, or one entry of its matrix (the name is the job's
`name:` with the matrix filled in, else the job key), exactly the names GitHub shows. The steps are the workflow's own `run:`
steps, read from the checkout under test, so they cannot drift. Fails closed: an expression, step key or `if:` this runner does not
reproduce stops the run (exit 2, no verdict) instead of being skipped.

Fresh simulator: the device the workflow's `sim` step picks is replaced by a new one of the same type and runtime, created for this check
and deleted after it. It has never booted, like the device of a fresh GitHub runner: hangs that show only on a cold device (#2831, StoreKit
SKTestSession) showed only on GitHub while the local devices were warm. A device of a killed run (rivolt-ci-local-<pid>-..., pid gone) is
deleted by the next run.

Exit: 0 passed, 1 failed (a verdict), 2 cannot run here (no verdict: missing runtime, Xcode, a simulator that cannot be created, or an
unsupported workflow feature).
Stdlib only. Nothing from the environment that looks like a credential is passed to the steps or printed.
"""
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import threading
import time

EXPR = re.compile(r"\$\{\{\s*(.+?)\s*\}\}")
SECRET_ENV = re.compile(r"TOKEN|SECRET|PASSWORD|PASSWD|CREDENTIAL|API_?KEY|PRIVATE", re.I)
# The only step conditions this runner reproduces; any other `if:` refuses.
ALWAYS_AFTER_SIM = "always() && steps.sim.outcome == 'success'"
SELF_HOSTED_ONLY = "always() && runner.environment == 'self-hosted'"
JOB_IF_OK = "github.event.action != 'labeled'"
# The full-suite jobs (UI shards, iOS 26 compat): main, manual runs and PRs labelled full-ci on GitHub. A local run is asked for by
# name, so it runs them like the PR jobs.
JOB_IF_FULL = ("github.event_name != 'pull_request' || (contains(github.event.pull_request.labels.*.name, 'full-ci') && "
               "(github.event.action != 'labeled' || github.event.label.name == 'full-ci'))")
JOB_IFS = (None, JOB_IF_OK, JOB_IF_FULL)


class Unsupported(Exception):
    pass


def lookup(path, ctx):
    cur = ctx
    for part in path.split("."):
        if not isinstance(cur, dict) or part not in cur:
            return None
        cur = cur[part]
    return cur


def eval_expr(expr, ctx):
    """`a.b || 'lit' || c.d`: the first truthy operand. Nothing else is allowed."""
    for part in (p.strip() for p in expr.split("||")):
        m = re.fullmatch(r"'([^']*)'", part)
        if m:
            val = m.group(1)
        elif re.fullmatch(r"(matrix|steps|runner)(\.[A-Za-z0-9_-]+)+", part):
            val = lookup(part, ctx)
        else:
            raise Unsupported(f"expression ${{{{ {expr} }}}}")
        if val not in (None, "", False):
            return str(val)
    return ""


def subst(text, ctx):
    return EXPR.sub(lambda m: eval_expr(m.group(1), ctx), text)


def mac_jobs(wf):
    for key, job in (wf.get("jobs") or {}).items():
        runs_on = job.get("runs-on", "")
        if str(runs_on).startswith("ubuntu"):
            continue
        if job.get("if") not in JOB_IFS:   # label-gated jobs (screenshots, appstore) are not PR checks
            continue
        yield key, job


def checks(wf):
    """[(check name, job key, job, matrix entry)] in workflow order."""
    out = []
    for key, job in mac_jobs(wf):
        include = ((job.get("strategy") or {}).get("matrix") or {}).get("include")
        entries = include if include else [None]
        for entry in entries:
            ctx = {"matrix": entry or {}}
            name = subst(job["name"], ctx) if job.get("name") else key
            out.append((name, key, job, entry))
    return out


def clean_env(extra):
    env = {k: v for k, v in os.environ.items() if not SECRET_ENV.search(k)}
    env.update(extra)
    return env


def vtuple(v):
    return tuple(int(x) for x in re.findall(r"\d+", v or ""))


def selected_xcode():
    """(developer dir, version string) of the Xcode selected on this Mac, or (None, None)."""
    sel = subprocess.run(["xcode-select", "-p"], capture_output=True, text=True).stdout.strip()
    if not sel:
        return None, None
    ver = subprocess.run(["xcodebuild", "-version"], capture_output=True, text=True, env=clean_env({"DEVELOPER_DIR": sel})).stdout
    m = re.search(r"Xcode ([0-9.]+)", ver)
    return sel, (m.group(1) if m else None)


def xcode_dev_dir(app):
    """The developer dir for the job's Xcode: the pinned app if installed here; else the Mac's selected Xcode only when it is the pinned
    version or NEWER (the status then names the difference). An older one would post success from a compiler older than the one GitHub uses."""
    if app and os.path.isdir(app):
        return os.path.join(app, "Contents", "Developer")
    want = re.search(r"Xcode_?([0-9.]+)\.app", app or "")
    sel, have = selected_xcode()
    if want and sel and have and vtuple(have) >= vtuple(want.group(1)):
        return sel
    raise Unsupported(f"the job pins {os.path.basename(app or '?')}; this Mac has Xcode {have or 'none'} (older than the pin or unreadable)")


def runtime_present(rt, dev_dir):
    out = subprocess.run(["xcrun", "simctl", "list", "runtimes", "-j"], capture_output=True, text=True, env=clean_env({"DEVELOPER_DIR": dev_dir})).stdout
    ident = "SimRuntime.iOS-" + rt.replace("iOS ", "").replace(".", "-")
    return any(r.get("identifier", "").endswith(ident) and r.get("isAvailable", True) for r in json.loads(out or "{}").get("runtimes", []))


FRESH_PREFIX = "rivolt-ci-local-"


def sim_devices(env):
    """{runtime identifier: [device, ...]} from simctl."""
    out = subprocess.run(["xcrun", "simctl", "list", "devices", "-j"], capture_output=True, text=True, env=env).stdout
    try:
        return json.loads(out or "{}").get("devices", {})
    except ValueError:
        return {}


def fresh_simulator(udid, label, env):
    """Creates a device of UDID's device type and runtime, named rivolt-ci-local-<this pid>-<label>; returns (its udid, UDID's name)."""
    for rt, devs in sim_devices(env).items():
        for d in devs:
            if d.get("udid") != udid:
                continue
            name = FRESH_PREFIX + f"{os.getpid()}-" + re.sub(r"[^A-Za-z0-9]+", "-", label).strip("-")
            p = subprocess.run(["xcrun", "simctl", "create", name, d.get("deviceTypeIdentifier", ""), rt], capture_output=True, text=True, env=env)
            new = p.stdout.strip()
            if p.returncode != 0 or not re.fullmatch(r"[0-9A-Fa-f-]{36}", new):
                raise Unsupported(f"could not create a fresh simulator like {d.get('name')} ({rt}): {p.stderr.strip()[:200]}")
            return new, d.get("name", "")
    raise Unsupported(f"the simulator {udid} the sim step picked is not in simctl list")


def delete_simulator(udid, env):
    subprocess.run(["xcrun", "simctl", "shutdown", udid], capture_output=True, env=env)
    p = subprocess.run(["xcrun", "simctl", "delete", udid], capture_output=True, text=True, env=env)
    if p.returncode != 0:
        print(f"-- warning: could not delete the fresh simulator {udid}: {p.stderr.strip()[:200]}")
        return False
    return True


def sweep_fresh_simulators(env):
    """Deletes the fresh devices of runs that are gone (killed before their own cleanup)."""
    for devs in sim_devices(env).values():
        for d in devs:
            m = re.match(re.escape(FRESH_PREFIX) + r"(\d+)-", d.get("name", ""))
            if not m or int(m.group(1)) == os.getpid():
                continue
            try:
                os.kill(int(m.group(1)), 0)
                continue          # its run is alive
            except ProcessLookupError:
                pass
            except PermissionError:
                continue
            print(f"-- deleting {d['name']} ({d.get('udid')}): its run is gone")
            delete_simulator(d.get("udid", ""), env)


def run_step(script, cwd, env, log, timeout):
    """bash --noprofile --norc -eo pipefail -c SCRIPT (the flags GitHub uses); output to the log file; the whole process group is killed on timeout. Returns the exit code."""
    with open(log, "ab") as lf:
        p = subprocess.Popen(["bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script], cwd=cwd, env=env, stdout=lf, stderr=subprocess.STDOUT, start_new_session=True)
        try:
            return p.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            os.killpg(p.pid, signal.SIGKILL)
            p.wait()
            lf.write(f"\n-- step timed out after {timeout:.0f}s and was killed\n".encode())
            return 124
        except BaseException:
            # stopped (TERM unwinds as SystemExit): the step runs in its own session, so end it here, before run_check deletes its simulator
            # and ios-ci-local.sh frees the Mac lock
            os.killpg(p.pid, signal.SIGKILL)
            p.wait()
            lf.write(b"\n-- run stopped; the step was killed\n")
            raise


def tail(path, n=30):
    try:
        with open(path, errors="replace") as f:
            return "".join(f.readlines()[-n:])
    except OSError:
        return ""


def run_steps(job, ctx, base_env, checkout, log, job_deadline, out_file, xcodebuild_v, xcodegen_v, label, sim_env, created):
    """The job's steps in order; returns the name of the first failed step or None. Fresh simulators it creates are appended to CREATED."""
    failed_step = None
    for step in job["steps"]:
        sname = step.get("name", "(unnamed)")
        sid = step.get("id")
        bad = set(step) - {"name", "id", "run", "env", "uses", "with", "if", "working-directory", "timeout-minutes"}
        if bad:
            raise Unsupported(f"step '{sname}' has " + ", ".join(sorted(bad)))
        if "uses" in step:
            # The build cache (actions/cache/restore, /save) only speeds up a runner: this Mac keeps its own DerivedData. Skipped, if: and all.
            ok = step["uses"].startswith(("actions/checkout@", "actions/upload-artifact@", "actions/cache/restore@", "actions/cache/save@"))
            if not ok:
                raise Unsupported(f"step '{sname}' uses {step['uses']}")
            continue
        if sname.startswith("Select Xcode") or sname.startswith("Install XcodeGen"):
            print(f"-- skip: {sname} (this Mac's {xcodebuild_v}, xcodegen {xcodegen_v})")
            continue
        cond = step.get("if")
        if cond == SELF_HOSTED_ONLY:   # cleanup for a shared self-hosted Mac; this run is not a runner
            continue
        if cond is not None and cond != ALWAYS_AFTER_SIM:
            raise Unsupported(f"step '{sname}' if: {cond}")
        if cond == ALWAYS_AFTER_SIM:
            if ctx["steps"].get("sim", {}).get("outcome") != "success":
                continue
        elif failed_step:
            print(f"-- skip: {sname} (after the failed step '{failed_step}')")
            continue
        script = subst(step["run"], ctx)
        senv = dict(base_env)
        senv.update({k: subst(str(v), ctx) for k, v in (step.get("env") or {}).items()})
        cwd = os.path.join(checkout, step["working-directory"]) if step.get("working-directory") else checkout
        limit = min(60 * float(step.get("timeout-minutes", 360)), max(1.0, job_deadline - time.time()))
        print(f"-- {sname}", flush=True)
        rc = run_step(script, cwd, senv, log, limit)
        outcome = "success" if rc == 0 else "failure"
        if sid:
            outs = {}
            if sid == "sim" or os.path.getsize(out_file):
                for line in open(out_file):
                    k, _, v = line.rstrip("\n").partition("=")
                    if k:
                        outs[k] = v
                open(out_file, "w").close()
            if sid == "sim" and rc == 0 and outs.get("udid"):
                new, was = fresh_simulator(outs["udid"], label, sim_env)
                created.append(new)
                print(f"-- fresh simulator {new}: a new {was or 'device'} (never booted) instead of {outs['udid']}", flush=True)
                outs["udid"] = new
            ctx["steps"][sid] = {"outcome": outcome, "outputs": outs}
        if rc != 0:
            print(f"-- FAILED: {sname} (exit {rc})")
            failed_step = failed_step or sname
    return failed_step


def run_check(wf, name, checkout, temp, result_path):
    found = [c for c in checks(wf) if c[0] == name]
    if not found:
        print(f"no check named {name!r}; have: {', '.join(c[0] for c in checks(wf))}", file=sys.stderr)
        return 2
    _, key, job, entry = found[0]
    jif = job.get("if")
    if jif not in JOB_IFS:
        raise Unsupported(f"job if: {jif}")
    # needs: the local run takes no runner from another job (runs-on here is the Mac it runs on), so it is ignored.
    extra = set(job) - {"name", "if", "runs-on", "needs", "timeout-minutes", "env", "steps", "strategy", "permissions"}
    if extra:
        raise Unsupported("job keys " + ", ".join(sorted(extra)))
    env_wf = {k: str(v) for k, v in {**(wf.get("env") or {}), **(job.get("env") or {})}.items()}
    dev_dir = xcode_dev_dir(env_wf.get("XCODE_APP"))
    rt = env_wf.get("SIM_RUNTIME", "")
    if rt and not runtime_present(rt, dev_dir):
        raise Unsupported(f"no simulator runtime {rt} on this Mac")
    xcodebuild_v = subprocess.run(["xcodebuild", "-version"], capture_output=True, text=True, env=clean_env({"DEVELOPER_DIR": dev_dir})).stdout.split("\n")[0]
    xcodegen_v = subprocess.run(["xcodegen", "--version"], capture_output=True, text=True).stdout.strip().replace("Version: ", "")
    want = re.search(r"Xcode_?([0-9.]+)\.app", env_wf.get("XCODE_APP", ""))
    if want and not os.path.isdir(env_wf.get("XCODE_APP", "")) and not re.search(r"Xcode " + re.escape(want.group(1)) + r"\b", xcodebuild_v):
        xcodebuild_v += f" (CI uses Xcode {want.group(1)})"

    os.makedirs(temp, exist_ok=True)
    out_file, summary_file = os.path.join(temp, "github_output"), os.path.join(temp, "step_summary")
    for f in (out_file, summary_file):
        open(f, "w").close()
    ctx = {"matrix": entry or {}, "runner": {"temp": temp}, "steps": {}}
    base_env = clean_env({
        **env_wf, "DEVELOPER_DIR": dev_dir, "RUNNER_TEMP": temp, "GITHUB_OUTPUT": out_file,
        "GITHUB_STEP_SUMMARY": summary_file, "GITHUB_PATH": os.devnull, "CI": "true",
    })
    log = os.path.join(temp, "job.log")
    job_deadline = time.time() + 60 * float(job.get("timeout-minutes", 60))
    t0 = time.time()

    sim_env = clean_env({"DEVELOPER_DIR": dev_dir})
    sweep_fresh_simulators(sim_env)
    created = []
    try:
        failed_step = run_steps(job, ctx, base_env, checkout, log, job_deadline, out_file, xcodebuild_v, xcodegen_v, name, sim_env, created)
    finally:
        if created and threading.current_thread() is threading.main_thread():
            signal.signal(signal.SIGTERM, signal.SIG_IGN)   # a second TERM must not cut the delete short
        for u in created:
            if delete_simulator(u, sim_env):
                print(f"-- deleted the fresh simulator {u}")

    counts = {}
    try:
        s = json.load(open(os.path.join(temp, "summary.json")))
        counts = {k: s.get(k) for k in ("passedTests", "failedTests", "skippedTests", "totalTestCount")}
    except (OSError, ValueError):
        pass
    state = "failure" if failed_step else "success"
    res = {"state": state, "seconds": int(time.time() - t0), "xcode": xcodebuild_v, "xcodegen": xcodegen_v,
           "failed_step": failed_step, **counts}
    json.dump(res, open(result_path, "w"))
    if failed_step:
        print("---- last lines of the job log ----")
        print(tail(log))
    return 0 if state == "success" else 1


def main(argv):
    if len(argv) >= 3 and argv[1] == "list":
        for c in checks(json.load(open(argv[2]))):
            print(c[0])
        return 0
    if len(argv) >= 4 and argv[1] == "run":
        # TERM (ios-ci-local.sh stopped) unwinds through run_check's finally, which deletes the fresh simulator
        signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
        wf = json.load(open(argv[2]))
        name = argv[3]
        opts = dict(zip(argv[4::2], argv[5::2]))
        try:
            return run_check(wf, name, opts["--checkout"], opts["--temp"], opts["--result"])
        except Unsupported as e:
            print(f"-- cannot run locally: {e}", file=sys.stderr)
            return 2
    print(__doc__, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
