// Networks for IP allowlists, as the server takes them: an IPv4 or IPv6
// network (203.0.113.0/24, 2001:db8::/32) or one address. The server is
// the judge; this only lets the form say so first.

/** The address's bits, most significant first, or null. */
function bits(addr: string): number[] | null {
  if (addr.includes(".") && !addr.includes(":")) {
    const parts = addr.split(".");
    if (parts.length !== 4) return null;
    const out: number[] = [];
    for (const p of parts) {
      if (!/^\d{1,3}$/.test(p) || Number(p) > 255) return null;
      for (let i = 7; i >= 0; i--) out.push((Number(p) >> i) & 1);
    }
    return out;
  }
  if (!addr.includes(":")) return null;
  const halves = addr.split("::");
  if (halves.length > 2) return null;
  const group = (s: string) => (s === "" ? [] : s.split(":"));
  const head = group(halves[0] ?? "");
  const tail = halves.length === 2 ? group(halves[1] ?? "") : [];
  const missing = 8 - head.length - tail.length;
  if (halves.length === 1 ? missing !== 0 : missing < 1) return null;
  const groups = [...head, ...Array(halves.length === 2 ? missing : 0).fill("0"), ...tail];
  const out: number[] = [];
  for (const g of groups) {
    if (!/^[0-9a-fA-F]{1,4}$/.test(g)) return null;
    const v = parseInt(g, 16);
    for (let i = 15; i >= 0; i--) out.push((v >> i) & 1);
  }
  return out;
}

function parse(cidr: string): { bits: number[]; len: number } | null {
  const [addr, len, ...rest] = cidr.split("/");
  if (rest.length) return null;
  const b = bits(addr ?? "");
  if (!b) return null;
  if (len === undefined) return { bits: b, len: b.length };
  if (!/^\d{1,3}$/.test(len) || Number(len) > b.length) return null;
  return { bits: b, len: Number(len) };
}

/** Whether cidr is a network or an address the server takes. */
export const validCIDR = (cidr: string) => parse(cidr) !== null;

/** Whether the network cidr holds the address ip (of the same family). */
export function contains(cidr: string, ip: string): boolean {
  const n = parse(cidr);
  const a = bits(ip);
  if (!n || !a || a.length !== n.bits.length) return false;
  for (let i = 0; i < n.len; i++) if (a[i] !== n.bits[i]) return false;
  return true;
}
