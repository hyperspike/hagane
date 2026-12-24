// What a commit's signature says, in words.
import type { CommitVerification } from "@/api/types";

export const reasonWords: Record<CommitVerification["reason"], string> = {
  valid: "Signed with a key of its signer, who has the committer's email.",
  unsigned: "Not signed.",
  unknown_key: "Signed with a key no one in the enterprise has added.",
  unconfirmed_key: "Signed with a key its owner added before Hagane asked them to show it's theirs, and hasn't confirmed since. They confirm it on their SSH and GPG keys page.",
  bad_signature: "The signature doesn't match the commit.",
  expired_key: "Signed with an OpenPGP key that has since expired. Hagane checks a key as it is now, so extending the key's expiry and adding it again verifies the commit.",
  revoked_key: "Signed with an OpenPGP key that has since been revoked.",
  unverified_email: "Signed with a key whose owner doesn't have the committer's email.",
  unsupported: "Signed with an X.509 certificate, which Hagane doesn't check.",
  malformed: "The signature can't be read.",
};

/** Who signed it, and with what, for a verified commit. */
export function signedBy(v: CommitVerification): string {
  if (v.signer === "hagane") return "Signed by Hagane, which made it.";
  const kind = v.kind === "gpg" ? "GPG" : v.kind === "ssh" ? "SSH" : "";
  return [v.signer ? `Signed by ${v.signer}` : "Signed", kind ? `with an ${kind === "SSH" ? "SSH" : "OpenPGP"} key` : ""].filter(Boolean).join(" ") + ".";
}
