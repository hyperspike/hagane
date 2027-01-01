# Actions: reading other repos with the job's token

A job's token (`GITHUB_TOKEN`, `GITEA_TOKEN`, `FORGEJO_TOKEN`) works on
its own repo as the job's `permissions:` say. It can also **read** another
repo, never write one, much as on GitHub. The design is in
[S4: Actions §5.1.1](../design/s4-actions.md).

## Which repos a job can read

| The other repo | A trusted run (a push, an inside pull request, `pull_request_target`, a schedule, a trusted author's fork) | An untrusted fork pull request's run | An agent's run |
|---|---|---|---|
| public | yes | yes | only with `agents: true` |
| in the same org, with `access_level: organization` | yes, within the job's read permissions | no | only with `agents: true` too |
| anything else | no | no | no |

- "Within the job's read permissions" means what the job's `permissions:`
  grant at read level. The default (`contents: read`) clones and reads
  files; `permissions: {}` reads nothing there.
- An agent's run never reads a repo that hides files from agents.
- A push to another repo is refused (403), whatever the job may do in its
  own.

## Letting the org's jobs in

A repo admin sets it (it's audited as `actions.access.set`):

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  https://hagane.example/api/v1/repos/acme/gitdb/actions/access \
  -d '{"access_level": "organization"}'
```

`{"access_level": "organization", "agents": true}` lets agents' runs in
too. `{"access_level": "none"}` turns it off; a public repo stays readable
to every job but an agent's. `GET` on the same path shows the setting
(`repo.actions.read`).

## In a workflow

```yaml
steps:
  - uses: actions/checkout@v4
  - uses: actions/checkout@v4
    with:
      repository: acme/gitdb
      path: gitdb
```

`actions/checkout` uses the job's token for the second repo too. Through
the API, the same token reads the repo's branches, files and the rest of
what the read role holds (again within the job's permissions, for a
non-public repo).

## The audit log

Each read is recorded in the **read** repo's org, as `actions.repo.read`:
the Actions bot as the actor, the job's credential, and in its detail
`via` (`git`, `api` or `lfs`), the reading repo (`source`), the run, job,
attempt and trust. A clone is two or three records (one per git request).
If Hagane can't write the record, the read is refused.

## What changed

Before this, a job's token read, through the API, every repo the Actions
bot could see: public, `limited`, and all of its enterprise's `internal`
repos, from any run. It now reads only what the table above allows: give
an `internal` repo `access_level: organization` for its own org's jobs to
keep reading it.
