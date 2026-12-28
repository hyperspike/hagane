// Package orgstorage is what the server, the policy hook and Actions share
// of an org's storage limit (docs/design/org-quotas-and-health.md): when
// an upload is refused, and what the refusal says.
package orgstorage

import (
	"fmt"
	"strings"
)

// Refuses says whether an org that uses used bytes of its quota (0: none)
// may not take size more: none when it's at its limit, and none past it
// when size is known (> 0).
func Refuses(used, quota, size int64) bool {
	if quota <= 0 {
		return false
	}
	return used >= quota || size > 0 && used+size > quota
}

// Message is the refusal, the same over the API, git, LFS, the registry and
// Actions.
func Message(used, quota int64) string {
	return fmt.Sprintf("The organization's storage is full: it uses %s of its %s. Reading and deleting still work; "+
		"delete something, or ask an enterprise owner for more.", Size(used), Size(quota))
}

// Size is n bytes for people: 1.5 GiB.
func Size(n int64) string {
	v, u := float64(n), "bytes"
	for _, x := range []string{"KiB", "MiB", "GiB", "TiB", "PiB"} {
		if v < 1024 {
			break
		}
		v, u = v/1024, x
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + " " + u
}
