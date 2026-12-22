package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
)

// s3Dest speaks the four S3 calls backups need (put, get, delete, list v2) with
// path-style URLs, which AWS, R2 and MinIO all accept. Signing and credential
// discovery come from the AWS SDK modules the hub already ships via Tailscale.
type s3Dest struct {
	spec, endpoint, bucket, prefix string
	notify                         func(string)
	signer                         *v4.Signer
	client                         *http.Client

	// Set on first use, so a missing credential never delays or stops `serve`.
	mu           sync.Mutex
	base, region string
	creds        aws.CredentialsProvider
}

// Keys are limited to characters that need no escaping, so the signed path and
// the sent path cannot disagree.
var s3Safe = regexp.MustCompile(`^[A-Za-z0-9._/-]*$`)

const (
	// requestTimeout stops one stalled transfer from blocking every later
	// scheduled backup.
	requestTimeout = 15 * time.Minute
	// configTimeout bounds credential discovery, including metadata probing.
	configTimeout = 30 * time.Second
)

func openS3(spec string, o S3Options) (Dest, error) {
	bucket, prefix, _ := strings.Cut(strings.TrimPrefix(spec, "s3://"), "/")
	prefix = strings.Trim(prefix, "/")
	if !validRel(bucket) || !s3Safe.MatchString(bucket) || !s3Safe.MatchString(prefix) || (prefix != "" && !validRel(prefix)) {
		return nil, fmt.Errorf("bad S3 destination; options: 1) use s3://bucket/prefix with letters, digits, . _ - / only (recommended); 2) use a local directory")
	}
	if prefix != "" {
		prefix += "/"
	}
	if o.Endpoint != "" {
		u, err := url.Parse(o.Endpoint)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || strings.ContainsAny(o.Endpoint, "?#") {
			return nil, fmt.Errorf("bad S3 endpoint; options: 1) use https://host[:port] without credentials, query or fragment (recommended); 2) omit it for AWS")
		}
		if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
			if !o.AllowHTTP {
				return nil, fmt.Errorf("refusing plain http:// S3 endpoint: backups are not encrypted, so file contents and the hub database would cross the network in the clear. Options: 1) use an https:// endpoint (recommended); 2) on a network you trust, opt in with --s3-allow-http (serve: --backup-s3-allow-http)")
			}
			if o.Warn != nil {
				o.Warn("⚠️  plain HTTP S3 endpoint: backup contents travel unencrypted. Options: 1) switch to https (recommended); 2) keep this traffic on a private network")
			}
		}
	}
	return &s3Dest{
		spec: spec, endpoint: o.Endpoint, bucket: bucket, prefix: prefix, notify: o.Warn,
		signer: v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }),
		client: &http.Client{},
	}, nil
}

func loopbackHost(h string) bool {
	ip := net.ParseIP(h)
	return h == "localhost" || (ip != nil && ip.IsLoopback())
}

func errNoCredentials(err error) error {
	return fmt.Errorf("no S3 credentials (%v); options: 1) set AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY (recommended); 2) use the shared AWS config with AWS_PROFILE; 3) back up to a local directory", err)
}

func (s *s3Dest) String() string { return s.spec }

func (s *s3Dest) warn(msg string) {
	if s.notify != nil {
		s.notify(msg)
	}
}

// setup resolves region and credentials; a failure is retried on the next call.
func (s *s3Dest) setup(ctx context.Context) (base, region string, creds aws.Credentials, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, configTimeout)
	defer cancel()
	if s.creds == nil {
		cfg, err := config.LoadDefaultConfig(ctx)
		if err != nil {
			return "", "", creds, fmt.Errorf("load AWS configuration: %w", err)
		}
		if cfg.Credentials == nil {
			return "", "", creds, errNoCredentials(nil)
		}
		if _, err := cfg.Credentials.Retrieve(ctx); err != nil {
			return "", "", creds, errNoCredentials(err)
		}
		s.region = cfg.Region
		if s.region == "" {
			s.region = "us-east-1" // R2 treats it as "auto"
		}
		endpoint := s.endpoint
		if endpoint == "" {
			endpoint = "https://s3." + s.region + ".amazonaws.com"
		}
		s.base = strings.TrimSuffix(endpoint, "/")
		s.creds = cfg.Credentials
	}
	creds, err = s.creds.Retrieve(ctx)
	if err != nil {
		return "", "", creds, errNoCredentials(err)
	}
	return s.base, s.region, creds, nil
}

