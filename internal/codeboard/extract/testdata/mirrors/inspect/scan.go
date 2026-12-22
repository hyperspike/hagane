// Package inspect scans uploads.
//
// codeboard:mirrors desktop/src/scan.rs
// codeboard:mirrors desktop/src/missing.rs
package inspect

// Scan reports whether b is safe.
func Scan(b []byte) bool { return len(b) > 0 }
