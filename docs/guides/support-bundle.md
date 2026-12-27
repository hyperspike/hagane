# Support bundles

`hagane support bundle` writes a `.tar.gz` for a support engineer ([design](../design/shipping.md), §4).

- It only reads.
- **It sends nothing anywhere.** Read it, then share what you choose.

Run it where `hagane serve` runs, with its environment:

```
hagane support bundle                          # hagane-support-<time>.tar.gz here
hagane support bundle -o - > bundle.tgz
kubectl exec deploy/hagane -- hagane support bundle -o - > bundle.tgz
kubectl logs deploy/hagane --since 24h | hagane support bundle --logs -
```

| Flag | Effect |
|---|---|
| `-o file` or `-o -` | where to write it |
| `--logs DIR` or `--logs -` | add log files (`.log`, `.txt`, `.json`, `.jsonl`), or stdin, redacted, up to 64 MiB |
| `--names` | keep people's, orgs' and repos' names. By default each becomes `name-<hash>`, the same throughout one bundle |

`MANIFEST.txt` lists every file, and how much of each kind of secret was redacted.

| File | What |
|---|---|
| `version.json` | the binary's commit, Go version, platform and newest migration |
| `config.txt` | every `HAGANE_` setting. A value is shown only where it can't be secret: URLs without their user, password or query; durations, listen addresses and switches. Anything else says `(set)` |
| `databases.json` | each database (Hagane's, and the graph's and signals' when set): version, migrations, size, the 20 largest tables, connections, transactions open more than a minute (never their SQL), replication, extensions, WAL archiving |
| `work.json` | backlogs: Actions jobs, webhook deliveries, emails, imports, org exports, agent tasks, advisory locks |
| `services.json` | each service a setting names, dialled: reachable or not |
| `licence.json` | the licence's state, seats and expiry |
| `backup.txt` | `hagane backup status` |
| `metrics.txt` | a scrape of `HAGANE_METRICS_LISTEN`, when it's set |
| `logs/` | with `--logs` only |

**What it never holds:** issues, comments, files, commit messages, audit entries or SQL text.

**What the redactor removes from every file:**
- PEM blocks, Hagane's tokens, JWTs, bearer and basic credentials and AWS keys;
- passwords in URLs, and `password=`/`secret=`/`token=` values.

**Counts need the owner.** With `HAGANE_MIGRATE_DATABASE_URL` set, the backlogs are counted as the schema's owner, past row security. Without it, they're counted as `hagane_app` and may read low.
