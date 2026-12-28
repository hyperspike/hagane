package server

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/specmeta"
)

// TestImpersonationNeverReaches: an impersonation, in either mode, never
// holds what passkeys, the enterprise's own key, shredding, the audit
// lake or storage limits need, and the person's passkey operations are
// refused outright (impersonation-and-abuse.md).
func TestImpersonationNeverReaches(t *testing.T) {
	t.Parallel()
	ops := []string{
		"listUserPasskeys", "startPasskeyRegistration", "createUserPasskey", "updateUserPasskey", "deleteUserPasskey",
		"getPasskeyCheck", "answerPasskeyCheck", "listPasskeyApprovals", "approvePasskeyApproval", "rejectPasskeyApproval",
		"getPasskeyPolicy", "updatePasskeyPolicy", "listPasskeyEnrolment", "listMemberPasskeys", "resetMemberPasskeys",
		"getTenantKey", "setTenantKey", "rotateTenantKey", "deleteTenantKey",
		"shredAuditSubject", "getAuditLake", "updateAuditLake", "deleteAuditLake",
		"getEnterpriseStorage", "setEnterpriseStorage", "listEnterpriseStorageOrgs", "setOrgStorageQuota", "deleteOrgStorageQuota",
		"startImpersonation",
	}
	for _, mode := range []string{"read", "act"} {
		perms := impersonationPerms(mode)
		for _, id := range ops {
			op, ok := specmeta.Operations[id]
			if !ok {
				t.Fatalf("%s: no such operation", id)
			}
			if slices.Contains(perms, op.Permission) {
				t.Errorf("%s: an impersonation in %s mode holds %s", id, mode, op.Permission)
			}
		}
	}
	for _, id := range ops[:10] {
		if !impersonationDenied()[id] {
			t.Errorf("%s: not refused while impersonating", id)
		}
	}
}
