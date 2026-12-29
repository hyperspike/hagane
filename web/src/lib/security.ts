// Your security page (docs/design/security-signals.md §7.1): where your
// credentials were used from, which of them is somewhere nothing else of
// yours is, and your activity in a form a person can read.
import type { components } from "@/api/schema";
import type { IconName } from "@/icons.gen";

type Sighting = components["schemas"]["Sighting"];
type Signal = components["schemas"]["Signal"];
type SignalCount = components["schemas"]["SignalCount"];

/** A place your credentials were used from: a city with the geo database,
 * on one network provider (an ASN); without a city, the provider; without
 * an ASN database, one network. */
export interface Place {
  key: string;
  /** What to call it: the city and country, else the provider, else the
   * network. */
  name: string;
  /** Whose network it is, when the name is the city's: the provider, else
   * the ASN or the network. */
  provider: string;
  /** The provider's (or the network's) key, placeKey: what alone compares. */
  network: string;
  asn: number;
  city: string;
  tags: string[];
  networks: string[];
  credentials: string[];
  agents: string[];
  firstSeen: string;
  lastSeen: string;
  /** Hours seen in, all its sightings together. */
  seen: number;
  country: string;
}

export const placeKey = (s: Sighting) => (s.asn ? `AS${s.asn}` : s.network);

/** Whose network a sighting is from, in words. */
export const providerName = (s: Sighting) => s.asn_name || (s.asn ? `AS${s.asn}` : s.network);

let regionNames: Intl.DisplayNames | undefined;
/** A country's name for its ISO code (DE: Germany); the code if unknown. */
export function countryName(code: string): string {
  if (!code) return "";
  try {
    regionNames ??= new Intl.DisplayNames(["en"], { type: "region" });
    return regionNames.of(code.toUpperCase()) ?? code;
  } catch {
    return code;
  }
}

/** A sighting's place in a few words, for a list: the city, else the
 * provider. */
export const placeLabel = (s: Sighting) => s.city || providerName(s);

const earlier = (a: string, b: string) => (a < b ? a : b);
const later = (a: string, b: string) => (a > b ? a : b);
const add = (list: string[], v: string) => {
  if (v && !list.includes(v)) list.push(v);
};

/** The places in sightings, the most recently seen first: by city and
 * provider where the geo database names a city (a provider spans many
 * cities, and a city many providers), else by provider. */
export function places(sightings: readonly Sighting[]): Place[] {
  const by = new Map<string, Place>();
  for (const s of sightings) {
    const network = placeKey(s);
    const key = s.city ? `${network}|${s.country}|${s.city}` : network;
    let p = by.get(key);
    if (!p) {
      const country = countryName(s.country);
      p = {
        key,
        name: s.city ? (country ? `${s.city}, ${country}` : s.city) : providerName(s),
        provider: s.city ? providerName(s) : "",
        network,
        asn: s.asn,
        city: s.city,
        tags: [],
        networks: [],
        credentials: [],
        agents: [],
        firstSeen: s.first_seen,
        lastSeen: s.last_seen,
        seen: 0,
        country: s.country,
      };
      by.set(key, p);
    }
    for (const t of s.network_tags) add(p.tags, t);
    add(p.networks, s.network);
    add(p.credentials, s.credential_id);
    p.firstSeen = earlier(p.firstSeen, s.first_seen);
    p.lastSeen = later(p.lastSeen, s.last_seen);
    p.seen += s.seen;
    p.country ||= s.country;
  }
  return [...by.values()].sort((a, b) => (a.lastSeen < b.lastSeen ? 1 : a.lastSeen > b.lastSeen ? -1 : 0));
}

/** Each credential's places in sightings, as placeLabel names them. */
export function placesByCredential(sightings: readonly Sighting[]): Map<string, string[]> {
  const by = new Map<string, string[]>();
  for (const s of sightings) {
    const list = by.get(s.credential_id) ?? [];
    add(list, placeLabel(s));
    by.set(s.credential_id, list);
  }
  return by;
}

/** A place's second line: the provider (when the name is the city's), and
 * its network, or how many; the country when the name doesn't say it. */
export function placeDetail(p: Place): string {
  const nets = p.networks.length === 1 ? p.networks[0] : `${p.networks.length} networks`;
  const parts = [p.provider, nets].filter((x, i, all) => x && x !== p.name && all.indexOf(x) === i);
  if (!p.city && p.country) parts.push(countryName(p.country));
  return parts.join(" · ");
}

/** The credentials used from a place none of your other credentials were:
 * each with those places. A token used only from CI's provider is one; so is
 * a token a thief uses from theirs. */
