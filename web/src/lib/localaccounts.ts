// Local accounts (docs/design/local-accounts.md): what the sign-in page
// reads of its address. An invitation's link is /login?provider=<slug>
// with the token in the fragment (#invitation=<token>), so the token
// reaches no server's log and no Referer; a local step-up comes back as
// /login?provider=<slug>&step_up=1&return_to=<path>.

/** An invitation's token, from the address's fragment, if it has one. */
export function invitationToken(hash: string): string | undefined {
  const m = /^#?invitation=([A-Za-z0-9_-]{20,200})$/.exec(hash);
  return m ? m[1] : undefined;
}

/** A provider's slug, as the server makes them, or undefined. */
export function providerSlug(v: unknown): string | undefined {
  return typeof v === "string" && /^[a-z0-9][a-z0-9-]{0,62}$/.test(v) ? v : undefined;
}

/** What to say when a passkey ceremony failed in the browser (a DOMException) or at the server (its text). */
export function passkeyFailure(e: unknown): string {
  if (e instanceof Error && e.name === "NotAllowedError") return "The passkey wasn't used: it was cancelled, or timed out. Try again.";
  if (e instanceof Error && e.name === "InvalidStateError") return "That authenticator has a passkey for this account already. Use another.";
  if (e instanceof Error && e.message) return e.message;
  return "That didn't work. Try again.";
}

/** The quiet zone a QR code needs around it, in modules. */
export const qrQuiet = 4;

/**
 * An SVG path drawing a QR code's dark modules, given as the server sends
 * them (a row a string of 1 dark and 0 light), offset by the quiet zone:
 * one unit a module, so the viewBox is the rows' length plus 2 × qrQuiet.
 */
export function qrPath(rows: readonly string[]): string {
  const out: string[] = [];
  rows.forEach((row, y) => {
    // A run of dark modules is one rectangle.
    let x = 0;
    while (x < row.length) {
      if (row[x] !== "1") {
        x++;
        continue;
      }
      let end = x;
      while (end < row.length && row[end] === "1") end++;
      out.push(`M${x + qrQuiet} ${y + qrQuiet}h${end - x}v1h-${end - x}z`);
      x = end;
    }
  });
  return out.join("");
}

/** Recovery codes as a text file to keep: whose, where, and the codes. */
export function recoveryCodesText(login: string, host: string, codes: readonly string[]): string {
  return [
    `Hagane recovery codes for ${login} at ${host}`,
    "Each works once, in place of a code from your authenticator app, with your password.",
    "",
    ...codes,
    "",
  ].join("\n");
}

/** A TOTP secret in groups of four, easier to type. */
export function groupSecret(secret: string): string {
  return secret.replace(/(.{4})(?=.)/g, "$1 ");
}
