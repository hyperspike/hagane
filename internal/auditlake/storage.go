package auditlake

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	icebergio "github.com/apache/iceberg-go/io"
	"github.com/apache/iceberg-go/io/gocloud/blobfs"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go/middleware"
	"gocloud.dev/blob"
	"gocloud.dev/blob/azureblob"
	"gocloud.dev/blob/gcsblob"
	"gocloud.dev/blob/s3blob"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"golang.org/x/oauth2/google/externalaccount"
	"google.golang.org/api/option"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Where a warehouse is: its scheme and the authority of its locations.
const (
	schemeS3    = "s3"
	schemeGCS   = "gs"
	schemeAzure = "abfss"
)

// Defaults of web identity, by cloud.
const (
	gcpSTS         = "https://sts.googleapis.com/v1/token"
	gcpImpersonate = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/%s:generateAccessToken"
	gcpScope       = "https://www.googleapis.com/auth/devstorage.read_write"
	AzureAudience  = "api://AzureADTokenExchange"
	awsAudience    = "sts.amazonaws.com"
)

// Warehouse is a warehouse's parts.
type Warehouse struct {
	Scheme    string // s3, gs or abfss
	Authority string // the bucket, or container@account.dfs.core.windows.net
	Bucket    string // the bucket, or the container
	Account   string // Azure's storage account
	Prefix    string // the warehouse's path in the bucket, without slashes at its ends
}

// ParseWarehouse splits warehouse into its parts.
func ParseWarehouse(warehouse string) (Warehouse, error) {
	scheme, rest, ok := strings.Cut(strings.TrimSuffix(warehouse, "/"), "://")
	if !ok {
		return Warehouse{}, fmt.Errorf("warehouse %q isn't a URL", warehouse)
	}
	authority, prefix, _ := strings.Cut(rest, "/")
	l := Warehouse{Scheme: scheme, Authority: authority, Bucket: authority, Prefix: strings.Trim(prefix, "/")}
	switch scheme {
	case schemeS3, schemeGCS:
	case schemeAzure:
		c, host, ok := strings.Cut(authority, "@")
		acct, suffix, _ := strings.Cut(host, ".")
		if !ok || c == "" || acct == "" || suffix != "dfs.core.windows.net" {
			return Warehouse{}, fmt.Errorf("warehouse %q isn't abfss://container@account.dfs.core.windows.net/prefix", warehouse)
		}
		l.Bucket, l.Account = c, acct
	default:
		return Warehouse{}, fmt.Errorf("warehouse %q isn't s3://, gs:// or abfss://", warehouse)
	}
	if l.Authority == "" {
		return Warehouse{}, fmt.Errorf("warehouse %q names no bucket", warehouse)
	}
	return l, nil
}

// Storage is what a run reaches a warehouse with.
type Storage struct {
	Loc    Warehouse
	Bucket *blob.Bucket
	// AWS is the export's AWS configuration, for Glue: S3 only.
	AWS *aws.Config
}

// IO is the table's file system over the bucket.
func (s *Storage) IO(ctx context.Context) icebergio.IO {
	return blobfs.New(ctx, s.Bucket, blobfs.DefaultObjectLocationExtractor(s.Loc.Authority, s.Loc.Scheme))
}

// Close closes the bucket.
func (s *Storage) Close() error { return s.Bucket.Close() }

// HostedOptions are Hagane's own bucket's, for hosted tables: S3 only.
type HostedOptions struct {
	// Warehouse is s3://bucket/prefix; each enterprise's tables go under
	// its id. Empty: no hosted tables.
	Warehouse string
	Region    string
	Endpoint  string
	// PublicEndpoint is the endpoint readers reach the bucket by, in the
	// credentials Hagane vends; Endpoint if empty.
	PublicEndpoint string
	PathStyle      bool
	// AccessKey and SecretKey; empty uses Credentials.
	AccessKey, SecretKey string
	// Credentials are AWS's default chain's, when there are no keys.
	Credentials aws.CredentialsProvider
	// HTTP reaches the bucket and STS (default: a plain client).
	HTTP *http.Client
	// KMSKey is each object's key, if any.
	KMSKey string
	// ReaderRole is what vended credentials assume (STS AssumeRole, with a
	// session policy scoped to the enterprise's prefix); empty vends none.
	ReaderRole  string
	STSEndpoint string
}

// HostedWarehouse is an enterprise's warehouse in hosted mode.
func (h HostedOptions) HostedWarehouse(enterprise string) string {
	return strings.TrimSuffix(h.Warehouse, "/") + "/" + enterprise
}

