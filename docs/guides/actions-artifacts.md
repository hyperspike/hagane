# Actions: artifacts

Jobs keep files between jobs, and for people to download, with the
artifacts v4 protocol: the results service's `ArtifactService`, over
Twirp, at `<url>/twirp/github.actions.results.api.v1.ArtifactService/`.
Both runners point jobs at it (`ACTIONS_RESULTS_URL` is the forge's URL)
and hand each task a runtime token (`ACTIONS_RUNTIME_TOKEN`) that's good
while the task runs.

## Setting it up

Artifacts are kept in a blob store, which `HAGANE_BLOB_URL` names:

| Value | Store |
|---|---|
| `s3://bucket/prefix` | An S3 bucket; `AWS_*` configure the client. `HAGANE_BLOB_S3_ENDPOINT` names an S3-compatible endpoint (MinIO, say), and `HAGANE_BLOB_S3_PATH_STYLE=1` addresses the bucket in the path. |
| `file:///an/absolute/directory` | A directory, for small installs and development. |

Blobs over 16 MiB go to S3 in parts. Hagane drops the parts of an upload
that fails, which needs `s3:AbortMultipartUpload` as well as
`s3:PutObject`, `s3:GetObject` and `s3:DeleteObject`. A server that stops
mid-upload leaves them, so give the bucket a lifecycle rule that aborts
incomplete multipart uploads after a day.

Unset, there's no store, and jobs' uploads fail with `unavailable`. Each
org may keep `HAGANE_ACTIONS_ARTIFACT_QUOTA` bytes of artifacts (default
10 GiB); a block that would take it past that is refused with 413.

## In a workflow

GitHub's `actions/upload-artifact@v4` and `download-artifact@v4` refuse
to run anywhere but github.com, `*.ghe.com` and `*.localhost` (they take
any other host for GitHub Enterprise Server). They fail the same way on
Gitea and Forgejo. Use Forgejo's forks, which speak the same protocol
without that check:

```yaml
steps:
  - run: make dist
  - uses: https://code.forgejo.org/forgejo/upload-artifact@v4
    with: {name: dist, path: dist}
```

and, in a later job of the run:

```yaml
steps:
  - uses: https://code.forgejo.org/forgejo/download-artifact@v4
    with: {name: dist, path: dist}
```

A job sees its run's artifacts, the latest attempt's of each name. It
can't reach another run's: `run-id` with a token, which goes through
GitHub's REST API, isn't supported. The v3 protocol (`upload-artifact@v3`)
isn't served.

## Keeping and deleting

An artifact is kept for 90 days, or for the job's `retention-days` (at
least one). People with `repo.actions.read` list a run's artifacts
(`listRunArtifacts`) and download them (`downloadArtifact`). Downloads
are always served as `application/octet-stream` with
`Content-Disposition: attachment` and a sandboxing CSP, because a job
made them. `deleteArtifact` needs `repo.actions.write` and is audited
(`workflow.artifact.deleted`).
