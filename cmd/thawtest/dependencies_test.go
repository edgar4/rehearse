// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	mariadbImage  = "mariadb@sha256:03a03a6817bb9eaa21e5aed1b734d432ec3f80021f5a2de1795475f158217545"
	postgresImage = "postgres@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325" // 17-alpine
	mysqlImage    = "mysql@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea"    // 8.4
)

// needImages skips on a developer's machine what CI has fetched before.
func needImages(t *testing.T, images ...string) {
	t.Helper()
	needDocker(t)
	for _, image := range images {
		if exec.Command("docker", "image", "inspect", image).Run() != nil {
			if os.Getenv("CI") != "" {
				t.Fatalf("%s was not fetched", image)
			}
			t.Skip("needs the image " + image)
		}
	}
}

// containerPlan is a site with one backup and a plan with these steps and
// checks, in short YAML. It returns the approvals for its images.
func containerPlan(t *testing.T, backup []byte, body string, images ...string) (site, []string) {
	t.Helper()
	needImages(t, append(images, redisImage)...)
	s := site{t, t.TempDir()}
	if err := os.Mkdir(filepath.Join(s.dir, "fixtures"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.write("fixtures/backup", backup)
	s.write("thawtest.yaml", []byte(`apiVersion: thawtest/v1alpha2
kind: RecoveryPlan
metadata: {name: small}
spec:
  scope: application
  sources: [{id: backup, adapter: filesystem, config: {path: fixtures/backup}}]
  environment: {adapter: docker.isolated, config: {probeImage: `+redisImage+`}}
`+strings.ReplaceAll(body, "REDIS", redisImage)+`
  policies: {workload: trusted-workload, productionAccess: deny, requiredCapabilities: [network.egress-deny], maxDuration: 5m, maxBytes: 1073741824, maxFiles: 100, maxParallel: 4}
  cleanup: {strategy: always}
`))
	flags := []string{"--dedicated-host", "--trust-image", redisImage}
	for _, image := range images {
		flags = append(flags, "--trust-image", image)
	}
	return s, flags
}

func stepByID(rep spec.Report, id string) spec.TaskResult {
	for _, x := range rep.Steps {
		if x.ID == id {
			return x
		}
	}
	return spec.TaskResult{}
}

func zipped(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write([]byte(text))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestApplicationMySQL(t *testing.T) {
	for name, image := range map[string]string{"mariadb": mariadbImage, "mysql": mysqlImage} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := `
  steps:
    - {id: db, adapter: mysql.restore, config: {image: ` + image + `, service: db, database: app, source: backup, format: sql.gz, storage: disk}}
  checks:
    - {id: count, adapter: mysql.query, config: {service: db, database: app, query: "SELECT count(*) FROM products;", expected: "2"}}
    - {id: write, adapter: mysql.query, required: false, config: {service: db, database: app, query: "DELETE FROM products", expected: ""}}
    - {id: still, adapter: container.check, dependsOn: [db], config: {service: db, command: [sh, -c, 'c=$(command -v mariadb || command -v mysql); "$c" --user=root --skip-column-names --batch app --execute="SELECT name FROM products WHERE id = 2"'], expected: Synthetic chair}}`
			s, flags := containerPlan(t, zipped(t, fixture.Catalog), body, image)
			r, rep := s.run(flags...)
			if r.exit != 0 || checkByID(rep, "write").Status != spec.StatusFailed {
				t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
			}
			if left := owned(t, rep.RunID); left != "" {
				t.Errorf("left behind: %s", left)
			}
			s.write("fixtures/backup", zipped(t, fixture.Catalog+"INSERT INTO products VALUES (3, 'cut o"))
			if r, rep = s.run(flags...); r.exit != 1 || stepByID(rep, "db").Code != spec.CodeIntegrityMismatch {
				t.Errorf("a damaged dump: exit %d\n%s", r.exit, r.stdout)
			}
		})
	}
}