export function alone(sightings: readonly Sighting[]): Map<string, string[]> {
  const users = new Map<string, Set<string>>();
  for (const s of sightings) {
    const k = placeKey(s);
    if (!users.has(k)) users.set(k, new Set());
    users.get(k)!.add(s.credential_id);
  }
  const out = new Map<string, string[]>();
  // With one credential there is nothing to compare it with.
  const credentials = new Set(sightings.map((s) => s.credential_id));
  if (credentials.size < 2) return out;
  for (const [k, cs] of users) {
    if (cs.size !== 1) continue;
    for (const c of cs) out.set(c, [...(out.get(c) ?? []), k]);
  }
  return out;
}

/** An SVG path for a sparkline of values, width by height, with a baseline
 * at the bottom. Nothing used draws a flat line. */
export function sparkPath(values: readonly number[], width: number, height: number): string {
  if (values.length === 0) return "";
  const max = Math.max(1, ...values);
  const step = values.length > 1 ? width / (values.length - 1) : 0;
  const y = (v: number) => +(height - 1 - (v / max) * (height - 2)).toFixed(2);
  return values.map((v, i) => `${i === 0 ? "M" : "L"}${+(i * step).toFixed(2)} ${y(v)}`).join(" ");
}

/** How many signals of class (and outcome, if given) counts have. */
export function countOf(counts: readonly SignalCount[], cls: string | readonly string[], outcome?: string): number {
  const classes = typeof cls === "string" ? [cls] : cls;
  return counts.filter((c) => classes.includes(c.class) && (!outcome || c.outcome === outcome)).reduce((n, c) => n + c.count, 0);
}

/** One line of the activity: a signal, or a run of like ones (a CI job
 * fetching on your token every few minutes). */
export interface Activity {
  key: string;
  first: Signal;
  count: number;
  /** The run's oldest signal's time; the first's is its newest. */
  since: string;
}

const alike = (a: Signal, b: Signal) =>
  a.class === b.class &&
  a.outcome === b.outcome &&
  a.repo === b.repo &&
  a.actor === b.actor &&
  (a.credential_id ?? "") === (b.credential_id ?? "") &&
  a.user_agent === b.user_agent &&
  String(a.detail.kind ?? "") === String(b.detail.kind ?? "") &&
  String(a.detail.code ?? "") === String(b.detail.code ?? "");

/** signals, newest first, with each run of like ones in a row as one. */
export function activity(signals: readonly Signal[]): Activity[] {
  const out: Activity[] = [];
  for (const g of signals) {
    const last = out[out.length - 1];
    if (last && alike(last.first, g)) {
      last.count++;
      last.since = g.at;
      continue;
    }
    out.push({ key: String(g.id), first: g, count: 1, since: g.at });
  }
  return out;
}

const gitKinds: Record<string, string> = {
  clone: "Cloned",
  fetch: "Fetched",
  push: "Pushed to",
  "ls-refs": "Listed the refs of",
  advertise: "Listed the refs of",
};

const refusals: Record<string, string> = {
  unauthenticated: "a token that didn't sign in",
  forbidden: "not allowed",
  insufficient_scope: "the token's scopes don't cover it",
  sso_required: "single sign-on needed",
  ip_not_allowed: "outside the IP allowlist",
  token_policy: "the token policy",
  agent_denied: "not for agents",
  not_found: "not found",
  rate_limited: "rate limited",
  frozen: "frozen",
  leaked_token: "a live token in a pushed file",
};

const credentialUses: Record<string, string> = {
  session: "Signed in",
  ssh_key: "Used an SSH key",
};

const grantRefusals: Record<string, string> = {
  unbound: "not bound to anyone here",
  pending: "waiting for an owner's approval",
  rejected: "rejected by an owner",
  binding: "its agent or bot can't act now",
  replay: "the grant was used already",
  signature: "the signature didn't verify",
  time: "expired, or too long-lived",
  scope: "a scope it may not have",
  policy: "the token policy",
};

