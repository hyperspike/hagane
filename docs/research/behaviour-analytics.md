# Behaviour analytics for security: mapping, flagging, auditing, rejection (2026-12-24)

*Research, 2026-12-24. Dan answered §9 the same day; §10 records the answers. The design comes next, together with clone auditing (roadmap #13).*

**Method:** an inventory of what `main` (70fd7858) records and enforces today, plus web research on GitHub, GitLab, Bitbucket Data Center, Forgejo, the IdPs (Entra, Okta, Google Workspace), incident write-ups, standards and EU privacy rules. Anything not confirmed against a primary source is marked **[unverified]**.

**The four verbs**, as this document uses them:
- **Mapping:** knowing, per principal and credential, what normal looks like: where it connects from, what it touches, how much, and when.
- **Flagging:** a detection that says "this departs from normal, or matches a known attack shape", and raises a finding.
- **Auditing:** a record of the behaviour and the finding that a person can investigate, export and prove.
- **Rejection:** acting on it: refuse the request in-line, ask for step-up, throttle, or freeze the principal or credential.

## 1. What Hagane already has

Hagane is closer than most forges. Most of the hard parts (an immutable log, attribution, one authorization chokepoint) exist.

| Area | What exists | Where |
|---|---|---|
| Audit log | One row per successful write, in the write's transaction. Actor, kind (user, bot, agent, idp, deploy_key), on-behalf-of, credential id, run, org, resource, IP, user agent, detail. About 196 events from `x-audit`; specgen refuses a write without one | `audit_log` (00001, 00005, 00018, 00028); `internal/server/authz.go:263-350` |
| Integrity | Per-enterprise hash chain, UPDATE/DELETE blocked by trigger, anchors in S3 Object Lock, `verify` API | 00018, 00020; `internal/auditlog/s3.go` |
| Delivery | HTTPS (HMAC-signed JSON lines) and Splunk HEC streams; JSONL and CSV export; pruning waits for anchors, delivery and legal hold | 00020, 00023; `internal/auditlog/worker.go` |
| Sign-in | IdP only (OIDC, SAML). `auth.login`, `auth.login.failed` with a reason, `auth.logout`. `amr`/`acr` kept; providers can require a minimum `acr` | 00005, 00120; `internal/login` |
| Credentials | Sessions, tokens and SVIDs in `credentials`, with `last_used_at` (once a minute), expiry, revocation; sessions keep their sign-in IP and user agent (00124). PATs always expire, at most 366 days | 00005, 00097, 00124 |
| Controls that refuse | IP allowlists inside `hagane_sso_satisfied` (web, tokens and git); SSO enforcement; rulesets (enforced or evaluate); secret scanning that refuses live Hagane tokens; agents never force-push; `x-agent` allow/approve/deny with digest-bound approvals; protected environments | 00017, 00029, 00116, 00117, 00125; `internal/authz` |
| Agents | Agent principals act on behalf of a human, with the intersection of their grants; per-run credentials stamp `run` on every audit row; agent workflow runs never get secrets | 00019, 00028, 00066 |
| Deprovisioning | SCIM deactivation soft-deletes the principal and its agents and revokes every credential at once | 00009 |
| Coming | Per-principal rate limits in Valkey, `rate_limit.exceeded` audit record, token policy checked at use | branch `token-policy` (step 1 built) |

## 2. What is missing

1. **Refusals aren't recorded.** The audit middleware returns on error (`authz.go:326`), so 401s, 403s, IP-allowlist refusals, ruleset and secret-scan push rejections, refused SVIDs and invalid bearer tokens leave no trace. Only failed IdP sign-ins do. Refusals are the strongest attack signal there is: credential stuffing, a stolen token probing, an agent pushing its scope.
2. **Reads aren't recorded.** Clone and fetch (roadmap #13; gitdb caches the `Check` answers, so they can't be counted), LFS downloads, registry pulls (a slog line only), archive downloads and API GETs. Exfiltration is a read.
3. **No usage history per credential.** One `last_used_at`; SSH and deploy keys have none; a token's IP is never stored.
4. **Anonymous activity isn't audited** (`authz.go:265`).
5. **No risk, finding or alert model.** No baselines, no ASN or geo data, no device notion.
6. **No way to freeze.** Apart from SCIM deactivation and owners revoking bot and agent tokens, an admin can't suspend a person, list or revoke another user's sessions and tokens, or quarantine a credential.
7. **Agents:** no per-session view across tool calls (mcpgw passes through, so each call is audited as a REST call, but nothing ties a session's calls together), no per-run budget, and the spec's "enterprise and org policy can tighten `x-agent`" has no code.
8. **Pushes live only in the `events` outbox,** which isn't chained, and is not the audit log.
9. **The audit log can't take the volume.** Inserts take a per-enterprise advisory lock and chain row by row. That is why registry pulls were kept out. Behaviour telemetry needs its own path (enterprise.md #8 already said so for git reads).
10. **No step-up** for risky operations, other than agent approvals. MFA strength is whatever the IdP asserts.

## 3. What the incumbents ship

| Forge | Behaviour detection | Response |
|---|---|---|
| **GitHub** | Audit log 180 days; git events 7 days, by stream or export only. Optional IP disclosure (off by default, retroactive once on). `hashed_token` on entries ties actions to a credential. Sign-in verification by email for new devices on non-2FA accounts. No documented per-user anomaly detector for enterprises **[unverified absence]** | Automatic revocation of tokens pushed to public repos; unused tokens revoked after a year; Credential Revocation API; push protection with delegated bypass (requests expire after 7 days); sudo mode |
| **GitLab** (Ultimate) | **Git abuse rate limit:** unique repos downloaded, cloned, pulled, fetched or forked per user in a window (up to 10,000 repos, 10 days). No default thresholds. Tokens count; admins, deploy tokens and deploy keys are exempt. Streaming-only `repository_git_operation` event (never stored) | Notify-only, or **auto-ban** (can't sign in or reach non-public groups over HTTP or SSH); user is warned first; up to 100 users excluded |
| **Bitbucket DC** | Per-user token bucket (60, refilling at 5/s), per node; a stability control. Atlassian Guard Detect (cloud) covers admin, export and download anomalies for Jira and Confluence; Bitbucket only for public-access changes | 429 |
| **Forgejo / Gitea** | Abuse reports and a moderation queue, off by default. No security audit log **[unverified absence]** | Delete content, lock account |

**The market gap:** no self-hosted forge ships behaviour detection. GitLab's abuse limit is the only precedent, and it misses deploy keys, deploy tokens and everything but downloads.

Sources: [GH audit log](https://docs.github.com/en/enterprise-cloud@latest/admin/monitoring-activity-in-your-enterprise/reviewing-audit-logs-for-your-enterprise/about-the-audit-log-for-your-enterprise), [GH streaming](https://docs.github.com/en/enterprise-cloud@latest/admin/monitoring-activity-in-your-enterprise/reviewing-audit-logs-for-your-enterprise/streaming-the-audit-log-for-your-enterprise), [GH IP disclosure](https://docs.github.com/en/enterprise-cloud@latest/admin/monitoring-activity-in-your-enterprise/reviewing-audit-logs-for-your-enterprise/displaying-ip-addresses-in-the-audit-log-for-your-enterprise), [GH token events](https://docs.github.com/en/enterprise-cloud@latest/organizations/keeping-your-organization-secure/managing-security-settings-for-your-organization/identifying-audit-log-events-performed-by-an-access-token), [GH device verification](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/verifying-new-devices-when-signing-in), [GH revocation](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/token-expiration-and-revocation), [revocation API](https://github.blog/changelog/2026-03-26-credential-revocation-api-now-supports-github-oauth-and-github-app-credentials/), [delegated bypass](https://docs.github.com/en/code-security/concepts/secret-security/delegated-bypass), [GitLab abuse limit](https://docs.gitlab.com/administration/reporting/git_abuse_rate_limit/), [GitLab group limit](https://docs.gitlab.com/user/group/reporting/git_abuse_rate_limit/), [GitLab git events](https://docs.gitlab.com/security/security_telemetry/), [Bitbucket rate limiting](https://confluence.atlassian.com/bitbucketserver/improving-instance-stability-with-rate-limiting-976171954.html), [Guard Detect](https://support.atlassian.com/security-and-access-policies/docs/what-events-are-detected), [Forgejo moderation](https://forgejo.org/docs/latest/admin/advanced/moderation/).

## 4. Incidents, and the forge signal that would have caught them

| Incident | What happened | Signal a forge could see |
|---|---|---|
| [Heroku/Travis OAuth tokens](https://blog.github.com/news-insights/company-news/security-alert-stolen-oauth-user-tokens/) (2022) | Stolen integration tokens listed victims' orgs and repos, then cloned | An integration token calling enumeration endpoints across many users; new ASN; clone volume from a metadata-only integration |
| [CircleCI](https://circleci.com/blog/jan-4-2023-incident-report) (2023) | Malware stole a 2FA-backed session cookie | Session used from a new IP or device; no session binding |
| [Codecov](https://about.codecov.io/security-update/) (2021) | Altered uploader sent CI env vars out | CI egress to a new host; artefact hash mismatch |
| [tj-actions/changed-files](https://stepsecurity.io/blog/harden-runner-detection-tj-actions-changed-files-action-is-compromised) (2025) | Tags repointed to a malicious commit that dumped runner memory | Release tags force-moved to a commit off protected branches; many tags rewritten at once; secret-shaped strings in logs |
| [Snowflake / UNC5537](https://cloud.google.com/blog/topics/threat-intelligence/unc5537-snowflake-data-theft-extortion) (2024) | Infostealer passwords, no MFA, from VPN and VPS ASNs; enumerate then bulk export | VPN/VPS ASN; new client user agent; list-then-mass-clone sequence |
| [Okta support](https://sec.okta.com/articles/2023/11/unauthorized-access-oktas-support-case-management-system-root-cause/) (2023) | Session tokens from HAR files replayed | Admin session from a new IP |
| [Lapsus$](https://www.microsoft.com/en-us/security/blog/2022/03/22/dev-0537-criminal-actor-targeting-organizations-for-data-exfiltration-and-destruction/) / [Uber](https://www.uber.com/newsroom/security-update/) (2022) | MFA push spam, session replay, repo secret hunting | New credential (key, token) within hours of a risky sign-in; clone fan-out |
| [Internet Archive](https://www.bleepingcomputer.com/news/security/internet-archive-breached-again-through-exposed-access-tokens/) (2024) | A GitLab token sat in a config file for two years | Long-lived, never-rotated token used from outside its history |
| [GhostAction](https://blog.gitguardian.com/ghostaction-campaign-3-325-secrets-stolen/) (2025) | Compromised accounts pushed workflows that posted secrets out; 817 repos | Workflow written by a principal who never touched workflows; the same workflow across many repos |
| [Shai-Hulud](https://www.wiz.io/blog/shai-hulud-npm-supply-chain-attack) (2025) | Stolen tokens created repos, pushed workflows, migrated private repos and made them public | Repo created then made public within minutes; bulk visibility flips; bulk transfers out of an org |
| [Nx s1ngularity](https://snyk.io/blog/weaponizing-ai-coding-agents-for-malware-in-the-nx-malicious-package) (2025) | Malware ran local AI coding CLIs with permission checks off to hunt secrets, exfiltrated to new repos, then flipped private repos public | Same as Shai-Hulud: a workstation PAT creating repos it never created before |

**The pattern:** almost every case is a **stolen credential used differently**, followed by **reads at volume** or **changes to what is public**. None needed machine learning: a baseline of where a credential is used from, plus a handful of counting rules, would have flagged each one.

## 5. How behaviour analytics is done

- **Baselines per principal.** Entra's "unfamiliar sign-in properties" learns IP, ASN, location, device and browser per user, with at least 5 days of learning for a new user, and goes back to learning after long inactivity. It weights non-interactive (token) use higher because of replay. ([Entra risks](https://learn.microsoft.com/en-us/entra/id-protection/concept-identity-protection-risks))
- **Detections split into real-time and offline.** Real-time ones run at sign-in or request time and can block; offline ones (impossible travel, mass access, anomalous admin activity) raise the principal's risk, which the next request enforces.
- **Risk is coarse.** Entra and Okta both use low, medium or high, separately for a sign-in and for the user. Okta keeps a 7-day window of detections ([Okta ITP](https://help.okta.com/oie/en-us/content/topics/itp/overview.htm)). No vendor publishes a decay formula **[unverified]**. Risk clears by remediation (MFA, reauthentication) or by an admin dismissing or confirming it.
- **Responses:** block; require MFA or reauthentication; revoke sessions; quarantine; suspend (Google suspends automatically on suspicious activity: [alert types](https://developers.google.com/admin-sdk/alertcenter/reference/alert-types)). Block beats remediation.
- **False positives** are handled with notify-only modes first (GitLab's documented tuning step), per-user exclusions, and dismissal that feeds back into the baseline.
- **Peer-group baselining** shows up in UEBA marketing but not in the vendor docs read here **[unverified]**.
- **Session binding:** Chrome's Device Bound Session Credentials went GA on Windows in Chrome 146 (April 2026; [announcement](https://developer.chrome.com/blog/dbsc-windows-announcement)). A site adds a registration and a refresh endpoint. For API tokens, DPoP ([RFC 9449](https://www.rfc-editor.org/rfc/rfc9449)) or mTLS-bound tokens (RFC 8705).
- **Shared Signals.** OpenID SSF 1.0, CAEP 1.0 and RISC 1.0 became final in September 2025 ([press release](https://openid.net/press-release-openid-foundation-finalizes-global-standards-for-real-time-identity-security/)). A forge can **receive** (the IdP says session revoked or credential compromised: kill sessions and tokens) and **transmit** (the forge saw mass cloning: the IdP raises user risk). Okta already receives SSF.

## 6. Standards, schemas and privacy

- **Controls this answers:** NIST 800-53 SI-4 (monitoring; enhancements 2, 12, 13, 16, 18, 19, 20) and AU-6 ([SI-4](https://csf.tools/reference/nist-sp-800-53/r5/si/si-4/)); SOC 2 CC7.2; ISO 27001:2022 A.8.15 and A.8.16 (monitoring against a baseline, new in 2022); **DORA Article 10** (promptly detect anomalous activity, defined alert thresholds, automatic alerts, regular testing; [text](https://www.springlex.eu/en/packages/dora/dora-regulation/article-10/)). Our EU financial customers have to show these.
- **Schemas:** OCSF 1.10 fits: Authentication 3002, API Activity 6003, Detection Finding 2004, Remediation Activity 7001. Account Change 3001 is deprecated; use User Management 3007 ([OCSF](https://schema.ocsf.io/categories)).
- **Detections as data:** Sigma rules, with the correlation spec 2.1 (`event_count`, `value_count`, `temporal`, `temporal_ordered`, grouped and windowed: [spec](https://github.com/SigmaHQ/sigma-specification/blob/main/specification/sigma-correlation-rules-specification.md)). "Distinct repos per principal per hour > N" is a one-line `value_count`. A customer's SOC already writes Sigma.
- **Privacy is a design constraint, not a footnote:**
  - WP29 Opinion 2/2017: a proportionality test before monitoring employees, transparency, and consent is almost never the lawful basis.
  - **Germany, BetrVG §87(1) Nr. 6:** the works council co-determines any system *objectively capable* of monitoring conduct or performance, whatever its purpose ([BAG 2024](https://www.bundesarbeitsgericht.de/wp-content/uploads/2024/11/1-ABR-16-23.pdf)). A forge that baselines per user is such a system. Without an agreement the council can get an injunction. That decides a sale in Germany.
  - So: security purpose only, no productivity views, documented retention, IPs shown only to roles that need them (GitHub keeps IP disclosure opt-in), and pseudonymous ids in baselines, which fits the existing plan for erasure (siem-export.md).

## 7. Agents

- **OWASP Top 10 for Agentic Applications 2026** ([OWASP](https://genai.owasp.org/resource/owasp-top-10-for-agentic-applications-for-2026/)): goal hijack, tool misuse, identity and privilege abuse first; "least agency".
- **MCP security best practices** ([draft](https://modelcontextprotocol.io/specification/draft/basic/security_best_practices)): no token passthrough; log every scope elevation, requested against granted. **Note:** mcpgw forwards the caller's Authorization header, which the draft forbids for servers that aren't the token's audience. Hagane is the audience, so it's defensible, but say so in the design.
- **Real exfiltration through agents:** the [GitHub MCP toxic agent flow](https://invariantlabs.ai/blog/mcp-github-vulnerability) (a public issue makes the agent read private repos and leak them into a public PR), [CamoLeak](https://legitsecurity.com/blog/camoleak-critical-github-copilot-vulnerability-leaks-private-source-code), and Nx s1ngularity. Willison's [lethal trifecta](https://simonwillison.net/2025/Jun/16/the-lethal-trifecta/): private data, untrusted content and a way out; remove one leg.
- **Hagane's advantage:** it mediates every agent call and knows the run. It can see, in one run: read untrusted public content → read private repo → write to a public place, and refuse the last step in-line. No incumbent can do that from inside the forge. GitHub only streams Copilot session events.

## 8. Shape this points to (for the design, not decided)

Three layers, each built on what exists:

1. **Signals.** A `security_events` path separate from `audit_log`:
   - Refusals of every kind (401, 403, IP, SSO, ruleset, secret scan, rate limit), sign-ins, credential use (with IP, ASN, user agent), git reads from gitdb's router, LFS and registry downloads, archive downloads.
   - High volume, so not chained row by row: batch-anchored into the chain (as enterprise.md #8 planned for git reads), short hot retention in partitioned Postgres, long retention through the Iceberg export (siem-export.md `git_access`).
   - Refusals that matter for audit (a rejected push, an IP refusal) also go to `audit_log`, rate-limited per principal as `rate_limit.exceeded` is.
2. **Detectors.**
   - **In-line** at the existing chokepoints (`authorize`, the gitdb AuthzProvider, `agentPolicy`): cheap checks against counters in Valkey (which `token-policy` brings) and a small per-credential baseline (known IPs, ASNs, user agents). Can refuse, throttle or ask for step-up.
   - **Async** over the signal stream: windowed counts and sequences, expressed as rules (built-in first, Sigma-compatible later). Raise findings and the principal's risk.
3. **Findings and responses.**
   - A `security_findings` table (OCSF Detection Finding shaped): principal, credential, rule, severity, evidence (signal ids), state (open, dismissed, confirmed), audited on every change.
   - Responses by policy, per enterprise and org with the usual enforced/default/delegated inheritance: notify, step-up, throttle, **freeze credential**, **freeze principal** (new; reversible, unlike SCIM deactivation), block the operation.
   - Notify-only by default; automatic freeze opt-in per rule, the GitLab model, with exclusions.
   - Findings go to the audit stream and, later, out as SSF/CAEP.

**Detections to ship first, by value for cost** (all counting rules, no ML):

| # | Detection | Caught | Response | Cost |
|---|---|---|---|---|
| 1 | Repo fan-out: distinct repos cloned, fetched or archived per principal and per credential in a window, deploy keys included | Heroku/Travis, Lapsus$, Snowflake-style | Notify → freeze | Needs clone signals (roadmap #13) |
| 2 | Visibility to public, create-then-publicise, transfers out of an org, in bulk | Shai-Hulud, s1ngularity | Step-up in-line; policy can block | Very cheap; events exist |
| 3 | Workflow file written by a first-time principal; same workflow across many repos | GhostAction, Shai-Hulud | Hold or flag | Cheap; pushes are in the outbox |
| 4 | Release tag moved to a commit off protected branches; many tags moved at once | tj-actions | Flag; rulesets already block if configured | Cheap |
| 5 | Credential used from an ASN or IP outside its history; dormant credential wakes up | Internet Archive, Heroku, CircleCI, Okta | Flag; step-up for sessions | Needs an ASN database |
| 6 | New credential (key, token, signing key) soon after a risky sign-in or a run of failures | Lapsus$, Uber | Flag | Cheap once refusals are recorded |
| 7 | Refusal bursts: 401/403/404 per credential or IP | Stuffing, token probing, enumeration | Throttle → freeze | Cheap once refusals are recorded |
| 8 | Agent run crosses trust boundaries: untrusted public read → private read → public write; fan-out past declared scope | Toxic agent flow, CamoLeak | Refuse in-line | Medium; Hagane's differentiator |
| 9 | SSF receiver: IdP session revoked or credential compromised | Any IdP-detected compromise | Revoke sessions and tokens | Medium |
| 10 | Impossible travel, new country | Mostly duplicates the IdP under SSO | Notify only | Needs GeoIP; last |

## 9. Questions to decide before the design

1. **Where do signals live?** Recommended: partitioned Postgres (days, hot retention 30–90 days) plus counters in Valkey plus the Iceberg export for long retention. The alternative, a column store (ClickHouse), is better at volume but one more thing to run self-hosted.
2. **Default posture:** notify-only with opt-in automatic freeze per rule (GitLab), or freeze on by default for the cheapest certain rules (bulk publicise, refusal bursts)?
3. **A new principal state, `frozen`:** reversible by an enterprise or org owner, separate from SCIM's deactivation, and pushed back to the IdP through SSF later. And do owners get to list and revoke other users' sessions and tokens (gap 6)?
4. **ASN and geo data.** Self-hosted and air-gapped installs need a bundled file the operator updates. Candidates: DB-IP Lite (CC BY 4.0), IPinfo Lite, MaxMind GeoLite2 (licence key, attribution). Or ASN only, no geo, which is enough for detections 5 and 6 and is less personal data.
5. **Privacy defaults:** IP addresses visible to enterprise owners only? Pseudonymous ids in baselines? A works-council mode that turns off per-user views and keeps only findings?
6. **Who sees findings:** enterprise owners, org owners for their org, and the principal themself ("we saw a sign-in from a new network")?
7. **Detection rules:** built-in Go rules only, or a Sigma subset customers can add? Recommended: built-in first, with the rule shape chosen so Sigma correlations map onto it.
8. **Agents:** refuse trust-boundary crossings in-line by default, or flag only?
9. **Order against roadmap #13 (clone auditing) and #5 (token policy):** the signal path is the same work as clone auditing. Recommended: design them together, so that #13 becomes this design's first slice.

## 10. Decided (2026-12-24)

1. **Signals:** partitioned Postgres plus counters in Valkey plus the Iceberg export, as recommended. The signal tables may move to a database of their own on the same Postgres instance (as Codeboard's graph has); the design decides.
2. **Posture is configurable per rule, and freeze is the default.**
3. **`frozen` is a new reversible principal state,** and owners can list and revoke other members' sessions and tokens.
4. **ASN by default; full geolocation is opt-in.**
5. **People see their own data,** on a page of its own in settings, made to look good: where they've signed in from, which credentials were used where, findings about them. **Org owners see the data of their org's users and agents.**
6. **Findings are seen by membership:** you see your own; an org owner sees findings about the org's members and agents; an enterprise owner sees all of them. The design confirms this.
7. **Rules are built-in and custom.** Custom rules can be managed through MCP as well as the API.
8. **Agent trust-boundary crossings are refused in-line by default.**
9. **Designed together with clone auditing (roadmap #13),** which is the first slice.
