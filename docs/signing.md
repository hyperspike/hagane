# Verifying releases

Every release artifact is signed or attested by `.github/workflows/release.yaml`, the workflow
that built it:

| Artifact | cosign signature | SBOM and SLSA provenance | GitHub build attestation | GPG `.prov` |
|---|:---:|:---:|:---:|:---:|
| `ghcr.io/hyperspike/hagane`, `hagane-reviewer` and `hagane-postgres` | yes | yes (BuildKit) | | |
| `ghcr.io/hyperspike/charts/hagane` (OCI Helm chart) | yes | | yes | yes |
| Release files: `hagane-<version>.tgz` (the chart) | | | yes | yes |
| Release files: hags and hagsd tarballs, `.deb`, `.rpm` | | | | |

The hags and hagsd files are listed with their SHA-256 in the release's `SHA256SUMS`.

Images are signed by the digest of their multi-platform index, which their tags point at, so
verifying by tag works. The cosign signatures are keyless: made with the release workflow's
GitHub OIDC identity and logged in Rekor, so there is no public key to fetch.

Each image is also scanned with [Trivy](https://trivy.dev) on both platforms before the
release is published, and a release with a fixed HIGH or CRITICAL vulnerability stops there.
The report is the release's `trivy.txt`.

## Images

```sh
LATEST=$(curl -s https://api.github.com/repos/hyperspike/hagane/releases/latest | jq -cr .tag_name)

cosign verify ghcr.io/hyperspike/hagane:${LATEST#v} \
  --certificate-identity-regexp '^https://github.com/hyperspike/hagane/\.github/workflows/release\.yaml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The same works for `hagane-reviewer`, `hagane-postgres` and the chart,
`ghcr.io/hyperspike/charts/hagane:${LATEST#v}`. To pin one tag, use `--certificate-identity`
with the workflow's full ref instead:
`https://github.com/hyperspike/hagane/.github/workflows/release.yaml@refs/tags/$LATEST`.

Each image carries an SPDX SBOM and SLSA provenance for each platform:

```sh
docker buildx imagetools inspect ghcr.io/hyperspike/hagane:${LATEST#v} --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/hyperspike/hagane:${LATEST#v} --format '{{ json .Provenance }}'
```

Enforce signatures at admission too, with Kyverno's `verifyImages` or the Sigstore policy
controller, which also pins each pod to the digest that verified.

## Helm chart

The chart has a build attestation, on ghcr.io and for the release's `.tgz`:

```sh
gh attestation verify oci://ghcr.io/hyperspike/charts/hagane:${LATEST#v} -R hyperspike/hagane
gh release download $LATEST -R hyperspike/hagane -p "hagane-*.tgz"
gh attestation verify hagane-${LATEST#v}.tgz -R hyperspike/hagane
```

### Provenance

Each release's chart is also signed with the Hyperspike chart signing key, and its
[provenance file](https://helm.sh/docs/topics/provenance/) (`hagane-<version>.tgz.prov`) ships
everywhere the chart does:

- in the OCI chart on `ghcr.io/hyperspike/charts/hagane`, as an
  `application/vnd.cncf.helm.chart.provenance.v1.prov` layer;
- on the GitHub release, next to the `.tgz`, which is where the Helm repository at
  `https://hyperspike.github.io/hagane` points.

The public key is `KEYS` at the root of the repository, also served at
`https://hyperspike.github.io/hagane/KEYS`. It is the same key forge-operator and
valkey-operator sign their charts with. Helm reads a binary keyring, not an armored key, so
convert it first:

```sh
curl -fsSL https://hyperspike.github.io/hagane/KEYS | gpg --dearmor > hyperspike.gpg
gpg --show-keys hyperspike.gpg   # check the fingerprint against the one below
```

Then pass `--verify` when you pull or install:

```sh
# OCI
helm pull oci://ghcr.io/hyperspike/charts/hagane --version ${LATEST#v} \
  --verify --keyring hyperspike.gpg

# Helm repository
helm repo add hagane https://hyperspike.github.io/hagane
helm install hagane hagane/hagane --version ${LATEST#v} --namespace hagane --create-namespace \
  --verify --keyring hyperspike.gpg -f values.yaml
```

Helm refuses the chart if the signature or the chart's digest doesn't match.

Chart signing key fingerprint: `55BFF4B5AB35D4F36BE2AB6A5B950B7F0061721A`

### How the chart is signed

`release.yaml` packages the chart in a job that can only read the repository. It turns the
armored key in the `HELM_SIGNING_KEY` secret into a binary keyring in a temporary directory,
runs `make helm-package` with `HELM_SIGN_KEY`, `HELM_KEYRING` and `HELM_PASSPHRASE_FILE`,
checks the result with `make helm-verify` against `KEYS`, and removes the key. A second job,
which never sees the key, verifies the chart again, pushes it, signs it with cosign, attests
it, and attaches the `.tgz` and `.prov` to the release. Then `pages.yaml` rebuilds the Helm
repository's index from every release.

A release fails if the secrets are missing or the signature doesn't match `KEYS`, rather than
publish an unsigned chart.

The key's secret half and passphrase are the hyperspike organization secrets
`HELM_SIGNING_KEY` and `HELM_SIGNING_PASSPHRASE`, available to the repositories that sign
with it. Rotating it means a new `KEYS` in each of them; see forge-operator's
[signing guide](https://docs.hyperspike.io/forge-operator/signing/).
