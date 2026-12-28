// Registered runner scale sets (docs/design/runner-autoscaling.md,
// decision 9): what their lease says, in words.

export interface LeaseLike {
  live: boolean;
  lease_frozen: boolean;
}

export type LeaseState = "live" | "held" | "expired";

/** live: its scaler renews it; held: Hagane is read-only and holds it; expired: it ran out. */
export function leaseState(s: LeaseLike): LeaseState {
  if (!s.live) return "expired";
  return s.lease_frozen ? "held" : "live";
}

export const leaseWords: Record<LeaseState, string> = {
  live: "Live",
  held: "Held through maintenance",
  expired: "Lease ran out",
};

export const leaseHelp: Record<LeaseState, string> = {
  live: "Its scaler renews the lease, and the demand is split with it.",
  held: "Hagane is read-only, so the lease isn't renewed; it holds until a lease after writes resume.",
  expired: "Not counted: its jobs go to the other scale sets, and its runners are left alone. It is removed a week after.",
};
