// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// The expected value is an example from the public AWS documentation.
func TestSignature(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	sign(req, s3Credential{AccessKeyID: "AKIAIOSFODNN7EXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}, "us-east-1", time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC))
	if got := req.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41") {
		t.Error(got)
	}
}

type fakeS3 struct {
	content, etag, version string
	header                 map[string]string
	status                 int
	change                 bool // replace the object between the two requests
	requests               []string
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests = append(f.requests, r.Method+" "+r.URL.EscapedPath()+"?"+r.URL.RawQuery)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=key/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if f.status != 0 {
		w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
		w.WriteHeader(f.status)
		return
	}
	if m := r.Header.Get("If-Match"); m != "" && m != f.etag {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	w.Header().Set("ETag", f.etag)
	w.Header().Set("X-Amz-Version-Id", f.version)
	for k, v := range f.header {
		w.Header().Set(k, v)
	}
	http.ServeContent(w, r, "", time.Time{}, strings.NewReader(f.content))
	if f.change {
		f.etag = `"new"`
	}
}

func TestS3(t *testing.T) {
	const secret = `{"accessKeyId": "key", "secretAccessKey": "canary-secret"}`
	good := sum([]byte("backup"))
	for name, tt := range map[string]struct {
		server fakeS3
		config string
		secret string
		want   spec.Code
	}{
		"metadata":            {fakeS3{header: map[string]string{"X-Amz-Meta-Sha256": good, "X-Amz-Meta-Recovered-At": "2026-01-02T03:04:05+01:00"}}, "", secret, ""},
		"no checksum":         {fakeS3{}, "", secret, ""},
		"checksum in plan":    {fakeS3{}, `, "sha256": "` + good + `"`, secret, ""},
		"part checksum":       {fakeS3{header: map[string]string{"X-Amz-Checksum-Sha256": "AAAA-2"}}, "", secret, ""},
		"wrong checksum":      {fakeS3{header: map[string]string{"X-Amz-Meta-Sha256": strings.Repeat("0", 64)}}, "", secret, spec.CodeIntegrityMismatch},
		"two checksums":       {fakeS3{header: map[string]string{"X-Amz-Meta-Sha256": strings.Repeat("0", 64)}}, `, "sha256": "` + good + `"`, secret, spec.CodeIntegrityMismatch},
		"bad time":            {fakeS3{header: map[string]string{"X-Amz-Meta-Recovered-At": "yesterday"}}, "", secret, spec.CodeAdapterError},
		"changed":             {fakeS3{change: true}, "", secret, spec.CodeSourceChanged},
		"weak tag":            {fakeS3{etag: `W/"x"`}, "", secret, spec.CodeSourceUnavailable},
		"missing":             {fakeS3{status: 404}, "", secret, spec.CodeSourceUnavailable},
		"redirect":            {fakeS3{status: 307}, "", secret, spec.CodeSourceUnavailable},
		"server error":        {fakeS3{status: 500}, "", secret, spec.CodeSourceUnavailable},
		"wrong key":           {fakeS3{}, "", `{"accessKeyId": "other", "secretAccessKey": "x"}`, spec.CodeSourceUnavailable},
		"incomplete key file": {fakeS3{}, "", `{"accessKeyId": "key"}`, spec.CodeConfigInvalid},
		"too large":           {fakeS3{content: strings.Repeat("x", 101)}, "", secret, spec.CodeLimitExceeded},
	} {
		if tt.server.content == "" {
			tt.server.content = "backup"
		}
		if tt.server.etag == "" {
			tt.server.etag = `"tag"`
		}
		tt.server.version = "v1"
		srv := httptest.NewServer(&tt.server)
		cfg := json.RawMessage(`{"endpoint": "` + srv.URL + `", "region": "eu-central-1", "bucket": "backups", "key": "daily/a b+ü.tar.gz", "credential": "c"` + tt.config + `}`)
		credential := func(string) ([]byte, error) { return []byte(tt.secret), nil }
		var out bytes.Buffer
		p, err := S3{}.Discover(context.Background(), sdk.DiscoverRequest{Config: cfg, Credential: credential, MaxBytes: 100})
		if err == nil {
			err = S3{}.Fetch(context.Background(), sdk.FetchRequest{Config: cfg, Credential: credential, Point: p, Dest: &out})
		}
		srv.Close()
		if spec.CodeOf(err) != tt.want || tt.want == "" && (err != nil || out.String() != "backup") {
			t.Errorf("%s: %v, want %q; content %q", name, err, tt.want, out.String())
		}
		if err != nil && strings.Contains(err.Error(), "canary") {
			t.Errorf("%s: the secret is in the error", name)
		}
		if name == "metadata" {
			if p.RecoveredAt == nil || !p.RecoveredAt.Equal(time.Date(2026, 1, 2, 2, 4, 5, 0, time.UTC)) {
				t.Errorf("time = %v", p.RecoveredAt)
			}
			if got := strings.Join(tt.server.requests, ","); got != "HEAD /backups/daily/a%20b%2B%C3%BC.tar.gz?,GET /backups/daily/a%20b%2B%C3%BC.tar.gz?versionId=v1" {
				t.Errorf("requests = %s", got)
			}
		}
	}
	cfg := json.RawMessage(`{"endpoint": "http://example.com", "bucket": "b", "key": "k", "credential": "c"}`)
	if _, err := (S3{}).Discover(context.Background(), sdk.DiscoverRequest{Config: cfg}); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("plain http: %v", err)
	}
}