/** What a signal says, in a few words. */
export function describeSignal(g: Signal): string {
  const repo = g.repo || (typeof g.detail.path === "string" ? g.detail.path : "") || "a repository";
  const kind = String(g.detail.kind ?? "");
  switch (g.class) {
    case "git.access":
      return `${gitKinds[kind] ?? "Read"} ${repo}`;
    case "git.refused": {
      const why = String(g.detail.reason ?? "");
      // A refused push's path is the file it refused (a leaked token), not the repo.
      return `${kind === "push" ? `Refused a push to ${g.repo || "a repository"}` : `Refused git access to ${repo}`}${why ? `: ${refusals[why] ?? why.replaceAll("_", " ")}` : ""}`;
    }
    case "lfs.download":
      return `Downloaded LFS files from ${repo}`;
    case "registry.pull":
      return `Pulled ${String(g.detail.image ?? "an image")}`;
    case "archive.download":
      return kind === "release_asset" ? `Downloaded a release file from ${repo}` : `Downloaded an archive of ${repo}`;
    case "api.refused": {
      const code = String(g.detail.code ?? "");
      return `Refused: ${refusals[code] ?? (code.replaceAll("_", " ") || "the request")}`;
    }
    case "credential.use": {
      const what = credentialUses[String(g.detail.credential_kind ?? "")] ?? "Used a token";
      const where = String(g.detail.asn_name ?? "") || String(g.detail.network ?? "");
      return where ? `${what} from ${where}` : what;
    }
    case "repo.created":
      return `Created ${repo}`;
    case "repo.exposed":
      return `Made ${repo} public`;
    case "credential.created":
      return "Made a credential";
    case "auth.break_glass":
      return `Signed in with the break-glass local account ${String(g.detail.login ?? "")}`.trimEnd();
    case "workflow.changed": {
      const file = String(g.detail.path ?? "") || "a workflow";
      return `${g.detail.status === "added" ? "Added" : "Changed"} ${file} in ${g.repo || String(g.detail.repo ?? "") || "a repository"}`;
    }
    case "tag.moved": {
      const tag = String(g.detail.tag ?? "") || String(g.detail.ref ?? "").replace(/^refs\/tags\//, "") || "a tag";
      return `Moved tag ${tag} in ${g.repo || String(g.detail.repo ?? "") || "a repository"}`;
    }
    case "auth.grant": {
      // An outside agent's token request (wag.md §4).
      const agent = String(g.detail.agent_id ?? "") || "an outside agent";
      const ws = String(g.detail.workspace ?? "");
      const from = ws ? ` of workspace ${ws}` : "";
      if (g.outcome === "allowed") return `Granted a token to ${agent}${from}`;
      const why = String(g.detail.reason ?? "");
      return `Refused a token to ${agent}${from}${why ? `: ${grantRefusals[why] ?? why.replaceAll("_", " ")}` : ""}`;
    }
  }
  return g.class;
}

/** The icon for a signal's class. */
export function signalIcon(g: Signal): IconName {
  if (g.outcome === "refused") return "stop";
  if (g.class === "credential.use") return "globe";
  if (g.class === "auth.grant") return "cpu";
  if (g.class === "auth.break_glass") return "key";
  if (g.class.startsWith("git.") || g.class === "workflow.changed" || g.class === "tag.moved") return "git-branch";
  if (g.class === "credential.created") return "key";
  if (g.class.startsWith("repo.")) return "repo";
  return "download";
}

export interface City {
  key: string;
  name: string;
  country: string;
  lat: number;
  lon: number;
  /** Hours seen in, all its sightings together. */
  seen: number;
  credentials: string[];
  lastSeen: string;
}

/** sightings with a location, by city, newest first: the map's points. */
export function cities(sightings: readonly Sighting[]): City[] {
  const by = new Map<string, City>();
  for (const s of sightings) {
    if (!s.location) continue;
    const key = `${s.city}|${s.location.lat}|${s.location.lon}`;
    let c = by.get(key);
    if (!c) {
      c = { key, name: s.city || `${s.location.lat}, ${s.location.lon}`, country: s.country, lat: s.location.lat, lon: s.location.lon, seen: 0, credentials: [], lastSeen: s.last_seen };
      by.set(key, c);
    }
    c.seen += s.seen;
    if (!c.credentials.includes(s.credential_id)) c.credentials.push(s.credential_id);
    if (s.last_seen > c.lastSeen) c.lastSeen = s.last_seen;
  }
  return [...by.values()].sort((a, b) => (a.lastSeen < b.lastSeen ? 1 : a.lastSeen > b.lastSeen ? -1 : 0));
}

/** A city's point on the map: x is longitude + 180, y is 90 - latitude. */
export const mapPoint = (c: { lat: number; lon: number }) => ({ x: c.lon + 180, y: 90 - c.lat });

/** A finding's evidence summary as lines to read. A first_seen finding's
 * baseline is its value, said once; a list with a <key>_total (a burst's
 * tags) says how many more there were rather than the total on a line of
 * its own; refs that are all tags are tags, named without refs/tags/. */
export function evidenceLines(summary: Record<string, unknown>): string[] {
  const out: string[] = [];
  for (const [k, v] of Object.entries(summary)) {
    if (k === "withheld" || (k === "baseline" && v === summary.value)) continue;
    if (k.endsWith("_total") && Array.isArray(summary[k.slice(0, -"_total".length)])) continue;
    let text: string;
    let label = k.replaceAll("_", " ");
    if (Array.isArray(v)) {
      if (k === "refs" && v.length && v.every((x) => String(x).startsWith("refs/tags/"))) label = "tags";
      const items = v.map((x) => String(x).replace(/^refs\/tags\//, ""));
      const total = summary[`${k}_total`];
      const more = typeof total === "number" && total > items.length ? total - items.length : 0;
      text = items.join(", ") + (more ? ` and ${more} more` : "");
    } else {
      text = typeof v === "object" && v !== null ? JSON.stringify(v) : String(v);
    }
    out.push(`${label}: ${text}`);
  }
  return out;
}
