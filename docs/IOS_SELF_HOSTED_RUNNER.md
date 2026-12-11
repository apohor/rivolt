# iOS PR checks on your own Mac

Every iOS PR job (`build-test` and the four `ui-tests` shards in `.github/workflows/ios.yml`) normally waits for an `xcode-27` runner.
When the repository variable `IOS_PR_RUNNER` is set to a runner label, PRs from this repo's own branches run those jobs on the
self-hosted Mac with that label instead. The routing does not depend on the PR's own contents:

| Run | Where it runs |
| --- | --- |
| PR from a branch of this repo, `IOS_PR_RUNNER` set | the Mac labelled `IOS_PR_RUNNER` |
| PR from a fork | `xcode-27` (never the Mac) |
| push to main, manual run | `xcode-27` |
| `unit-tests-ios-26-compat`, `screenshots`, `appstore`, TestFlight | unchanged |

To go back to GitHub's runners, delete the variable. Nothing else changes.

## What the Mac needs

- Xcode 27.2 at `/Applications/Xcode_27.2.app`, the path in `XCODE_APP` at the top of `ios.yml`. The jobs set `DEVELOPER_DIR` to it,
  so your own `xcode-select` choice is left alone and no step uses sudo.
- The iOS 27.2 simulator runtime (`SIM_RUNTIME`), with an iPhone simulator and an iPhone 17e (the `plan-small` shard).
- `jq` (`brew install jq`). `python3`, `git`, `curl` and `unzip` come with macOS and Xcode.
- Enough room for one DerivedData per job (a few GB). The jobs restore main's build cache, as on GitHub's runners.

## Set up the runner

1. On GitHub, go to **Settings → Actions → Runners → New self-hosted runner** for `apohor/rivolt` and pick macOS and your
   architecture. Run the download commands it shows in a new folder, for example `~/actions-runner/rivolt-1`.
2. Configure it with a label of its own. The token is the one that page shows, and it is valid for an hour:

   ```sh
   ./config.sh --url https://github.com/apohor/rivolt --token <TOKEN> --name rivolt-mac-1 --labels rivolt-mac --unattended
   ```

3. Run it as a service so it starts with your login and survives a reboot:

   ```sh
   ./svc.sh install && ./svc.sh start
   ```

4. Under **Settings → Secrets and variables → Actions → Variables**, add `IOS_PR_RUNNER` = `rivolt-mac`.
5. Under **Settings → Actions → General**, set the approval for fork pull request workflows to require approval for all
   external contributors. The workflow already keeps fork PRs off the Mac. This setting is a
   second guard, because a self-hosted runner on a public repository runs whatever code it is given.

## Several jobs at once

One runner runs one job at a time, so one runner works through the five jobs in turn. That is well over an hour from a cold
cache (on GitHub's runners the jobs took 13 to 25 minutes each), and less once main's cache is restored. To run jobs side by side, repeat steps 1 to 3 in another folder (`rivolt-2`) with
another `--name` and the same `--labels rivolt-mac`. Each runner boots its own simulator. Two runners suit most Apple silicon
laptops, and three need about 32 GB of memory.

## When the Mac is asleep or offline

Jobs routed to it wait in the queue until it comes back. GitHub does not move them to `xcode-27`. Before closing the lid for a
while, delete `IOS_PR_RUNNER`, or keep the Mac awake while it works (`caffeinate -s`). `scripts/ios-ci-local.sh` still works as before
and doesn't need the runner service.