// awsConfig is Hagane's own AWS configuration for its bucket. Its
// endpoint is the operator's, so it is reached by Hagane's own client
// rather than through egress.
func (h HostedOptions) awsConfig() aws.Config {
	cfg := aws.Config{Region: h.Region, HTTPClient: h.HTTP, Credentials: h.Credentials}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: HTTPTimeout}
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if h.AccessKey != "" {
		cfg.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: h.AccessKey, SecretAccessKey: h.SecretKey, Source: "hagane"}, nil
		})
	}
	return cfg
}

// open opens d's warehouse with its credentials.
func (x *Exporter) open(ctx context.Context, d db.AuditLakesDueRow) (*Storage, error) {
	loc, err := ParseWarehouse(d.Warehouse)
	if err != nil {
		return nil, err
	}
	st := &Storage{Loc: loc}
	switch loc.Scheme {
	case schemeS3:
		cfg, err := x.awsFor(ctx, d)
		if err != nil {
			return nil, err
		}
		st.AWS = &cfg
		endpoint, pathStyle, kms := d.Endpoint, d.PathStyle, d.KmsKey
		if d.Mode == "hosted" {
			endpoint, pathStyle, kms = x.opt.Hosted.Endpoint, x.opt.Hosted.PathStyle, x.opt.Hosted.KMSKey
		}
		st.Bucket, err = s3Bucket(ctx, cfg, loc.Bucket, endpoint, pathStyle, kms)
		if err != nil {
			return nil, err
		}
	case schemeGCS:
		if st.Bucket, err = x.gcsBucket(ctx, d, loc); err != nil {
			return nil, err
		}
	case schemeAzure:
		if st.Bucket, err = x.azureBucket(ctx, d, loc); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// awsFor is d's AWS configuration: its static keys, the role its web
// identity assumes, or Hagane's own for a hosted table.
func (x *Exporter) awsFor(ctx context.Context, d db.AuditLakesDueRow) (aws.Config, error) {
	cfg := aws.Config{Region: d.Region, HTTPClient: x.opt.HTTP}
	switch d.Auth {
	case "static":
		secret, err := x.opt.Secrets.Open(ctx, d.Secret, secrets.AAD("audit_lakes", "secret", d.EnterpriseID.String()))
		if err != nil {
			return cfg, fmt.Errorf("the secret access key doesn't open: %w", err)
		}
		creds := aws.Credentials{AccessKeyID: d.AccessKeyID, SecretAccessKey: secret, Source: "hagane"}
		cfg.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil })
	case "web_identity":
		creds, err := x.assume(ctx, d)
		if err != nil {
			return cfg, err
		}
		cfg.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil })
	case "hosted":
		if x.opt.Hosted.Warehouse == "" {
			return cfg, errors.New("hosted tables need HAGANE_AUDIT_LAKE_HOSTED, and this server has none")
		}
		return x.opt.Hosted.awsConfig(), nil
	default:
		return cfg, fmt.Errorf("unknown auth %q", d.Auth)
	}
	return cfg, nil
}

// s3Bucket opens bucket with cfg. With kms, every object written is
// encrypted under that AWS KMS key (SSE-KMS, with S3 Bucket Keys): the
// headers are set before the request is signed.
func s3Bucket(ctx context.Context, cfg aws.Config, bucket, endpoint string, pathStyle bool, kms string) (*blob.Bucket, error) {
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = pathStyle
		// Checksums on writes are what S3-compatible stores most often
		// refuse; S3 needs none.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		if kms != "" {
			o.APIOptions = append(o.APIOptions, func(s *middleware.Stack) error {
				return s.Initialize.Add(sseKMS(kms), middleware.After)
			})
		}
	})
	return s3blob.OpenBucketV2(ctx, client, bucket, &s3blob.Options{RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired})
}

// sseKMS sets SSE-KMS on each object written.
func sseKMS(key string) middleware.InitializeMiddleware {
	return middleware.InitializeMiddlewareFunc("HaganeSSEKMS", func(ctx context.Context, in middleware.InitializeInput,
		next middleware.InitializeHandler) (middleware.InitializeOutput, middleware.Metadata, error) {
		switch v := in.Parameters.(type) {
		case *s3.PutObjectInput:
			v.ServerSideEncryption, v.SSEKMSKeyId, v.BucketKeyEnabled = s3types.ServerSideEncryptionAwsKms, aws.String(key), aws.Bool(true)
		case *s3.CreateMultipartUploadInput:
			v.ServerSideEncryption, v.SSEKMSKeyId, v.BucketKeyEnabled = s3types.ServerSideEncryptionAwsKms, aws.String(key), aws.Bool(true)
		case *s3.CopyObjectInput:
			v.ServerSideEncryption, v.SSEKMSKeyId, v.BucketKeyEnabled = s3types.ServerSideEncryptionAwsKms, aws.String(key), aws.Bool(true)
		}
		return next.HandleInitialize(ctx, in)
	})
}

