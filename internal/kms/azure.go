package kms

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/security/keyvault/azkeys"
)

// azureKEK is an RSA key in Azure Key Vault or Managed HSM. RSA-OAEP-256
// wrapping takes no associated data, so what is wrapped is the DEK and
// SHA-256 of the associated data, checked on unwrap. The key's version is
// kept with what it wrapped, since unwrapping must name it.
type azureKEK struct {
	c          *azkeys.Client
	name, vers string
}

// azureKeyURL splits https://<vault>.vault.azure.net/keys/<name>[/<version>].
func azureKeyURL(key string) (vault, name, version string, err error) {
	u, err := url.Parse(key)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" {
		return "", "", "", errors.New("kms: an Azure key is its URL, https://<vault>.vault.azure.net/keys/<name>")
	}
	p := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(p) < 2 || len(p) > 3 || p[0] != "keys" || p[1] == "" {
		return "", "", "", errors.New("kms: an Azure key is its URL, https://<vault>.vault.azure.net/keys/<name>")
	}
	if len(p) == 3 {
		version = p[2]
	}
	return "https://" + u.Host, p[1], version, nil
}

func azureErr(err error) error {
	var re *azcore.ResponseError
	if errors.As(err, &re) {
		switch re.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusBadRequest:
			return refused(err)
		}
	}
	return err
}

// AzureOptions are for tests: a credential and client options of their
// own, in place of the ambient identity's.
type AzureOptions struct {
	Credential azcore.TokenCredential
	Client     *azkeys.ClientOptions
}

// newAzure reaches c.Key as Hagane's ambient identity (AKS workload
// identity, a managed identity), or, with c.TenantID and c.ClientID, as
// the customer's multi-tenant app, federated into with the workload
// identity's token.
func newAzure(c Config, o AzureOptions) (KEK, error) {
	vault, name, vers, err := azureKeyURL(c.Key)
	if err != nil {
		return nil, err
	}
	cred := o.Credential
	switch {
	case cred != nil:
	case c.TenantID != "":
		if cred, err = azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
			TenantID: c.TenantID, ClientID: c.ClientID}); err != nil {
			return nil, err
		}
	default:
		if cred, err = azidentity.NewDefaultAzureCredential(nil); err != nil {
			return nil, err
		}
	}
	cl, err := azkeys.NewClient(vault, cred, o.Client)
	if err != nil {
		return nil, err
	}
	return &azureKEK{c: cl, name: name, vers: vers}, nil
}

var oaep256 = azkeys.EncryptionAlgorithmRSAOAEP256

func (k *azureKEK) Wrap(ctx context.Context, dek, aad []byte) ([]byte, error) {
	sum := sha256.Sum256(aad)
	out, err := k.c.WrapKey(ctx, k.name, k.vers, azkeys.KeyOperationParameters{Algorithm: &oaep256,
		Value: append(bytes.Clone(dek), sum[:]...)}, nil)
	if err != nil {
		return nil, azureErr(err)
	}
	vers := k.vers
	if out.KID != nil {
		vers = out.KID.Version()
	}
	if vers == "" || len(vers) > 255 {
		return nil, errors.New("kms: key vault didn't say which version wrapped")
	}
	return append(append([]byte{byte(len(vers))}, vers...), out.Result...), nil // #nosec G115 -- len(vers) is checked at most 255 above
}

func (k *azureKEK) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	if len(wrapped) < 2 || len(wrapped) < 1+int(wrapped[0]) {
		return nil, refused(errors.New("kms: malformed wrapped key"))
	}
	vers, ct := string(wrapped[1:1+int(wrapped[0])]), wrapped[1+int(wrapped[0]):]
	out, err := k.c.UnwrapKey(ctx, k.name, vers, azkeys.KeyOperationParameters{Algorithm: &oaep256, Value: ct}, nil)
	if err != nil {
		return nil, azureErr(err)
	}
	sum := sha256.Sum256(aad)
	if len(out.Result) != len(sum)+32 || subtle.ConstantTimeCompare(out.Result[32:], sum[:]) != 1 {
		return nil, refused(fmt.Errorf("kms: the key wrapped for other associated data"))
	}
	return out.Result[:32], nil
}
