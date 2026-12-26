// SPDX-License-Identifier: Apache-2.0

// Command release builds the files of a release into dist: one archive for
// each platform, a software bill of materials and checksums. It publishes and
// signs nothing. The same commit and Go version give the same files.
//
//	go run ./scripts/release v0.1.0
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const module = "github.com/edgar4/rehearse"

var platforms = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64"}

func main() {
	if err := release(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func command(name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Stderr = os.Stderr
	b, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(b)), nil
}

type file struct {
	name    string
	mode    int64
	content []byte
}

func release(args []string) error {
	if len(args) != 1 || !regexp.MustCompile(`^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$`).MatchString(args[0]) {
		return fmt.Errorf("give one version such as v0.1.0")
	}
	version := args[0]
	if changes, err := command("git", "status", "--porcelain"); err != nil || changes != "" {
		return fmt.Errorf("commit all changes first, so that the release matches a commit: %v\n%s", err, changes)
	}
	seconds, err := command("git", "log", "-1", "--format=%ct")
	if err != nil {
		return err
	}
	n, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return err
	}
	when := time.Unix(n, 0).UTC()
	if _, err := os.Stat("dist"); err == nil {
		return fmt.Errorf("the folder dist exists already; move or remove it first")
	}
	if err := os.Mkdir("dist", 0o755); err != nil {
		return err
	}
	extra := []file{}
	for _, name := range []string{"LICENSE", "README.md"} {
		b, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		extra = append(extra, file{name, 0o644, b})
	}
	var info *buildinfo.BuildInfo
	var sums strings.Builder
	write := func(name string, b []byte) error {
		sum := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(sum[:]), name)
		return os.WriteFile(filepath.Join("dist", name), b, 0o644)
	}
	temp, err := os.MkdirTemp("", "rehearse-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	for i, p := range platforms {
		system, arch, _ := strings.Cut(p, "/")
		binary := "rehearse"
		if system == "windows" {
			binary += ".exe"
		}
		path := filepath.Join(temp, binary)
		c := exec.Command("go", "build", "-trimpath", "-buildvcs=true", "-ldflags", "-s -w -X main.version="+version, "-o", path, "./cmd/rehearse")
		c.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+system, "GOARCH="+arch, "GOFLAGS=")
		c.Stderr = os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("build for %s: %w", p, err)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if i == 0 {
			if info, err = buildinfo.Read(bytes.NewReader(b)); err != nil {
				return err
			}
			notices, err := licenses(info)
			if err != nil {
				return err
			}
			extra = append(extra, file{"THIRD_PARTY_LICENSES", 0o644, notices})
		}
		folder := fmt.Sprintf("rehearse_%s_%s_%s", version[1:], system, arch)
		pack, suffix := tarball, ".tar.gz"
		if system == "windows" {
			pack, suffix = zipped, ".zip"
		}
		archive, err := pack(folder, append([]file{{binary, 0o755, b}}, extra...), when)
		if err != nil {
			return err
		}
		if err := write(folder+suffix, archive); err != nil {
			return err
		}
		fmt.Println("built", folder+suffix)
	}
	bom, err := sbom(info, version, when)
	if err != nil {
		return err
	}
	if err := write("rehearse_"+version[1:]+"_sbom.cdx.json", bom); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join("dist", "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
		return err
	}
	fmt.Println("The files are in dist. Nothing was published or signed.")
	return nil
}

func tarball(folder string, files []file, when time.Time) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	t := tar.NewWriter(z)
	for _, f := range files {
		if err := t.WriteHeader(&tar.Header{Name: folder + "/" + f.name, Mode: f.mode, Size: int64(len(f.content)), ModTime: when, Format: tar.FormatUSTAR}); err != nil {
			return nil, err
		}
		if _, err := t.Write(f.content); err != nil {
			return nil, err
		}
	}
	if err := t.Close(); err != nil {
		return nil, err
	}
	err := z.Close()
	return b.Bytes(), err
}

func zipped(folder string, files []file, when time.Time) ([]byte, error) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range files {
		w, err := z.CreateHeader(&zip.FileHeader{Name: folder + "/" + f.name, Method: zip.Deflate, Modified: when})
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(w, bytes.NewReader(f.content)); err != nil {
			return nil, err
		}
	}
	err := z.Close()
	return b.Bytes(), err
}

// licenses collects the texts that must accompany the compiled dependencies.
func licenses(info *buildinfo.BuildInfo) ([]byte, error) {
	var b bytes.Buffer
	add := func(title, dir string) error {
		found := false
		for _, pattern := range []string{"LICENSE*", "NOTICE*", "COPYING*"} {
			names, err := filepath.Glob(filepath.Join(dir, pattern))
			if err != nil {
				return err
			}
			for _, name := range names {
				text, err := os.ReadFile(name)
				if err != nil {
					return err
				}
				found = found || !strings.HasPrefix(filepath.Base(name), "NOTICE")
				fmt.Fprintf(&b, "==== %s: %s ====\n\n%s\n\n", title, filepath.Base(name), bytes.TrimSpace(text))
			}
		}
		if !found {
			return fmt.Errorf("%s has no license file", title)
		}
		return nil
	}
	root, err := command("go", "env", "GOROOT")
	if err != nil {
		return nil, err
	}
	if err := add("Go standard library "+runtime.Version(), root); err != nil {
		return nil, err
	}
	for _, d := range info.Deps {
		dir, err := command("go", "list", "-m", "-f", "{{.Dir}}", d.Path)
		if err != nil {
			return nil, err
		}
		if err := add(d.Path+" "+d.Version, dir); err != nil {
			return nil, err
		}
	}
	return b.Bytes(), nil
}

// sbom lists what was compiled in, in the CycloneDX format.
func sbom(info *buildinfo.BuildInfo, version string, when time.Time) ([]byte, error) {
	type object = map[string]any
	component := func(kind, path, version string) object {
		purl := "pkg:golang/" + path + "@" + version
		return object{"type": kind, "bom-ref": purl, "name": path, "version": version, "purl": purl}
	}
	main := component("application", module, version)
	parts := []object{component("library", "std", info.GoVersion)}
	for _, d := range info.Deps {
		parts = append(parts, component("library", d.Path, d.Version))
	}
	var refs []any
	for _, p := range parts {
		refs = append(refs, p["bom-ref"])
	}
	if !slices.ContainsFunc(parts, func(p object) bool { return p["name"] == "golang.org/x/sys" }) {
		return nil, fmt.Errorf("the build information has no dependencies")
	}
	return json.MarshalIndent(object{
		"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
		"metadata":     object{"timestamp": when.Format(time.RFC3339), "component": main},
		"components":   parts,
		"dependencies": []object{{"ref": main["bom-ref"], "dependsOn": refs}},
	}, "", "  ")
}
