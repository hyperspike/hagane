# Git LFS storage

Git LFS works once Hagane has a blob store (`HAGANE_BLOB_URL`, in the
[artifacts guide](actions-artifacts.md)). This page is about who carries
the files: Hagane, or the bucket itself.

## Straight to the bucket

With S3, git-lfs can send and fetch files at the bucket, with URLs Hagane
signs. Hagane then carries none of the bytes.

| Setup | Files go |
|---|---|
| AWS S3 | Straight to the bucket |
| `HAGANE_BLOB_S3_ENDPOINT` alone | Through Hagane, since clients may not reach that address |
| With `HAGANE_BLOB_S3_PUBLIC_ENDPOINT` | Straight to the bucket, at that address |
| `file:///…` | Through Hagane |

`HAGANE_LFS_DIRECT=on` or `off` overrides this. Before you turn it on, check that:

- **Everyone who uses LFS can reach the bucket's address**, Actions
  runners included. Hagane can't check this. If someone can't, their
  pushes and clones of LFS files fail.
- **You accept that a URL works for 15 minutes.** Someone who loses
  access, or is outside the org's IP allowlist, can use a URL they were
  given until then. If you can't accept that, use `off`.

The bucket needs no public access and no CORS rules. Hagane's own
credentials need `s3:PutObject`, `s3:GetObject`, `s3:DeleteObject`,
`s3:AbortMultipartUpload` and, so that a missing file is told apart from a
refusal, `s3:ListBucket`. With short-lived credentials, a URL stops
working when they expire; git-lfs then asks for another.

## Which stores take uploads

The store must refuse bytes that don't have the file's hash. Hagane tries
that at startup and logs the answer:

- `git lfs: files go straight to and from the store`: it does.
- `git lfs: uploads go through Hagane, and downloads straight from the
  store`: it doesn't, and the line says what it did wrong.
- `git lfs: uploads go through Hagane until the store can be checked`: it
  couldn't be reached. Hagane tries again each minute.

MinIO passes. Other stores haven't been tried.

Files over 5 GB are always uploaded through Hagane, and downloaded from
the bucket. Hagane removes unfinished uploads from the bucket after a day.