// assume exchanges a token Hagane signs for d's role's credentials.
func (x *Exporter) assume(ctx context.Context, d db.AuditLakesDueRow) (aws.Credentials, error) {
	tok, err := x.token(ctx, d.Slug, d.Audience)
	if err != nil {
		return aws.Credentials{}, err
	}
	o := sts.Options{Region: d.Region, HTTPClient: x.opt.HTTP}
	if d.StsEndpoint != "" {
		o.BaseEndpoint = aws.String(d.StsEndpoint)
	}
	out, err := sts.New(o).AssumeRoleWithWebIdentity(ctx, &sts.AssumeRoleWithWebIdentityInput{
		RoleArn: aws.String(d.RoleArn), RoleSessionName: aws.String("hagane-audit-lake-" + d.Slug),
		WebIdentityToken: aws.String(tok), DurationSeconds: aws.Int32(3600)})
	if err != nil {
		return aws.Credentials{}, fmt.Errorf("AssumeRoleWithWebIdentity: %w", err)
	}
	c := out.Credentials
	if c == nil || c.AccessKeyId == nil || c.SecretAccessKey == nil || c.SessionToken == nil {
		return aws.Credentials{}, errors.New("AssumeRoleWithWebIdentity gave no credentials")
	}
	return aws.Credentials{AccessKeyID: *c.AccessKeyId, SecretAccessKey: *c.SecretAccessKey, SessionToken: *c.SessionToken,
		Source: "hagane-web-identity"}, nil
}

// token is the web-identity token for enterprise slug, for audience.
func (x *Exporter) token(ctx context.Context, slug, audience string) (string, error) {
	if x.opt.Tokens == nil {
		return "", errors.New("web identity needs Hagane's Actions OIDC issuer, and this server has none")
	}
	tok, err := Token(ctx, x.opt.Tokens, slug, audience)
	if err != nil {
		return "", fmt.Errorf("sign the web-identity token: %w", err)
	}
	return tok, nil
}

// --- GCS ---

// gcsBucket opens a gs:// warehouse: with a service account's JSON key, or
// by workload identity federation, the token Hagane signs exchanged at
// GCP's STS (then the service account impersonated, if one is set). With
// kms_key each upload names that Cloud KMS key (CMEK).
func (x *Exporter) gcsBucket(ctx context.Context, d db.AuditLakesDueRow, loc Warehouse) (*blob.Bucket, error) {
	base := x.opt.HTTP.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	hc := &http.Client{Timeout: x.opt.HTTP.Timeout, Transport: base, CheckRedirect: x.opt.HTTP.CheckRedirect}
	tctx := context.WithValue(ctx, oauth2.HTTPClient, hc)
	var src oauth2.TokenSource
	switch d.Auth {
	case "static":
		key, err := x.opt.Secrets.Open(ctx, d.Secret, secrets.AAD("audit_lakes", "secret", d.EnterpriseID.String()))
		if err != nil {
			return nil, fmt.Errorf("the service account's key doesn't open: %w", err)
		}
		c, err := google.CredentialsFromJSONWithType(tctx, []byte(key), google.ServiceAccount, gcpScope)
		if err != nil {
			return nil, fmt.Errorf("the service account's key: %w", err)
		}
		src = c.TokenSource
	case "web_identity":
		cfg := externalaccount.Config{Audience: d.Audience, SubjectTokenType: "urn:ietf:params:oauth:token-type:jwt", // #nosec G101 -- a token type URN and Google's STS URL, not credentials
			TokenURL: gcpSTS, Scopes: []string{gcpScope}, UniverseDomain: "googleapis.com",
			SubjectTokenSupplier: gcpSubject{x: x, slug: d.Slug, audience: gcpTokenAudience(d.Audience)}}
		if d.StsEndpoint != "" {
			cfg.TokenURL = d.StsEndpoint
		}
		if d.ServiceAccount != "" {
			cfg.ServiceAccountImpersonationURL = fmt.Sprintf(gcpImpersonate, url.PathEscape(d.ServiceAccount))
		}
		ts, err := externalaccount.NewTokenSource(tctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("workload identity federation: %w", err)
		}
		src = ts
	default:
		return nil, fmt.Errorf("auth %q isn't for GCS", d.Auth)
	}
	var tr http.RoundTripper = &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, src), Base: base}
	if d.KmsKey != "" {
		tr = gcsKMS{key: d.KmsKey, next: tr}
	}
	opts := []option.ClientOption{option.WithHTTPClient(&http.Client{Transport: tr, Timeout: x.opt.HTTP.Timeout})}
	if d.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(strings.TrimSuffix(d.Endpoint, "/")+"/storage/v1/"))
	}
	client, err := storage.NewClient(ctx, opts...)
	if err != nil {
		return nil, err
	}
	b, err := gcsblob.OpenBucket(ctx, nil, loc.Bucket, &gcsblob.Options{Client: client})
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	return b, nil
}

