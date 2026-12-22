//! Small helpers.

/// Clamps x to [lo, hi].
pub fn clamp(x: u64, lo: u64, hi: u64) u64 {
    return @max(lo, @min(x, hi));
}
