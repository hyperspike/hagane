# Recovering a Hagane that hosts its own source

Once Hagane's source lives on a Hagane instance ([dogfooding](../dogfood.md)), a bad release
can break the tool you would use to fix it. This runbook is for that case. The way back runs
through GitHub: the [push mirror](push-mirror.md) keeps `github.com/hyperspike/hagane` current,
and GitHub's own CI and `release.yaml` still build and publish releases.

**Status.** Nobody has run this. It puts together the steps in [upgrading](upgrades.md),
[maintenance mode](maintenance.md), [backups and restore](backup-restore.md) and
[emergency override](../design/emergency-override.md). Drill it before cutover (the end of
this page).

## Before every upgrade

- `hagane upgrade check` with the new release passes. It blocks unless every database can be
  restored to within the last hour and the newest cut is under 15 minutes old
  (`--allow-no-backup` turns that into a warning; don't use it here).
- Note the newest restorable cut (`hagane backup status`) before `hagane migrate` runs. It is
  where a restore lands if the new schema has to go.
- GitHub's side still works: `.github/workflows/ci.yaml` and `release.yaml` are unchanged,
  GitHub's `main` matches Hagane's, and the maintainer can still open and merge a pull request
  there.

## 1. Stop the damage

- First, stop the push mirror, so a broken or rolled-back `main` doesn't reach GitHub:
  `PATCH /repos/hyperspike/hagane/mirrors/{id}` with `{"enabled": false}`. Do it before
  maintenance, which refuses that write like any other. If the instance is down, the mirror
  isn't running either, but disable it as soon as you can reach the API, before a new release
  starts serving. Its pushes are forced, so without a `non_fast_forward` rule on GitHub it
  would overwrite a fix made there.
- If the instance still serves but writes are doing harm, put it in maintenance:
  `hagane maintenance on --reason "bad release vX.Y.Z" --wait`. Writes are then refused with
  503, and so is `git push`, over HTTP and SSH.

## 2. Roll back the binary, if the schema allows it

Going back isn't supported as an upgrade path: `hagane upgrade check` blocks when a process is
newer than the release being checked. What can work is running the previous release's image
against the new schema:

- A binary against a newer schema is fine unless a contract migration set a `min_binary` past
  it. `serve` refuses to start on a schema whose `min_binary` is past its own
  ([maintenance and upgrades](../design/maintenance-and-upgrades.md), rule 1).
- So roll the previous image back out. If it starts, the release's migrations were expand-only
  and it serves. Go on to step 3 for the fix.
- If it refuses, the schema can't go back without a restore (step 4), or you roll forward with
  a fix built on GitHub (step 3).

## 3. Build the fix on GitHub

GitHub's repository is a copy of Hagane's `main` and tags, as of the mirror's last run.

1. Branch from GitHub's `main`, fix it there, and open a pull request on GitHub. GitHub's CI runs
   as it did before the move.
2. Merge it on GitHub, then tag the fixed release (`vX.Y.Z+1`) and push the tag to GitHub.
   `release.yaml` builds and signs the images to ghcr.io, and the chart.
3. Upgrade the instance to it as usual: `hagane upgrade check`, then the plan
   ([upgrading](upgrades.md)), then `hagane maintenance off`.

Then bring Hagane's `main` level with GitHub's, before the mirror runs again:

1. The fix exists on GitHub as a commit Hagane doesn't have. `main-protect` refuses a plain push
   to `main` from everyone, so start an emergency override for the issue that tracks the outage
   (`startEmergencyOverride`, `x-passkey: required`, so in the browser; at most 240 minutes).
   While it lasts you are a bypass actor of every ruleset on the repository.
2. Fast-forward Hagane's `main` and push the tag:

   ```sh
   git fetch https://github.com/hyperspike/hagane.git main 'refs/tags/*:refs/tags/*'
   git push https://hagane.example.com/hyperspike/hagane.git FETCH_HEAD:refs/heads/main vX.Y.Z+1
   ```

   The push is a fast-forward, so `non_fast_forward` isn't involved. Each push made under the
   override is audited as `override.used`.
3. End the override (`endEmergencyOverride`), and enable the mirror again. Check it
   ([push mirror](push-mirror.md), Checking that it ran): `last_status` should be `ok`, with
   nothing to push.

If a pull request merged on Hagane after the mirror last ran, Hagane's `main` and GitHub's have
diverged. Rebase the fix onto Hagane's `main` on Hagane instead, and let the mirror carry it to
GitHub.

## 4. Restore from backup

Restore only when the data is damaged or the schema has to go back. Everything written after the
cut is lost, except what reconcile replays. Follow [backups and restore](backup-restore.md),
Restoring, in its order:

1. Stop every Hagane process and gitdb's writes.
2. Save the tail (`hagane restore save-tail --cut <cut> --out tail.json`) if the databases can be
   read.
3. Keys at their latest, never restored to before the data.
4. Restore all four databases to the cut noted before the upgrade.
5. gitdb's `pitr-resync`.
6. `hagane restore reconcile --cut <cut> --tail tail.json --dry-run`, then without `--dry-run`.
7. Start the release that ran before the upgrade, and do what reconcile's report asks.

After a restore:

- Every browser session has ended, and every signing key has been retired. API tokens made
  after the cut are gone, because the database no longer has them. Make the sessions new ones.
- Branches pushed after the cut are gone from Hagane. They may still be on GitHub (through the
  mirror, if it ran) or in the sessions' checkouts. Push them again from there.
- Pull requests whose head gitdb lacks are marked as needing a push.

## The drill, before cutover

Do this once before moving, and again after any change to how the instance is backed up:

1. `make restore-drill`. It restores a demo stack of its own to a cut and checks what survived.
   It proves the tooling, not your backups.
2. Restore the real instance's base backup and WAL to a cut, into scratch clusters. Run
   reconcile there against a scratch Hagane, and check that `hyperspike/hagane` clones, its
   pull requests list, and `gitdb-admin check --full` is clean. Note the RPO and the RTO. The
   drill's figures (RPO 77 s, RTO 14 s on a laptop) don't predict yours.
3. On a scratch repository with a push mirror, rehearse step 3: fix on GitHub, fast-forward
   Hagane under an override, and re-enable the mirror.
4. Write down where the runbook's inputs live: the GitHub account for the mirror, the passkey
   for the override, the ghcr.io image names, and the backup buckets.
