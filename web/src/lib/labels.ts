// A label's chip: its colour, with black or white text, whichever contrasts
// more (WCAG relative luminance).
function lum(hex: string): number {
  const c = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
  return 0.2126 * c[0]! + 0.7152 * c[1]! + 0.0722 * c[2]!;
}

export function contrast(a: string, b: string): number {
  const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p) as [number, number];
  return (x + 0.05) / (y + 0.05);
}

export function labelText(bg: string): "#000000" | "#ffffff" {
  return /^#[0-9a-fA-F]{6}$/.test(bg) && contrast(bg, "#000000") >= contrast(bg, "#ffffff") ? "#000000" : "#ffffff";
}

/** "kind/bug" → its scope, "kind"; "" when it has none. */
export function scopeOf(name: string): string {
  const i = name.lastIndexOf("/");
  return i > 0 ? name.slice(0, i) : "";
}
