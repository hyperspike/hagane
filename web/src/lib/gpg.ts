// What the keys page says about an OpenPGP key: its fingerprint as gpg
// prints it, which of its emails a commit can verify by, and why a key
// that doesn't verify doesn't.
import type { SigningKey } from "@/api/types";

/** A fingerprint in gpg's groups of four ("ABCD 1234 …"). */
export function groupFingerprint(fp: string): string {
  return fp.replace(/(.{4})(?=.)/g, "$1 ");
}

/** What a key's file says it is, from its first line. */
export function keyKind(text: string): "gpg" | "gpg-private" | "ssh" | "ssh-private" | "" {
  const t = text.trim();
  if (t.startsWith("-----BEGIN PGP PRIVATE KEY BLOCK-----")) return "gpg-private";
  if (t.startsWith("-----BEGIN PGP")) return "gpg";
  if (t.includes("PRIVATE KEY-----")) return "ssh-private";
  if (/^(ssh-|ecdsa-|sk-)/.test(t)) return "ssh";
  return "";
}

/** The key's emails, each with whether a commit can verify by it. */
export function keyEmails(k: SigningKey, mine: readonly string[]): { email: string; yours: boolean }[] {
  const set = new Set(mine.map((e) => e.toLowerCase()));
  return k.emails.map((email) => ({ email, yours: set.has(email.toLowerCase()) }));
}

/** The state's tag, or "" for a key that verifies. */
export const stateTag: Record<SigningKey["state"], string> = {
  valid: "",
  expired: "Expired",
  revoked: "Revoked",
  cannot_sign: "Can't sign",
};

/** Why a key that doesn't verify doesn't, and what to do about it. */
export function stateHelp(k: SigningKey): string {
  switch (k.state) {
    case "expired":
      return `This key has expired, so the commits it signed show as Unverified. Extend it (gpg --quick-set-expire ${k.fingerprint} 1y, and the same for its signing subkey), then delete it here and add it again: those commits verify again.`;
    case "revoked":
      return "This key is revoked, so the commits it signed show as Unverified. Delete it, and sign with another key.";
    case "cannot_sign":
      return `Nothing in this key may sign now, so no commit verifies with it. Add a signing subkey (gpg --quick-add-key ${k.fingerprint} ed25519 sign), then delete the key here and add it again.`;
    default:
      return "";
  }
}
