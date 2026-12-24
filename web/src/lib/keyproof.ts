// The command that signs a key's challenge, which proves the key is yours:
// ssh-keygen in Hagane's namespace for an SSH key, gpg for an OpenPGP one.
// printf rather than echo, which some shells give a newline anyway (Hagane
// takes either).

/** The shell command that signs token with the key. */
export function proofCommand(kind: "ssh" | "gpg", token: string, keyId?: string): string {
  const t = `printf %s '${token.replace(/'/g, "")}'`;
  return kind === "ssh"
    ? `${t} | ssh-keygen -Y sign -n hagane -f ~/.ssh/id_ed25519`
    : `${t} | gpg --armor --detach-sign --local-user ${keyId || "<key id>"}`;
}

/** What a pasted signature is, from its first line. */
export function signatureKind(text: string): "ssh" | "gpg" | "" {
  const t = text.trim();
  if (t.startsWith("-----BEGIN SSH SIGNATURE-----")) return "ssh";
  if (t.startsWith("-----BEGIN PGP SIGNATURE-----")) return "gpg";
  return "";
}
