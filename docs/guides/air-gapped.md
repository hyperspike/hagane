# Installing without internet access

Hagane never phones home, and its licence is checked on the server ([design](../design/shipping.md), §5). These steps cover everything else that would reach out.

## 1. On a connected machine: the bundle

```
make airgap-bundle                 # OUT=dist/airgap-<date>, GITDB=../gitdb
```

It writes one directory:

| Path | What |
|---|---|
| `images.tar` | every image in `deploy/airgap/images.txt` (`docker save`) |
| `images.digests` | each image's id, to check after loading |
| `advisories/` | OSV's six archives, from `hagane graph advisories fetch` |
| `LICENSE` and `THIRD_PARTY_NOTICES.txt` | |
| `SHA256SUMS` | checksums of all of it |

Carry the directory inside. Run `shasum -a 256 -c SHA256SUMS` there to check it.

## 2. Inside: the images

```
docker load -i images.tar
```

Or push them into your own registry; that can be another Hagane's. Then compare `docker image inspect --format '{{.Id}}'` against `images.digests`.

**The Kubernetes install itself waits for the forge-operator driver (roadmap #3).** Until then, the compose layout in `deploy/compose` is the supported shape.

**Job containers are yours to mirror.** That means the images your workflows run in, such as `node:22` or `golang:1.27`.

## 3. Settings

Set `HAGANE_AIRGAPPED=1`. It turns off every public default:

| What | Default | Air-gapped |
|---|---|---|
| Dependency fetching for the graphs | the public registries, for repos that turn it on | off, unless `HAGANE_GRAPH_REFERENCE_REGISTRIES` names mirrors. A Go mirror also needs `HAGANE_GRAPH_REFERENCE_GOSUMDB`: a checksum database mirror, or `off` to trust the mirror |
| OSV advisories | daily from Google's bucket | off, unless `HAGANE_GRAPH_ADVISORIES_URL` names a mirror; or imported from files (step 4) |
| A step's `uses:` without a host | `https://github.com` | the cell itself (`HAGANE_BASE_URL`); or set `HAGANE_ACTIONS_DEFAULT_URL` |

Everything else Hagane reaches is something you configure: the IdP, SMTP, webhooks, audit streams, Ollama, OpenBao, the blob store, importers' hosts and WAG issuers.

**Actions.** Mirror the actions your workflows use into the cell, keeping their names. `actions/checkout` must be a repo at `HAGANE_BASE_URL/actions/checkout`, which an org named `actions` holds. Push it there, or import it from a copy brought inside.

## 4. Advisories from files

```
hagane graph advisories import advisories/      # as HAGANE_GRAPH_REFERENCE_DATABASE_URL
```

Repeat with a newer bundle to update them. Matching against the dependency graphs happens as it does when they're fetched.

## 5. Check

```
hagane airgap check            # every host the settings name; public ones marked
hagane airgap check --probe    # and whether this machine can reach the internet
```

With `HAGANE_AIRGAPPED=1`, the check fails if a setting names a public host, or, with `--probe`, if the internet answers.
