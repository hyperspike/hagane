// Security advisories and private vulnerability reports
// (docs/design/security-advisories.md): their words, and the form's
// fields as the API takes them.
import type { components } from "@/api/schema";

type S = components["schemas"];
export type Advisory = S["SecurityAdvisory"];
export type AdvisoryComment = S["SecurityAdvisoryComment"];
export type Vulnerability = S["AdvisoryVulnerability"];
export type Ecosystem = S["AdvisoryEcosystem"];
export type Severity = S["AdvisorySeverity"];
export type AdvisoryState = S["AdvisoryState"];

export const STATES: Record<AdvisoryState, string> = { triage: "Reported", draft: "Draft", published: "Published", closed: "Closed" };
export const SEVERITIES: Record<Severity, string> = { critical: "Critical", high: "High", medium: "Moderate", low: "Low" };
export const ECOSYSTEMS: Record<Ecosystem, string> = {
  actions: "GitHub Actions",
  composer: "Composer",
  erlang: "Erlang (Hex)",
  go: "Go",
  maven: "Maven",
  npm: "npm",
  nuget: "NuGet",
  other: "Other",
  pip: "pip",
  pub: "Pub",
  rubygems: "RubyGems",
  rust: "Rust (crates.io)",
  swift: "Swift",
};

export const severityClass = (s?: Severity) => (s === "critical" || s === "high" ? "text-danger" : s === "medium" ? "text-attention" : "muted");

/** The form's fields, as text. */
export interface AdvisoryForm {
  summary: string;
  description: string;
  severity: Severity | "";
  vector: string;
  cwes: string;
  packages: { ecosystem: Ecosystem; name: string; range: string; patched: string }[];
}

export function formOf(a?: Advisory): AdvisoryForm {
  return {
    summary: a?.summary ?? "",
    description: a?.description ?? "",
    severity: a?.cvss ? "" : (a?.severity ?? ""),
    vector: a?.cvss?.vector_string ?? "",
    cwes: (a?.cwe_ids ?? []).join(", "),
    packages: (a?.vulnerabilities ?? []).map((v) => ({
      ecosystem: v.package.ecosystem,
      name: v.package.name,
      range: v.vulnerable_version_range ?? "",
      patched: v.patched_versions ?? "",
    })),
  };
}

/** CWE ids from what was typed: "79, CWE-22" is CWE-79 and CWE-22. */
export function cweIds(text: string): string[] {
  const out: string[] = [];
  for (const w of text.split(/[\s,]+/)) {
    if (!w) continue;
    const id = /^\d+$/.test(w) ? `CWE-${w}` : w.toUpperCase();
    if (!out.includes(id)) out.push(id);
  }
  return out;
}

/** The body for an update that sets every field: "" clears a severity or a vector. */
export function updateBody(f: AdvisoryForm) {
  const vulnerabilities: Vulnerability[] = f.packages
    .filter((p) => p.name.trim())
    .map((p) => ({
      package: { ecosystem: p.ecosystem, name: p.name.trim() },
      ...(p.range.trim() ? { vulnerable_version_range: p.range.trim() } : {}),
      ...(p.patched.trim() ? { patched_versions: p.patched.trim() } : {}),
    }));
  return {
    summary: f.summary.trim(),
    description: f.description,
    cvss_vector_string: f.vector.trim(),
    // The vector's own severity, when there is one.
    severity: f.vector.trim() ? ("" as const) : f.severity,
    cwe_ids: cweIds(f.cwes),
    vulnerabilities,
  };
}

/** The body for creating one: what is empty left out. */
export function createBody(f: AdvisoryForm) {
  const { severity, cvss_vector_string, ...rest } = updateBody(f);
  return { ...rest, ...(severity ? { severity } : {}), ...(cvss_vector_string ? { cvss_vector_string } : {}) };
}