// gcpTokenAudience is the aud of the token for a workload identity pool's
// provider: its default allowed audience, the provider's full name as an
// https URL.
func gcpTokenAudience(provider string) string {
	return "https:" + provider
}

type gcpSubject struct {
	x              *Exporter
	slug, audience string
}

func (g gcpSubject) SubjectToken(ctx context.Context, _ externalaccount.SupplierOptions) (string, error) {
	return g.x.token(ctx, g.slug, g.audience)
}

// gcsKMS names a Cloud KMS key on each upload (kmsKeyName).
type gcsKMS struct {
	key  string
	next http.RoundTripper
}

func (g gcsKMS) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/upload/storage/v1/b/") {
		r = r.Clone(r.Context())
		q := r.URL.Query()
		q.Set("kmsKeyName", g.key)
		r.URL.RawQuery = q.Encode()
	}
	return g.next.RoundTrip(r)
}

// --- Azure ---

// azureBucket opens an abfss:// warehouse through its account's Blob
// endpoint: with the account's shared key, or a federated credential of
// an app registration, its client assertion the token Hagane signs. With
// kms_key, each blob written is under that encryption scope.
func (x *Exporter) azureBucket(ctx context.Context, d db.AuditLakesDueRow, loc Warehouse) (*blob.Bucket, error) {
	opts := azcore.ClientOptions{Transport: x.opt.HTTP}
	if d.KmsKey != "" {
		opts.PerCallPolicies = append(opts.PerCallPolicies, azureScope(d.KmsKey))
	}
	svc := "https://" + loc.Account + ".blob.core.windows.net"
	if d.Endpoint != "" {
		svc = strings.TrimSuffix(d.Endpoint, "/")
	}
	u := svc + "/" + loc.Bucket
	var client *container.Client
	switch d.Auth {
	case "static":
		key, err := x.opt.Secrets.Open(ctx, d.Secret, secrets.AAD("audit_lakes", "secret", d.EnterpriseID.String()))
		if err != nil {
			return nil, fmt.Errorf("the account key doesn't open: %w", err)
		}
		cred, err := azblob.NewSharedKeyCredential(loc.Account, key)
		if err != nil {
			return nil, fmt.Errorf("the account key: %w", err)
		}
		if client, err = container.NewClientWithSharedKeyCredential(u, cred, &container.ClientOptions{ClientOptions: opts}); err != nil {
			return nil, err
		}
	case "web_identity":
		co := &azidentity.ClientAssertionCredentialOptions{ClientOptions: azcore.ClientOptions{Transport: x.opt.HTTP}}
		if d.StsEndpoint != "" {
			co.Cloud = cloud.Configuration{ActiveDirectoryAuthorityHost: strings.TrimSuffix(d.StsEndpoint, "/") + "/"}
			co.DisableInstanceDiscovery = true
		}
		audience := d.Audience
		cred, err := azidentity.NewClientAssertionCredential(d.TenantID, d.ClientID, func(ctx context.Context) (string, error) {
			return x.token(ctx, d.Slug, audience)
		}, co)
		if err != nil {
			return nil, fmt.Errorf("the federated credential: %w", err)
		}
		if client, err = container.NewClient(u, cred, &container.ClientOptions{ClientOptions: opts}); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("auth %q isn't for Azure", d.Auth)
	}
	return azureblob.OpenBucket(ctx, client, nil)
}

// azureScope puts each blob written under an encryption scope. It runs
// per call, before the shared key signs the request.
type azureScope string

func (s azureScope) Do(r *policy.Request) (*http.Response, error) {
	if r.Raw().Method == http.MethodPut {
		r.Raw().Header.Set("x-ms-encryption-scope", string(s))
	}
	return r.Next()
}

// HTTPTimeout is how long one request to a warehouse may take: a data file
// is uploaded in one.
const HTTPTimeout = 5 * time.Minute