// do sends one signed request and hands a successful response body to read.
func (s *s3Dest) do(ctx context.Context, method, key string, query url.Values, body io.Reader, size int64, payload string, read func(io.Reader) error) error {
	base, region, creds, err := s.setup(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	target := base + "/" + s.bucket
	if key != "" {
		if !s3Safe.MatchString(key) || !validRel(key) {
			return fmt.Errorf("unsafe object key %q", key)
		}
		target += "/" + key
	}
	if query != nil {
		target += "?" + query.Encode()
	}
	if size == 0 {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("X-Amz-Content-Sha256", payload)
	if err := s.signer.SignHTTP(ctx, creds, req, payload, "s3", region, time.Now()); err != nil {
		return fmt.Errorf("sign S3 request: %w", err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("S3 %s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		var e struct{ Code, Message string }
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = xml.Unmarshal(b, &e)
		if resp.StatusCode == http.StatusNotFound && e.Code != "NoSuchBucket" && method == http.MethodGet && key != "" {
			return ErrNotFound
		}
		if resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("S3 %s %s: %w (%s %s); options: 1) check the key's permissions on the bucket (recommended); 2) check AWS_REGION and the endpoint", method, key, ErrDenied, e.Code, e.Message)
		}
		return fmt.Errorf("S3 %s %s: HTTP %d %s %s; options: 1) check the bucket, region (AWS_REGION) and endpoint (recommended); 2) check the key's permissions; 3) back up to a local directory", method, key, resp.StatusCode, e.Code, e.Message)
	}
	if read == nil {
		return nil
	}
	return read(resp.Body)
}

// emptySHA256 is the payload hash of a request with no body.
var emptySHA256 = sha(nil)

func (s *s3Dest) List(ctx context.Context, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	err := s.each(ctx, prefix, func(key string, size int64, _ time.Time) { out[key] = size })
	return out, err
}

func (s *s3Dest) ListTimes(ctx context.Context, prefix string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	err := s.each(ctx, prefix, func(key string, _ int64, mod time.Time) { out[key] = mod })
	return out, err
}

func (s *s3Dest) each(ctx context.Context, prefix string, fn func(string, int64, time.Time)) error {
	token := ""
	for {
		q := url.Values{"list-type": {"2"}, "prefix": {s.prefix + prefix}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		var page struct {
			Contents []struct {
				Key          string
				Size         int64
				LastModified string
			}
			IsTruncated           bool
			NextContinuationToken string
		}
		err := s.do(ctx, http.MethodGet, "", q, nil, 0, emptySHA256, func(r io.Reader) error {
			if err := xml.NewDecoder(r).Decode(&page); err != nil {
				return fmt.Errorf("S3 list: bad response: %w", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, o := range page.Contents {
			mod, err := time.Parse(time.RFC3339, o.LastModified)
			if err != nil {
				mod = time.Now() // unknown age counts as new, so it is not deleted
			}
			fn(strings.TrimPrefix(o.Key, s.prefix), o.Size, mod)
		}
		if !page.IsTruncated {
			return nil
		}
		if page.NextContinuationToken == "" || page.NextContinuationToken == token {
			return fmt.Errorf("S3 list: truncated page without a new continuation token")
		}
		token = page.NextContinuationToken
	}
}

func (s *s3Dest) Get(ctx context.Context, key string) (b []byte, err error) {
	err = s.do(ctx, http.MethodGet, s.prefix+key, nil, nil, 0, emptySHA256, func(r io.Reader) error {
		b, err = io.ReadAll(r)
		return err
	})
	return b, err
}

func (s *s3Dest) GetFile(ctx context.Context, key, dst string) error {
	return s.do(ctx, http.MethodGet, s.prefix+key, nil, nil, 0, emptySHA256, func(r io.Reader) error {
		return writeAtomic(dst, r)
	})
}

func (s *s3Dest) Put(ctx context.Context, key string, data []byte) error {
	return s.do(ctx, http.MethodPut, s.prefix+key, nil, bytes.NewReader(data), int64(len(data)), sha(data), nil)
}

// PutFile uploads in one request (S3 limits that to 5 GiB), reading the file
// twice: once to sign it, once to send it.
func (s *s3Dest) PutFile(ctx context.Context, key, src string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	size, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return s.do(ctx, http.MethodPut, s.prefix+key, nil, io.NopCloser(f), size, hex.EncodeToString(h.Sum(nil)), nil)
}

func (s *s3Dest) Delete(ctx context.Context, key string) error {
	return s.do(ctx, http.MethodDelete, s.prefix+key, nil, nil, 0, emptySHA256, nil)
}
