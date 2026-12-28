// Signed attestations (docs/design/attestations.md): how the version page
// names them, and the command that checks one away from Hagane.

const predicates: Record<string, string> = {
  "https://slsa.dev/provenance/v1": "SLSA provenance",
  "https://spdx.dev/Document": "SPDX SBOM",
  "https://cyclonedx.org/bom": "CycloneDX SBOM",
  "https://openvex.dev/ns/v0.2.0": "OpenVEX",
};

/** predicateLabel is a predicate type's name, or the type itself. */
export function predicateLabel(type: string): string {
  return predicates[type] ?? type;
}

/** cosignType is what cosign's --type takes for a predicate type. */
export function cosignType(type: string): string {
  return type === "https://slsa.dev/provenance/v1" ? "slsaprovenance1" : type;
}

/**
 * cosignCommand checks an attestation of image@digest with the key at
 * keyURL. There's no transparency log or timestamp authority (§7).
 */
export function cosignCommand(image: string, digest: string, type: string, keyURL: string): string {
  return `cosign verify-attestation --key ${keyURL} --type ${cosignType(type)} --rekor-threshold=0 --timestamp-threshold=0 ${image}@${digest}`;
}

/** keyURL is where a key is published, from the signing key's URL. */
export function keyURL(signingURL: string, keyID: string, signs: boolean): string {
  return signs ? signingURL : signingURL.replace(/attestation\.pub$/, `attestation-keys/${keyID}.pub`);
}
