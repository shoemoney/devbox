package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
)

// s3Dest speaks the four S3 calls backups need (put, get, delete, list v2) with
// path-style URLs, which AWS, R2 and MinIO all accept. Signing and credential
// discovery come from the AWS SDK modules the hub already ships via Tailscale.
type s3Dest struct {
	spec, base, bucket, prefix, region string
	creds                              aws.CredentialsProvider
	signer                             *v4.Signer
	client                             *http.Client
}

// Keys are limited to characters that need no escaping, so the signed path and
// the sent path cannot disagree.
var s3Safe = regexp.MustCompile(`^[A-Za-z0-9._/-]*$`)

func openS3(ctx context.Context, spec, endpoint string) (Dest, error) {
	bucket, prefix, _ := strings.Cut(strings.TrimPrefix(spec, "s3://"), "/")
	prefix = strings.Trim(prefix, "/")
	if bucket == "" || !s3Safe.MatchString(bucket) || !s3Safe.MatchString(prefix) {
		return nil, fmt.Errorf("bad S3 destination; options: 1) use s3://bucket/prefix with letters, digits, . _ - / only (recommended); 2) use a local directory")
	}
	if prefix != "" {
		prefix += "/"
	}
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	region := cfg.Region
	if region == "" {
		region = "us-east-1" // R2 treats it as "auto"
	}
	if endpoint == "" {
		endpoint = "https://s3." + region + ".amazonaws.com"
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return nil, fmt.Errorf("bad --s3-endpoint; options: 1) use https://host[:port] without credentials (recommended); 2) omit it for AWS")
	}
	if cfg.Credentials == nil {
		return nil, errNoCredentials(nil)
	}
	if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
		return nil, errNoCredentials(err)
	}
	return &s3Dest{
		spec: spec, base: strings.TrimSuffix(u.String(), "/"), bucket: bucket, prefix: prefix, region: region,
		creds:  cfg.Credentials,
		signer: v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }),
		client: &http.Client{},
	}, nil
}

func errNoCredentials(err error) error {
	return fmt.Errorf("no S3 credentials (%v); options: 1) set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY (recommended); 2) use the shared AWS config with AWS_PROFILE; 3) back up to a local directory", err)
}

func (s *s3Dest) String() string { return s.spec }

// requestTimeout stops one stalled transfer from blocking every later scheduled
// backup.
const requestTimeout = 15 * time.Minute

func (s *s3Dest) do(ctx context.Context, method, key string, query url.Values, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	target := s.base + "/" + s.bucket
	if key != "" {
		if !s3Safe.MatchString(key) {
			return nil, fmt.Errorf("unsafe object key %q", key)
		}
		target += "/" + key
	}
	if query != nil {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	payload := hex.EncodeToString(sum[:])
	req.Header.Set("X-Amz-Content-Sha256", payload)
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		return nil, errNoCredentials(err)
	}
	if err := s.signer.SignHTTP(ctx, creds, req, payload, "s3", s.region, time.Now()); err != nil {
		return nil, fmt.Errorf("sign S3 request: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("S3 %s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct{ Code, Message string }
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = xml.Unmarshal(b, &e)
		if resp.StatusCode == http.StatusNotFound && e.Code != "NoSuchBucket" && method == http.MethodGet && key != "" {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("S3 %s %s: HTTP %d %s %s; options: 1) check the bucket, region (AWS_REGION) and --s3-endpoint (recommended); 2) check the key's permissions; 3) back up to a local directory", method, key, resp.StatusCode, e.Code, e.Message)
	}
	return io.ReadAll(resp.Body)
}

func (s *s3Dest) List(ctx context.Context, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {s.prefix + prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		b, err := s.do(ctx, http.MethodGet, "", q, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Contents []struct {
				Key  string
				Size int64
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		if err := xml.Unmarshal(b, &page); err != nil {
			return nil, fmt.Errorf("S3 list: bad response: %w", err)
		}
		for _, o := range page.Contents {
			out[strings.TrimPrefix(o.Key, s.prefix)] = o.Size
		}
		if !page.IsTruncated {
			return out, nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == token {
			return nil, fmt.Errorf("S3 list: truncated page without a new continuation token")
		}
		token = page.NextContinuationToken
	}
}

func (s *s3Dest) Get(ctx context.Context, key string) ([]byte, error) {
	return s.do(ctx, http.MethodGet, s.prefix+key, nil, nil)
}

func (s *s3Dest) Put(ctx context.Context, key string, data []byte) error {
	_, err := s.do(ctx, http.MethodPut, s.prefix+key, nil, data)
	return err
}

func (s *s3Dest) Delete(ctx context.Context, key string) error {
	_, err := s.do(ctx, http.MethodDelete, s.prefix+key, nil, nil)
	return err
}
