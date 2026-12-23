// Packages: how they're named and what they are, without the API.

/** The start of a digest, enough to know it by. */
export const shortDigest = (digest: string): string => digest.replace(/^sha256:/, "").slice(0, 12);

const KINDS: [RegExp, string][] = [
  [/^application\/vnd\.cncf\.helm\./, "Helm chart"],
  [/sigstore|cosign|signature/, "Signature"],
  [/spdx|cyclonedx|sbom/, "SBOM"],
  [/in-toto|attestation/, "Attestation"],
  [/^application\/vnd\.(oci\.image|docker\.container\.image)/, "Image"],
];

/** What a version is, from the types it gives; its own artifact type when that says nothing we know. */
export function kindOf(v: { artifact_type: string; media_type: string }): string {
  if (!v.artifact_type) return /index|manifest\.list/.test(v.media_type) ? "Image" : "Artifact";
  return KINDS.find(([re]) => re.test(v.artifact_type))?.[1] ?? v.artifact_type;
}

const SEMVER = /^v?\d+\.\d+\.\d+([-_+][0-9A-Za-z._+-]*)?$/;

/** The command that fetches a version. */
export function pullCommand(name: string, v: { artifact_type: string; media_type: string; digest: string; tags: readonly string[] }): string {
  const kind = kindOf(v);
  if (kind === "Helm chart") {
    // --version takes a chart's version, whose + a tag spells _.
    const version = v.tags.find((t) => SEMVER.test(t))?.replace("_", "+");
    return `helm pull oci://${name}${version ? ` --version ${version}` : `@${v.digest}`}`;
  }
  const ref = v.tags[0] ? `${name}:${v.tags[0]}` : `${name}@${v.digest}`;
  return kind === "Image" ? `docker pull ${ref}` : `oras pull ${ref}`;
}

/** Why tag can't be a tag's name, or "". */
export function checkPackageTag(tag: string): string {
  if (!tag) return "Name the tag.";
  if (tag.length > 128) return "A tag is at most 128 characters.";
  return /^[A-Za-z0-9_][A-Za-z0-9._-]*$/.test(tag) ? "" : "A tag has letters, digits, and . _ - after the first.";
}

/** Patterns from a text field: one a line, or between commas. */
export const patternsIn = (text: string): string[] => [...new Set(text.split(/[\s,]+/).filter(Boolean))];
