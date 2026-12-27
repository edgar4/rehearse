// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// S3 reads one object from a server that speaks the S3 protocol. It never
// writes and only contacts the endpoint that the operator approved.
type S3 struct{}

var _ sdk.Source = S3{}

func (S3) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "s3", Kind: sdk.KindSource, Version: version,
		EndpointKeys: []string{"endpoint"}, CredentialKeys: []string{"credential"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {` + s3Properties + `,
				"key": {"type": "string", "minLength": 1, "maxLength": 1024},
				"versionId": {"type": "string", "minLength": 1, "maxLength": 1024},
				"sha256": {"type": "string", "pattern": "^[a-f0-9]{64}$", "description": "expected checksum, if the object does not carry one"}
			},
			"required": ["endpoint", "bucket", "key", "credential"]
		}`),
	}
}

const s3Properties = `
				"endpoint": {"type": "string", "pattern": "^https?://[A-Za-z0-9.:\\[\\]-]+$", "maxLength": 512, "description": "https, or http on this machine"},
				"region": {"type": "string", "pattern": "^[a-z0-9-]{1,64}$", "default": "us-east-1"},
				"bucket": {"type": "string", "pattern": "^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$"},
				"credential": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$", "description": "name of a credential that is supplied with --credential"}`

type s3Config struct {
	Endpoint, Region, Bucket, Key, VersionID, SHA256, Credential string
}

type s3Credential struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
	SessionToken    string `json:"sessionToken"`
}

// s3Version pins what was seen at discovery.
type s3Version struct {
	ETag      string `json:"etag"`
	VersionID string `json:"versionId,omitempty"`
}

var s3Client = &http.Client{
	// A redirect could lead to a server that was not approved.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		DisableCompression: true, DisableKeepAlives: true,
	},
}

func unavailable(message string) error { return spec.NewError(spec.CodeSourceUnavailable, message) }

func (c s3Config) request(ctx context.Context, method string, secret func(string) ([]byte, error), v s3Version) (*http.Response, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "https" && !loopback(u.Hostname()) {
		return nil, spec.NewError(spec.CodePolicyDenied, "the endpoint must use https unless it is on this machine")
	}
	raw, err := secret(c.Credential)
	if err != nil {
		return nil, err
	}
	var cred s3Credential
	if json.Unmarshal(raw, &cred) != nil || cred.AccessKeyID == "" || cred.SecretAccessKey == "" {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the credential file must be JSON with accessKeyId and secretAccessKey")
	}
	u.Path = "/" + c.Bucket + "/" + c.Key
	u.RawPath = "/" + c.Bucket + "/" + awsEscape(c.Key, true)
	if v.VersionID != "" {
		u.RawQuery = "versionId=" + awsEscape(v.VersionID, false)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return nil, unavailable("the request to the backup server cannot be built")
	}
	if v.ETag != "" {
		req.Header.Set("If-Match", v.ETag)
	}
	req.Header.Set("X-Amz-Checksum-Mode", "ENABLED")
	if cred.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", cred.SessionToken)
	}
	sign(req, cred, c.Region, time.Now())
	req.Header.Set("User-Agent", "thawtest")
	res, err := s3Client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, unavailable("the backup server cannot be reached")
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	res.Body.Close()
	switch res.StatusCode {
	case http.StatusPreconditionFailed:
		return nil, spec.NewError(spec.CodeSourceChanged, "the backup changed after it was selected")
	case http.StatusNotFound:
		return nil, unavailable("the backup does not exist on the server")
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, unavailable("the backup server refused access")
	}
	return nil, unavailable(fmt.Sprintf("the backup server answered with status %d", res.StatusCode))
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (S3) Discover(ctx context.Context, req sdk.DiscoverRequest) (sdk.Point, error) {
	var c s3Config
	if err := json.Unmarshal(req.Config, &c); err != nil {
		return sdk.Point{}, err
	}
	res, err := c.request(ctx, http.MethodHead, req.Credential, s3Version{VersionID: c.VersionID})
	if err != nil {
		return sdk.Point{}, err
	}
	res.Body.Close()
	v := s3Version{ETag: res.Header.Get("ETag"), VersionID: cmp.Or(c.VersionID, res.Header.Get("X-Amz-Version-Id"))}
	if v.ETag == "" || strings.HasPrefix(v.ETag, "W/") || res.ContentLength < 0 {
		return sdk.Point{}, unavailable("the backup server does not identify the content of the object")
	}
	if v.VersionID == "null" {
		v.VersionID = ""
	}
	if res.ContentLength > req.MaxBytes {
		return sdk.Point{}, spec.NewError(spec.CodeLimitExceeded, "the backup is larger than maxBytes allows")
	}
	p := sdk.Point{SizeBytes: res.ContentLength, Provenance: "object metadata on the backup server"}
	id := sha256.Sum256([]byte(v.ETag + "\n" + v.VersionID))
	p.ID = "object:" + hex.EncodeToString(id[:16])
	if at := res.Header.Get("X-Amz-Meta-Recovered-At"); at != "" {
		t, err := time.Parse(time.RFC3339, at)
		if err != nil {
			return sdk.Point{}, spec.NewError(spec.CodeAdapterError, "the recovered-at metadata of the object is not an RFC 3339 time")
		}
		t = t.UTC()
		p.RecoveredAt = &t
	}
	if p.ConsistencyGroup = res.Header.Get("X-Amz-Meta-Consistency-Group"); len(p.ConsistencyGroup) > 256 {
		return sdk.Point{}, spec.NewError(spec.CodeAdapterError, "the consistency-group metadata of the object is too long")
	}
	for _, sum := range []string{c.SHA256, res.Header.Get("X-Amz-Meta-Sha256"), fullChecksum(res.Header.Get("X-Amz-Checksum-Sha256"))} {
		if sum == "" {
			continue
		}
		if !hexDigest.MatchString(sum) {
			return sdk.Point{}, spec.NewError(spec.CodeAdapterError, "the sha256 metadata of the object is not a checksum")
		}
		if p.SHA256 != "" && p.SHA256 != sum {
			return sdk.Point{}, spec.NewError(spec.CodeIntegrityMismatch, "the checksums that are known for the object contradict each other")
		}
		p.SHA256 = sum
	}
	b, err := json.Marshal(v)
	p.Locator = string(b)
	return p, err
}

var hexDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// fullChecksum ignores checksums of single parts, which end in a count.
func fullChecksum(s string) string {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return ""
	}
	return hex.EncodeToString(b)
}

func (S3) Fetch(ctx context.Context, req sdk.FetchRequest) error {
	var c s3Config
	var v s3Version
	if err := errors.Join(json.Unmarshal(req.Config, &c), json.Unmarshal([]byte(req.Point.Locator), &v)); err != nil {
		return err
	}
	res, err := c.request(ctx, http.MethodGet, req.Credential, v)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(req.Dest, h), io.LimitReader(res.Body, req.Point.SizeBytes+1))
	if err != nil {
		return readFailure(ctx, err)
	}
	if n != req.Point.SizeBytes || res.Header.Get("ETag") != v.ETag {
		return spec.NewError(spec.CodeSourceChanged, "the backup changed after it was selected")
	}
	if req.Point.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != req.Point.SHA256 {
		return spec.NewError(spec.CodeIntegrityMismatch, "the backup does not match its checksum")
	}
	return nil
}

func awsEscape(s string, path bool) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~", c) >= 0 || path && c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// sign adds an AWS Signature Version 4 for a request without a body.
func sign(req *http.Request, cred s3Credential, region string, now time.Time) {
	stamp := now.UTC().Format("20060102T150405Z")
	day := stamp[:8]
	req.Header.Set("X-Amz-Date", stamp)
	req.Header.Set("X-Amz-Content-Sha256", emptySHA256)
	names := []string{"host"}
	for name := range req.Header {
		names = append(names, strings.ToLower(name))
	}
	slices.Sort(names)
	var headers strings.Builder
	for _, name := range names {
		value := req.Header.Get(name)
		if name == "host" {
			value = req.URL.Host
		}
		headers.WriteString(name + ":" + strings.TrimSpace(value) + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, headers.String(), signed, emptySHA256}, "\n")
	sum := sha256.Sum256([]byte(canonical))
	scope := day + "/" + region + "/s3/aws4_request"
	key := []byte("AWS4" + cred.SecretAccessKey)
	for _, part := range []string{day, region, "s3", "aws4_request", "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(sum[:])} {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(part))
		key = m.Sum(nil)
	}
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+cred.AccessKeyID+"/"+scope+",SignedHeaders="+signed+",Signature="+hex.EncodeToString(key))
}
