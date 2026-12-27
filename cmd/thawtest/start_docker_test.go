// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/dump"
	"github.com/edgar4/thawtest/pkg/spec"
)

// TestApplicationFromInit lets every image that init can choose make a dump
// and restores it with the plan and the command that init gives.
func TestApplicationFromInit(t *testing.T) {
	needDocker(t)
	const (
		fillPostgres = `CREATE ROLE shop; CREATE ROLE "Read Only"; CREATE TABLE "Orders" (id int PRIMARY KEY, note text); INSERT INTO "Orders" VALUES (1, 'synthetic');
			ALTER TABLE "Orders" OWNER TO shop; GRANT SELECT ON "Orders" TO "Read Only"; ALTER TABLE "Orders" ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON "Orders" TO shop USING (true)`
		fillMySQL = "CREATE TABLE `Order Lines` (id int PRIMARY KEY, note text); INSERT INTO `Order Lines` VALUES (1, 'synthetic')"
		client    = `$(command -v mariadb || command -v mysql) -uroot app -e "$0"`
		dumper    = `$(command -v mariadb-dump || command -v mysqldump) -uroot "$@"`
	)
	for system, images := range serverImages {
		ready, fill := []string{"bash", "-c", "</dev/tcp/127.0.0.1/3306"}, []string{"sh", "-c", client, fillMySQL}
		dumps := map[string][]string{"table.sql": {"sh", "-c", dumper, "-", "app"}, "database.sql": {"sh", "-c", dumper, "-", "--databases", "app"}}
		if system == dump.PostgreSQL {
			ready, fill = []string{"pg_isready", "-h", "127.0.0.1"}, []string{"psql", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-c", fillPostgres}
			dumps = map[string][]string{"plain.sql": {"pg_dump", "-U", "postgres"}, "custom.dump": {"pg_dump", "-U", "postgres", "-Fc"}}
		}
		for _, image := range images {
			t.Run(image.name[:strings.Index(image.name, "@")+15], func(t *testing.T) {
				t.Parallel()
				needImages(t, image.name, busybox)
				server := containers(t, "run", "--detach", "--rm", "--env", "POSTGRES_HOST_AUTH_METHOD=trust", "--env", "MYSQL_ALLOW_EMPTY_PASSWORD=yes", "--env", "MYSQL_DATABASE=app", image.name)
				stop := func() { exec.Command("docker", "rm", "--force", "--volumes", server).Run() }
				t.Cleanup(stop)
				in := func(command []string) *exec.Cmd {
					return exec.Command("docker", slices.Concat([]string{"exec", server}, command)...)
				}
				for end := time.Now().Add(2 * time.Minute); in(ready).Run() != nil; time.Sleep(time.Second) {
					if time.Now().After(end) {
						t.Fatal("the server did not start")
					}
				}
				if out, err := in(fill).CombinedOutput(); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				s := site{t, t.TempDir()}
				if err := os.Mkdir(filepath.Join(s.dir, "fixtures"), 0o700); err != nil {
					t.Fatal(err)
				}
				for name, command := range dumps {
					b, err := in(command).Output()
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					s.write(name, b)
				}
				stop()
				for name := range dumps {
					r := s.exec("init", "--force", "--backup", name)
					_, command, ok := strings.Cut(r.stdout, "  thawtest run ")
					command, _, _ = strings.Cut(command, "\n")
					if !ok || !strings.Contains(command, image.name) {
						t.Fatalf("%s: %+v", name, r)
					}
					r, rep := s.run(strings.Fields(command)...)
					if r.exit != 0 || len(rep.Checks) != 2 || rep.Cleanup.Status != spec.CleanupCompleted {
						t.Errorf("%s: exit %d\n%s\n%s", name, r.exit, r.stdout, r.stderr)
					}
				}
			})
		}
	}
}
