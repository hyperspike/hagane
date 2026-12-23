# Actions: OIDC federation into AWS, GCP and Azure

A job can trade a short-lived token from Hagane for cloud credentials, with
no long-lived secret stored in Hagane. This page is how to set up each
cloud's side (S4 A6; the design is in [S4: Actions §5.3](../design/s4-actions.md)).

## What Hagane issues

- **The issuer** is `https://<hagane>/api/actions`. Its discovery document
  is at `…/api/actions/.well-known/openid-configuration` and its keys at
  `…/api/actions/.well-known/jwks.json`. The cloud fetches both, so the
  URL must be reachable from the cloud over HTTPS, with a publicly
  trusted certificate.
- **Signatures are RS256**, from an RSA-2048 key of the Actions issuer's own
  (an OpenBao Transit `rsa-2048` key, `HAGANE_BAO_ACTIONS_KEY`, default
  `hagane-actions-oidc`). Each JWKS key has `use: sig` and `alg: RS256`.
  `hagane rotate-signing-key actions` rotates it; the key before stays
  published.
- **Who gets one:** a job whose `permissions:` grant `id-token: write` (or
  `write-all`), in a run that is trusted (a push, or a pull request within
  the repo) or `pull_request_target`. A fork's pull request never gets
  one. A bot's or agent's run gets one only when the org's Actions policy
  file (`.hagane/actions-policy.yml` in its policy repo; see
  `getOrgActionsPolicy`) sets `agent_oidc` for its repo and ref, and then
  its subject has
  `agent:` in it (`repo:acme/widgets:agent:ref:refs/heads/agent/x`), so a
  trust policy written for CI doesn't accept it: name agent subjects in a
  policy of their own. Each token issued is in the audit log
  (`actions.oidc.issued`, with its audience and subject).
- **Tokens last 10 minutes.** The audience is what the job asks for
  (`core.getIDToken(audience)`; the cloud actions below ask for the right
  one), or Hagane's URL by default.
- **The claims are GitHub's**, so policies written for GitHub's tokens
  carry over:

  | Claim | Example |
  |---|---|
  | `sub` | `repo:acme/widgets:ref:refs/heads/main`, or `repo:acme/widgets:pull_request`; a deployment's `repo:acme/widgets:environment:production`; an agent run's has `agent:` after the repo |
  | `repository`, `repository_owner` | `acme/widgets`, `acme` |
  | `repository_id`, `repository_owner_id` | UUIDs, stable across renames |
  | `repository_visibility` | `private`, `internal` or `public` |
  | `ref`, `ref_type`, `sha` | `refs/heads/main`, `branch`, the commit |
  | `workflow`, `workflow_ref`, `workflow_sha` | `Deploy`, `acme/widgets/.github/workflows/deploy.yml@refs/heads/main` |
  | `job_workflow_ref`, `job_workflow_sha` | as `workflow_ref` and `workflow_sha` |
  | `run_id`, `run_number`, `run_attempt` | strings |
  | `actor`, `actor_id`, `event_name` | `alice`, a UUID, `push` |
  | `runner_environment` | `self-hosted` |
  | `environment` | `production`, only for a job deploying to it |

  A job with `environment:` gets the environment's subject only once its
  deployment is approved, and it can't run before then, so a trust policy
  naming `repo:acme/widgets:environment:production` takes only deployments
  that the environment's reviewers approved, from the refs it allows.

The workflow side is as on GitHub:

```yaml
permissions:
  id-token: write
  contents: read
```

Below, `hagane.example.com` is your Hagane and `acme/widgets` the repo.

## AWS

Add an IAM OIDC identity provider with the provider URL
`https://hagane.example.com/api/actions` and the audience
`sts.amazonaws.com`, then a role with this trust policy:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Principal": {"Federated": "arn:aws:iam::123456789012:oidc-provider/hagane.example.com/api/actions"},
    "Action": "sts:AssumeRoleWithWebIdentity",
    "Condition": {
      "StringEquals": {
        "hagane.example.com/api/actions:aud": "sts.amazonaws.com",
        "hagane.example.com/api/actions:sub": "repo:acme/widgets:ref:refs/heads/main"
      }
    }
  }]
}
```

In the workflow, `aws-actions/configure-aws-credentials` with `role-to-assume`
asks for that audience.

## GCP

Make a workload identity pool and an OIDC provider in it:

```sh
gcloud iam workload-identity-pools providers create-oidc hagane \
  --location=global --workload-identity-pool=POOL \
  --issuer-uri=https://hagane.example.com/api/actions \
  --attribute-mapping=google.subject=assertion.sub,attribute.repository=assertion.repository,attribute.repository_owner=assertion.repository_owner \
  --attribute-condition="assertion.repository_owner == 'acme'"
```

Then let the repo's identities use a service account (or grant them roles
directly):

```sh
gcloud iam service-accounts add-iam-policy-binding SA@PROJECT.iam.gserviceaccount.com \
  --role=roles/iam.workloadIdentityUser \
  --member="principalSet://iam.googleapis.com/projects/NUMBER/locations/global/workloadIdentityPools/POOL/attribute.repository/acme/widgets"
```

`google-github-actions/auth` with `workload_identity_provider` asks for the
provider's own audience, the default the provider accepts.

## Azure (Microsoft Entra)

Add a federated identity credential to an app registration (or a
user-assigned managed identity). Entra matches the subject exactly:

```sh
az ad app federated-credential create --id APP_ID --parameters '{
  "name": "hagane-widgets-main",
  "issuer": "https://hagane.example.com/api/actions",
  "subject": "repo:acme/widgets:ref:refs/heads/main",
  "audiences": ["api://AzureADTokenExchange"]
}'
```

`azure/login` with `client-id`, `tenant-id` and `subscription-id` asks for
`api://AzureADTokenExchange`.

## Checked so far

The tests verify tokens as a cloud does: through the issuer's discovery
document and JWKS, RS256, with the audience and subject above. Both
forgejo-runner and gitea-runner hand a job's steps what `core.getIDToken`
needs (`ACTIONS_ID_TOKEN_REQUEST_URL` and `…_TOKEN`). A real federation
into each of the three clouds still has to be done by hand, once, against
a Hagane reachable from the internet. Until then, treat these snippets as
unverified against the live clouds.
