// SPDX-License-Identifier: Apache-2.0

//go:build unix

package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/edgar4/rehearse/internal/fixture"
)

const maxMemory = 128 << 20

func BenchmarkRestore(b *testing.B) {
	for _, size := range []int64{100_000_000, 1_000_000_000} {
		b.Run(fmt.Sprintf("%dMB", size/1_000_000), func(b *testing.B) {
			cold := os.Getenv("REHEARSE_BENCH_COLD") == "1"
			archive := filepath.Join(b.TempDir(), "backup.tar.gz")
			digest := writeLargeArchive(b, archive, size)
			s := setup(b, fixture.Default, time.Now(), "        metadata: fixtures/backup.metadata.json\n", "", "    rpo: 24h\n", "",
				"maxBytes: 10485760", "maxBytes: 4000000000", "bc44b570a15c7ef06bee27f237b32a74350a8c0367e2fd1245d6a6cb20661321", digest)
			if err := os.Rename(archive, filepath.Join(s.dir, "fixtures", "backup.tar.gz")); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(size)
			var peak int64
			for b.Loop() {
				if cold {
					b.StopTimer()
					if out, err := exec.Command("sudo", "-n", "sh", "-c", "sync; echo 3 > /proc/sys/vm/drop_caches").CombinedOutput(); err != nil {
						b.Fatalf("%v\n%s", err, out)
					}
					b.StartTimer()
				}
				cmd := exec.Command(binary, "run", "--allow-source-root", "fixtures", "--state-dir", "state")
				cmd.Dir = s.dir
				if out, err := cmd.CombinedOutput(); err != nil {
					b.Fatalf("%v\n%s", err, out)
				}
				used := int64(cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss)
				if runtime.GOOS != "darwin" {
					used <<= 10
				}
				peak = max(peak, used)
			}
			b.ReportMetric(float64(peak)/(1<<20), "peak-MiB")
			if peak > maxMemory {
				b.Errorf("the run used %d MiB of memory, want at most %d", peak>>20, maxMemory>>20)
			}
		})
	}
}

func writeLargeArchive(b *testing.B, path string, size int64) string {
	b.Helper()
	f, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	if err != nil {
		b.Fatal(err)
	}
	tw := tar.NewWriter(gz)
	h := sha256.New()
	items := fixture.Default[0]
	err = tw.WriteHeader(&tar.Header{Name: items.Name, Size: int64(len(items.Content)), Mode: 0o600})
	if err == nil {
		_, err = io.WriteString(tw, items.Content)
	}
	if err == nil {
		err = tw.WriteHeader(&tar.Header{Name: "ready.txt", Size: size, Mode: 0o600})
	}
	if err == nil {
		_, err = io.CopyN(io.MultiWriter(tw, h), rand.NewChaCha8([32]byte{}), size)
	}
	if err := errors.Join(err, tw.Close(), gz.Close()); err != nil {
		b.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
