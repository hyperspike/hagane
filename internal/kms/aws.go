package kms

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

// awsKEK is a key in AWS KMS. The associated data is the encryption
// context, so CloudTrail shows which DEK each call was for.
type awsKEK struct {
	c   *kms.Client
	key string
}

// awsRefusals are the errors that mean the key can't be used, as opposed
// to KMS not answering.
var awsRefusals = []string{"DisabledException", "KMSInvalidStateException", "NotFoundException", "AccessDeniedException",
	"InvalidCiphertextException", "IncorrectKeyException", "KeyUnavailableException", "UnrecognizedClientException",
	"InvalidKeyUsageException"}

func awsErr(err error) error {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		for _, c := range awsRefusals {
			if ae.ErrorCode() == c {
				return refused(err)
			}
		}
	}
	return err
}

// newAWS reaches c.Key with the default credential chain (Pod Identity,
// IRSA, instance roles), assuming c.RoleARN from it when set. endpoint
// overrides KMS's and STS's, and creds the chain, for LocalStack.
func newAWS(ctx context.Context, c Config, endpoint string, creds aws.CredentialsProvider) (KEK, error) {
	region := c.Region
	if region == "" {
		region = strings.SplitN(c.Key, ":", 6)[3]
	}
	opts := []func(*config.LoadOptions) error{config.WithRegion(region)}
	if creds != nil {
		opts = append(opts, config.WithCredentialsProvider(creds))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	if c.RoleARN != "" {
		stsc := sts.NewFromConfig(cfg, func(o *sts.Options) {
			if endpoint != "" {
				o.BaseEndpoint = aws.String(endpoint)
			}
		})
		cfg.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(stsc, c.RoleARN, func(o *stscreds.AssumeRoleOptions) {
			o.RoleSessionName = "hagane-kms"
			if c.ExternalID != "" {
				o.ExternalID = aws.String(c.ExternalID)
			}
		}))
	}
	return &awsKEK{key: c.Key, c: kms.NewFromConfig(cfg, func(o *kms.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
	})}, nil
}

// awsContext is aad as an encryption context: one pair, base64 so any
// bytes go.
func awsContext(aad []byte) map[string]string {
	return map[string]string{"hagane": base64.RawStdEncoding.EncodeToString(aad)}
}

func (k *awsKEK) Wrap(ctx context.Context, dek, aad []byte) ([]byte, error) {
	out, err := k.c.Encrypt(ctx, &kms.EncryptInput{KeyId: aws.String(k.key), Plaintext: dek, EncryptionContext: awsContext(aad)})
	if err != nil {
		return nil, awsErr(err)
	}
	return out.CiphertextBlob, nil
}

func (k *awsKEK) Unwrap(ctx context.Context, wrapped, aad []byte) ([]byte, error) {
	out, err := k.c.Decrypt(ctx, &kms.DecryptInput{KeyId: aws.String(k.key), CiphertextBlob: wrapped, EncryptionContext: awsContext(aad)})
	if err != nil {
		return nil, awsErr(err)
	}
	return out.Plaintext, nil
}
