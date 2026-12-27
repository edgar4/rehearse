// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
)

func TestBackupFromAnObjectStore(t *testing.T) {
	b, err := fixture.Archive(fixture.Default)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	taken := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("ETag", `"one"`)
		w.Header().Set("X-Amz-Meta-Sha256", hex.EncodeToString(sum[:]))
		w.Header().Set("X-Amz-Meta-Recovered-At", taken)
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(b)))
	}))
	defer srv.Close()
	s := setup(t, fixture.Default, time.Now(), "adapter: filesystem", "adapter: s3",
		"path: fixtures/backup.tar.gz", "endpoint: "+srv.URL, "metadata: fixtures/backup.metadata.json", "bucket: backups\n        key: daily.tar.gz\n        credential: reader")
	const canary = "canary-secret-value"
	s.write("key.json", []byte(`{"accessKeyId": "id", "secretAccessKey": "`+canary+`"}`))
	for _, flags := range [][]string{{"--allow-endpoint", srv.URL}, {"--credential", "reader=key.json"}, {"--credential", "reader=key.json", "--allow-endpoint", srv.URL + "0"}} {
		if r, _ := s.run(flags...); r.exit != 5 {
			t.Errorf("%v: %+v", flags, r)
		}
	}
	if requests.Load() != 0 {
		t.Error("an unapproved run contacted the server")
	}
	approved := []string{"--credential", "reader=key.json", "--allow-endpoint", srv.URL}
	r, rep := s.run(approved...)
	if r.exit != 0 || rep.RecoveryPoints[0].SHA256 == nil {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	filepath.WalkDir(filepath.Join(s.dir, "state"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if content, _ := os.ReadFile(path); strings.Contains(string(content), canary) {
				t.Errorf("the secret is in %s", path)
			}
		}
		return nil
	})
	if strings.Contains(r.stdout+r.stderr, canary) {
		t.Error("the secret was printed")
	}
	if os.PathSeparator == '/' {
		if err := os.Chmod(filepath.Join(s.dir, "key.json"), 0o644); err != nil {
			t.Fatal(err)
		}
		if r, _ := s.run(approved...); r.exit != 5 {
			t.Errorf("a credential that others can read: %+v", r)
		}
	}
}
