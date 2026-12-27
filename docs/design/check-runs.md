# Check runs, annotations, test and coverage reports (roadmap #8)

Commit statuses (00045) say pass or fail in a context, and nothing more. CI, linters, agents and reviewers need to say where, and why: GitHub's check runs carry an output (a title, a Markdown summary and text) and annotations on lines of files, and GitHub's tools post them. This adds them to Hagane, in three slices.

## Decisions

1. **GitHub's model, without suites.** A check run has a name, a head commit, a status (`queued`, `in_progress`, `completed`), a conclusion once completed (`success`, `failure`, `neutral`, `cancelled`, `skipped`, `timed_out`, `action_required`), an output and annotations. GitHub groups runs into a suite per app; Hagane has no apps, and the creator plays that part, so there are no suites.
2. **A check run is also a commit status.** Each write to a check run writes a status of the same name, as the run's own: `queued` and `in_progress` are pending, `success`, `neutral` and `skipped` succeed, `cancelled` is an error and the rest fail. So required status checks, the merge queue, auto-merge, the combined status and everything that reads statuses through `/compat/gitea` (Renovate) see check runs with no change. The status carries the run's id, and the SPA links to the run from it.
3. **Who may write.** Creating one needs `repo.statuses.write`, as a status does. Only its creator may update it: another principal posts its own run. Actions' runs have no creator and can't be updated through the API.
4. **Annotations.** At most 50 a request, as GitHub has it, and 1000 a run. Each has a path (or none, for the run as a whole, which only Actions makes), lines, columns when on one line, a level (`notice`, `warning`, `failure`), a title, a message and raw details. An update appends; it never replaces.
5. **Actions jobs are check runs.** Every job of a run on a commit gets a check run, named as its status is, that follows the job. The `::error`, `::warning` and `::notice` workflow commands in its log become its annotations, as on GitHub. A rerun clears the annotations its last attempt's log made.
6. **Rendering.** The summary and text are Markdown, rendered and sanitized by `internal/markup` with `render=html`, like issue bodies. Nothing the run says is trusted HTML.

## Slices

1. **Check runs** (00150): the tables, the API (create, update, read, list a commit's, list a run's annotations), statuses mirrored, Actions jobs as check runs with workflow-command annotations, and the SPA's check run page linked from the checks list.
2. **Annotations in the diff** (no migration): the head's annotations, from the latest run of each name, under the last line of their range that a pull request's or a commit's diff shows; those on lines it doesn't show are listed apart, as outdated review threads are. One operation, listCommitCheckAnnotations, at most 3000.
3. **Test and coverage reports** (00166): reports uploaded to a check run and read there, and the changed lines' coverage on a pull request. See below.

## Test and coverage reports

7. **Uploaded to a run, by its creator.** `POST …/check-runs/{check_run_id}/reports?format=` takes the file's bytes, at most 10 MiB, in one of `junit`, `cobertura`, `lcov` and `go` (a `go test -coverprofile` profile), and at most 20 a run. Only the run's creator may, as with an update; an Actions job does it with its job token (`checks: write`) on a run it created, as GitHub's report actions do. The file isn't kept: what it says is.
8. **Tests are counted from the cases**, not the suites' own totals, which tools get wrong: total, failed, errored, skipped and the time. Each failure or error is a `failure` annotation (the case's name as its title; its message, and what it printed as raw details), on the case's `file` and `line` when the report has them, else on the run as a whole; at most 200 a report, within the run's 1000. A report doesn't conclude the run, nor touch its summary: its creator does that.
9. **Coverage is by line.** Each file's covered and missed lines are kept (a line is covered when anything on it ran), at most 20,000 files a report, so the totals and the changed lines can be counted. Paths in reports are matched to the repo's by suffix, as they're often absolute or Go import paths: `github.com/acme/widgets/a/b.go` and `/home/ci/src/a/b.go` are `a/b.go`.
10. **On a pull request**, the coverage is that of the latest run of each name with coverage at the head; where several cover a line, it's covered if any covered it. `GET …/pulls/{number}/coverage` gives the head's figure and the changed lines' (the added and changed lines that the reports have), with each file's uncovered changed lines, which the files view marks.

## Not doing

- Check suites as their own resource, and `actions` (buttons) on a run: they need apps that listen. A creator's runs on a commit stand in for a suite in `check_suite.completed` events, and `rerequestCheckRun` asks for a run again by event, for workflows and webhooks (00288, s4-actions.md §4).
- GitHub's exact paths: Hagane's API is its own, and `/compat/gitea` has no check runs to mimic, as Gitea has none.