func TestApplicationPostgresOnDisk(t *testing.T) {
	s, flags := containerPlan(t, []byte("CREATE TABLE t (n int); INSERT INTO t SELECT generate_series(1, 200000);"), `
  steps:
    - {id: db, adapter: postgres.restore, config: {image: `+postgresImage+`, service: db, database: app, source: backup, format: sql, storage: disk}}
  checks:
    - {id: count, adapter: sql.query, config: {service: db, database: app, query: SELECT count(*) FROM t, expected: "200000"}}
    - {id: x, adapter: container.check, config: {service: db, command: ["true"], expected: ""}}`, postgresImage)
	r, rep := s.run(flags...)
	if r.exit != 0 || owned(t, rep.RunID) != "" {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
}

func TestApplicationThatFillsItsDiskIsStopped(t *testing.T) {
	// The service has the name that helpers once had. The table is larger than the space, and grows inside the server.
	dump := "CREATE TABLE big (b LONGBLOB);\n" + strings.Repeat("INSERT INTO big VALUES (REPEAT('x', 1000000));\n", 5000)
	s, flags := containerPlan(t, zipped(t, dump), `
  steps:
    - {id: db, adapter: mysql.restore, config: {image: `+mariadbImage+`, service: files-1, database: app, source: backup, format: sql.gz, storage: disk, storageBytes: 268435456}}
  checks:
    - {id: x, adapter: container.check, config: {service: files-1, command: ["true"], expected: ""}}`, mariadbImage)
	r, rep := s.run(flags...)
	if r.exit != 3 || stepByID(rep, "db").Code != spec.CodeLimitExceeded {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left := owned(t, rep.RunID); left != "" {
		t.Errorf("left behind: %s", left)
	}
}

func TestApplicationStandInAndCommands(t *testing.T) {
	const serve = `[sh, -c, 'sleep 1; while true; do printf "HTTP/1.0 200 OK\r\n\r\nup" | nc -l -p 8080; done']`
	s, flags := containerPlan(t, []byte("SET greeting hello\n"), `
  steps:
    - {id: mail, adapter: container.start, config: {image: REDIS, service: mail, user: redis, port: 8080, readyPath: /, aliases: [mail.example.com, mail-2.example.com], command: `+serve+`}}
    - {id: cache, adapter: container.start, config: {image: REDIS, service: cache, user: "redis:redis", port: 6379, command: [redis-server, --save, "", --protected-mode, "no"]}}
    - {id: fill, adapter: container.exec, dependsOn: [cache], config: {service: cache, command: [redis-cli, -e], source: backup}}
    - {id: dump, adapter: container.exec, dependsOn: [filled], config: {service: cache, command: [sh, -c, 'echo "$A$(id -un)"'], env: {A: user-}, output: out/user.txt}}
  checks:
    - {id: filled, adapter: container.check, dependsOn: [fill], config: {service: cache, command: [redis-cli, -h, cache, get, greeting], expected: hello}}
    - {id: user, adapter: file.sha256, config: {path: out/user.txt, expected: fff081fad59d064a7e6337e7a4ed9fad3f6260143bc396357a18fa0568831b36}}
    - {id: alias, adapter: container.check, config: {service: cache, command: [wget, -q, -O, "-", "http://mail-2.example.com:8080/"], expected: up}}
  externalDependencies: [{name: mail.example.com, step: mail}]`)
	r, rep := s.run(flags...)
	if r.exit != 0 {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	s.write("thawtest.yaml", bytes.Replace(read(t, filepath.Join(s.dir, "thawtest.yaml")), []byte("[redis-cli, -e], source"), []byte("[redis-cli, -e, NOSUCHCOMMAND], source"), 1))
	if r, rep = s.run(flags...); r.exit != 3 || stepByID(rep, "fill").Code != spec.CodeAdapterError || stepByID(rep, "dump").Status != spec.StatusSkipped {
		t.Errorf("a failing command: exit %d\n%s", r.exit, r.stdout)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestApplicationDependencies(t *testing.T) {
	needDocker(t)
	s := site{t, t.TempDir()}
	if err := fixture.WriteShop(filepath.Join(s.dir, "fixtures"), time.Now()); err != nil {
		t.Fatal(err)
	}
	s.write("thawtest.yaml", read(t, "../../examples/dependencies.yaml"))
	var preview struct{ Images []string }
	if err := json.Unmarshal([]byte(s.exec("plan", "--format", "json").stdout), &preview); err != nil {
		t.Fatal(err)
	}
	needImages(t, preview.Images...)
	flags := []string{"--dedicated-host"}
	for _, image := range preview.Images {
		flags = append(flags, "--trust-image", image)
	}
	r, rep := s.run(flags...)
	if r.exit != 0 || rep.Objectives.RPO.Status != spec.StatusPassed {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left := owned(t, rep.RunID); left != "" {
		t.Errorf("left behind: %s", left)
	}
}
