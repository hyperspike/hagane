package auditlake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/google/uuid"
)

// Hosted is Hagane's own bucket for hosted tables, as its REST catalog
// reads it: the tables' metadata, and read credentials for readers.
type Hosted struct {
	opt HostedOptions
	st  *Storage
}

// OpenHosted opens Hagane's own bucket; nil, nil when there is none.
func OpenHosted(ctx context.Context, h HostedOptions) (*Hosted, error) {
	if h.Warehouse == "" {
		return nil, nil
	}
	w, err := ParseWarehouse(h.Warehouse)
	if err != nil {
		return nil, err
	}
	if w.Scheme != schemeS3 {
		return nil, errors.New("hosted tables are on S3 only: HAGANE_AUDIT_LAKE_HOSTED must be s3://bucket/prefix")
	}
	cfg := h.awsConfig()
	b, err := s3Bucket(ctx, cfg, w.Bucket, h.Endpoint, h.PathStyle, h.KMSKey)
	if err != nil {
		return nil, err
	}
	return &Hosted{opt: h, st: &Storage{Loc: w, Bucket: b, AWS: &cfg}}, nil
}

// Close closes the bucket.
func (h *Hosted) Close() error {
	if h == nil {
		return nil
	}
	return h.st.Close()
}

// Options are the hosted bucket's settings; none for a nil Hosted.
func (h *Hosted) Options() HostedOptions {
	if h == nil {
		return HostedOptions{}
	}
	return h.opt
}

// Metadata is the metadata file at loc, which must be under enterprise's
// warehouse.
func (h *Hosted) Metadata(ctx context.Context, enterprise uuid.UUID, loc string) (json.RawMessage, error) {
	if !strings.HasPrefix(loc, h.opt.HostedWarehouse(enterprise.String())+"/") {
		return nil, fmt.Errorf("%s isn't the enterprise's", loc)
	}
	key := strings.TrimPrefix(loc, "s3://"+h.st.Loc.Bucket+"/")
	b, err := h.st.Bucket.ReadAll(ctx, key)
	if err != nil {
		return nil, err
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("%s isn't JSON", loc)
	}
	return b, nil
}

// VendTTL is how long vended credentials last.
const VendTTL = time.Hour

// Vend gets read-only credentials for enterprise's tables: STS AssumeRole
// for the reader role, with a session policy that allows GetObject on the
// enterprise's prefix and ListBucket within it, and nothing else. They
// come as the Iceberg REST catalog's config keys.
func (h *Hosted) Vend(ctx context.Context, enterprise uuid.UUID) (map[string]string, time.Time, error) {
	if h.opt.ReaderRole == "" {
		return nil, time.Time{}, errors.New("this server vends no credentials (HAGANE_AUDIT_LAKE_HOSTED_READER_ROLE)")
	}
	prefix := strings.Trim(strings.TrimPrefix(h.opt.HostedWarehouse(enterprise.String()), "s3://"+h.st.Loc.Bucket), "/")
	policy, err := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []map[string]any{
			{"Effect": "Allow", "Action": []string{"s3:GetObject"},
				"Resource": []string{"arn:aws:s3:::" + h.st.Loc.Bucket + "/" + prefix + "/*"}},
			{"Effect": "Allow", "Action": []string{"s3:ListBucket"}, "Resource": []string{"arn:aws:s3:::" + h.st.Loc.Bucket},
				"Condition": map[string]any{"StringLike": map[string]any{"s3:prefix": []string{prefix + "/*"}}}},
		},
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	cfg := h.opt.awsConfig()
	c := sts.NewFromConfig(cfg, func(o *sts.Options) {
		if h.opt.STSEndpoint != "" {
			o.BaseEndpoint = aws.String(h.opt.STSEndpoint)
		}
	})
	out, err := c.AssumeRole(ctx, &sts.AssumeRoleInput{RoleArn: aws.String(h.opt.ReaderRole),
		RoleSessionName: aws.String("hagane-audit-lake-" + enterprise.String()[:8]), Policy: aws.String(string(policy)),
		DurationSeconds: aws.Int32(int32(VendTTL / time.Second))})
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("AssumeRole: %w", err)
	}
	cr := out.Credentials
	if cr == nil || cr.AccessKeyId == nil || cr.SecretAccessKey == nil || cr.SessionToken == nil {
		return nil, time.Time{}, errors.New("AssumeRole gave no credentials")
	}
	exp := time.Now().Add(VendTTL)
	if cr.Expiration != nil {
		exp = *cr.Expiration
	}
	region := cfg.Region
	conf := map[string]string{"s3.access-key-id": *cr.AccessKeyId, "s3.secret-access-key": *cr.SecretAccessKey,
		"s3.session-token": *cr.SessionToken, "s3.region": region, "client.region": region,
		"s3.session-token-expires-at-ms": strconv.FormatInt(exp.UnixMilli(), 10)}
	ep := h.opt.PublicEndpoint
	if ep == "" {
		ep = h.opt.Endpoint
	}
	if ep != "" {
		conf["s3.endpoint"] = ep
	}
	if h.opt.PathStyle {
		conf["s3.path-style-access"] = "true"
	}
	return conf, exp, nil
}
