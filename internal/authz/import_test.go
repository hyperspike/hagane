package authz_test

import (
	"testing"

	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"

	"github.com/hyperspike/hagane/internal/authz"
)

// Hagane's own account may do anything but import: that skips the secret
// scan, so it needs a repo that is being imported.
func TestImportRefused(t *testing.T) {
	const forge = 7
	p := authz.New(nil, authz.Options{ForgeID: forge})
	for op, want := range map[authzv1.Op]bool{authzv1.Op_OP_WRITE: true, authzv1.Op_OP_IMPORT: false} {
		res, err := p.Check(t.Context(), &authzv1.CheckRequest{PrincipalId: forge, RepositoryId: 1, Op: op})
		if err != nil {
			t.Fatal(err)
		}
		if res.GetAllow() != want {
			t.Errorf("%v by the forge = %v, want %v", op, res.GetAllow(), want)
		}
	}
}
