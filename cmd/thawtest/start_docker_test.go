// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/dump"
	"github.com/edgar4/thawtest/pkg/spec"
)

// TestApplicationFromInit lets every image that init can choose make a dump
// and restores it with the plan that init writes and the flags that plan lists.
func TestApplicationFromInit(t *testing.T) {
	needDocker(t)
	const (
		fillPostgres = `CREATE EXTENSION IF NOT EXISTS "uuid-ossp"; CREATE ROLE shop; CREATE ROLE "Read Only"; CREATE TABLE "Orders" (id int PRIMARY KEY, note text); INSERT INTO "Orders" VALUES (1, 'synthetic');
			ALTER TABLE "Orders" OWNER TO shop; GRANT SELECT ON "Orders" TO "Read Only"; ALTER TABLE "Orders" ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON "Orders" TO shop USING (true)`
		fillMySQL = "CREATE TABLE `Order Lines` (id int PRIMARY KEY, note text); INSERT INTO `Order Lines` VALUES (1, 'synthetic')"
		client    = `$(command -v mariadb || command -v mysql) -uroot app -e "$0"`
		dumper    = `$(command -v mariadb-dump || command -v mysqldump) -uroot "$@"`
	)
	type choice struct {
		system, fill string
		images       []serverImage
	}
	var choices []choice
	for system, images := range serverImages {
		choices = append(choices, choice{system, "", images})
	}
	for _, x := range extensionImages {
		fill := ""
		for _, name := range x.extensions {
			fill += "; CREATE EXTENSION IF NOT EXISTS " + name + " CASCADE"
		}
		choices = append(choices, choice{dump.PostgreSQL, fill, x.images})
	}
	for _, x := range choices {
		system, images := x.system, x.images
		ready, fill := []string{"bash", "-c", "</dev/tcp/127.0.0.1/3306"}, []string{"sh", "-c", client, fillMySQL}
		dumps := map[string][]string{"table.sql": {"sh", "-c", dumper, "-", "app"}, "database.sql": {"sh", "-c", dumper, "-", "--databases", "app"}}
		if system == dump.PostgreSQL {
			ready, fill = []string{"pg_isready", "-h", "127.0.0.1"}, []string{"psql", "-U", "postgres", "-v", "ON_ERROR_STOP=1", "-c", fillPostgres + x.fill}
			dumps = map[string][]string{"plain.sql": {"pg_dump", "-U", "postgres"}, "custom.dump": {"pg_dump", "-U", "postgres", "-Fc"}}
		}
		for _, image := range images {
			t.Run(image.name[:strings.Index(image.name, "@")+15], func(t *testing.T) {
				t.Parallel()
				if strings.HasPrefix(image.name, "postgis/") && runtime.GOARCH != "amd64" {
					t.Skip("the image exists only for amd64")
				}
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
					var flags []string
					for line := range strings.Lines(s.exec("plan").stdout) {
						if flag, ok := strings.CutPrefix(line, "needs "); ok {
							flags = append(flags, strings.Fields(flag)...)
						}
					}
					if r.exit != 0 || !slices.Contains(flags, image.name) {
						t.Fatalf("%s: %+v, %q", name, r, flags)
					}
					r, rep := s.run(flags...)
					if r.exit != 0 || len(rep.Checks) != 1 || rep.Scope != spec.ScopeData || rep.Cleanup.Status != spec.CleanupCompleted {
						t.Errorf("%s: exit %d\n%s\n%s", name, r.exit, r.stdout, r.stderr)
					}
				}
			})
		}
	}
}
