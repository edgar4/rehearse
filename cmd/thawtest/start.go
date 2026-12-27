// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"compress/gzip"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edgar4/thawtest/examples"
	"github.com/edgar4/thawtest/internal/dump"
	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

//go:embed template.yaml
var template string

//go:embed database.yaml
var databaseTemplate string

const busybox = "busybox@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028"

type serverImage struct {
	upTo [2]int // the newest version whose dumps it restores
	name string
}

// serverImages are the official images, from old to new.
var serverImages = map[string][]serverImage{
	dump.PostgreSQL: {
		{[2]int{14, 99}, "postgres@sha256:e7d9e6aac7fe3232f7661da103aebc0ce38b04105b46af5e9edd5ef6bc343f20"},
		{[2]int{15, 99}, "postgres@sha256:9b8a3e9df409af98166c2faa940273f65a7a09fe4d5639c12027106aaaf3f8c1"},
		{[2]int{16, 99}, "postgres@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93"},
		{[2]int{17, 99}, "postgres@sha256:84962f84a57fd2e6333de040999ad81cb6497e10bbf428579955fec06c5db325"},
		{[2]int{18, 99}, "postgres@sha256:8b91ad9fee480dd9c050dd82285299bd6922db2a7cf19afb00fdb936ec561ce5"},
		{[2]int{19, 99}, "postgres@sha256:6b82e2d3451fb17269ec8993e3aaad8e02f8d729c8c207a0a3cb83a3e938b6b8"},
	},
	dump.MySQL: {
		{[2]int{8, 0}, "mysql@sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b"},
		{[2]int{8, 4}, "mysql@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea"},
		{[2]int{9, 99}, "mysql@sha256:5f4a2cb7e07ec00c119d129fea05b4f6013017ff1967eec9754c33dbb076be96"},
	},
	dump.MariaDB: {
		{[2]int{10, 11}, "mariadb@sha256:c337adf7a93246ddfda55015e45c8c7a0c7cb04674e4fcde7f8c471dd4f1cf71"},
		{[2]int{11, 4}, "mariadb@sha256:a106fece95d9c406df814614fb6c7922df0687a04b38810c794223e12758eca0"},
		{[2]int{11, 8}, "mariadb@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8"},
		{[2]int{12, 99}, "mariadb@sha256:b34e1f2b9d369e43e98f3345357ad009bbbe05ccba97c83f1ee616b6f614d021"},
	},
}

const demoDir = "thawtest-demo"

func (c *cli) demo(args []string) error {
	var stateDir string
	if _, err := c.parse("demo", args, 0, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir) }); err != nil {
		return err
	}
	backups, plan := demoDir+"/fixtures", demoDir+"/"+defaultPlanFile
	again := "thawtest run -f " + plan + " --allow-source-root " + backups
	if err := os.Mkdir(demoDir, 0o755); errors.Is(err, fs.ErrExist) {
		return usageError(fmt.Sprintf("the folder %s already exists; delete it, or try: %s", demoDir, again))
	} else if err != nil {
		return spec.NewError(spec.CodeConfigInvalid, "the folder "+demoDir+" cannot be created here")
	}
	b, err := fixture.Archive(fixture.Default)
	if err == nil {
		err = errors.Join(fixture.Write(backups, "backup", b, time.Now()), os.WriteFile(plan, examples.Filesystem, 0o644))
	}
	if err != nil {
		return spec.NewError(spec.CodeConfigInvalid, "the folder "+demoDir+" cannot be written")
	}
	fmt.Fprintf(c.stdout, "Created %s with a small backup and a plan. Now running:\n\n  %s\n\n", demoDir, again)
	quiet := &cli{c.stdout, io.Discard}
	if err := quiet.run([]string{"-f", plan, "--allow-source-root", backups, "--state-dir", stateDir}); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "\nThe backup was restored, checked and removed again. The plan is in %s.\nFor your own backup: thawtest init --backup FILE\n", plan)
	return nil
}

func (c *cli) init(args []string) error {
	file, backup, force := "", "", false
	if _, err := c.parse("init", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		fs.StringVar(&backup, "backup", "", "write the plan for this `file`: a tar.gz archive, or a dump of PostgreSQL, MySQL or MariaDB")
		fs.BoolVar(&force, "force", false, "replace an existing file")
	}); err != nil {
		return err
	}
	plan, approve := template, "FOLDER"
	var images []string
	if backup != "" {
		var err error
		if plan, images, err = planFor(backup, file); err != nil {
			return err
		}
		approve = filepath.Dir(backup)
		if strings.Contains(approve, " ") {
			approve = strconv.Quote(approve)
		}
	}
	mode := os.O_CREATE | os.O_WRONLY | os.O_EXCL
	if force {
		mode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(file, mode, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return usageError(fmt.Sprintf("%q already exists; use --force to replace it", file))
	}
	if err == nil {
		_, err = f.WriteString(plan)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		return spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf("%q cannot be written", file))
	}
	run := "thawtest run"
	if file != defaultPlanFile {
		run += " -f " + file
	}
	if len(images) > 0 {
		fmt.Fprintf(c.stdout, "Created %s. It checks that one table has rows; add the data that matters to you.\n\nFetch what it starts, once:\n\n", file)
		approve += " --dedicated-host"
		for _, image := range images {
			fmt.Fprintf(c.stdout, "  docker pull %s\n", image)
			approve += " --trust-image " + image
		}
		fmt.Fprintf(c.stdout, "\nThen try:\n\n  %s --allow-source-root %s\n\nThe flags approve the only folder that the run may read backups from and the images that it may start.\n--dedicated-host confirms that this machine is set aside for such tests, because containers share its kernel.\n", run, approve)
		return nil
	}
	if backup == "" {
		fmt.Fprintf(c.stdout, "Created %s. Fill in your backup and what to check, then try:\n", file)
	} else {
		fmt.Fprintf(c.stdout, "Created %s. It checks one file of the backup; add the files that matter to you. Then try:\n", file)
	}
	fmt.Fprintf(c.stdout, "\n  %s --allow-source-root %s\n\nThat flag approves the only folder that the run may read backups from.\n", run, approve)
	return nil
}

// planFor also returns the images that the plan starts.
func planFor(backup, planFile string) (string, []string, error) {
	f, err := os.Open(backup)
	if err != nil {
		return "", nil, usageError(fmt.Sprintf("the backup %q cannot be opened", backup))
	}
	defer f.Close()
	d, err := dump.Inspect(f)
	if err != nil && err != dump.ErrNoDump {
		return "", nil, usageError(fmt.Sprintf("%q: %v", backup, err))
	}
	first := ""
	if d == nil {
		if first, err = firstFile(backup); err != nil {
			return "", nil, err
		}
	}
	path := backup
	if !filepath.IsAbs(path) {
		if path, err = filepath.Rel(filepath.Dir(planFile), path); err != nil {
			return "", nil, usageError("give --backup as an absolute path")
		}
	}
	path = strconv.Quote(filepath.ToSlash(path))
	if d != nil {
		info, err := f.Stat()
		if err != nil {
			return "", nil, usageError(fmt.Sprintf("the backup %q cannot be read", backup))
		}
		return databasePlan(d, path, info.Size())
	}
	return strings.NewReplacer(
		"path: backups/backup.tar.gz", "path: "+path,
		"path: restored/important.txt", "path: "+strconv.Quote("restored/"+first),
	).Replace(template), nil, nil
}

func databasePlan(d *dump.Dump, path string, size int64) (string, []string, error) {
	known := serverImages[d.System]
	i := slices.IndexFunc(known, func(s serverImage) bool { return slices.Compare(d.Version[:], s.upTo[:]) <= 0 })
	if i < 0 {
		return "", nil, usageError(fmt.Sprintf("the dump is from %s %d, which is newer than this version of Thawtest knows", d.System, d.Version[0]))
	}
	image := known[i].name
	restore, query, yes := "mysql.restore", "mysql.query", "1"
	connect := `[bash, -c, "</dev/tcp/db/3306"]`
	images := []string{image, busybox}
	if d.System == dump.PostgreSQL {
		// Its image is based on Alpine Linux and has what the probe needs.
		restore, query, yes, images = "postgres.restore", "sql.query", "t", images[:1]
		connect = "[pg_isready, --quiet, --host, db]"
	}
	selection := "SELECT count(*) > 0 FROM " + d.Table
	if d.Table == "" {
		selection = "SELECT count(*) > 0 FROM pg_class WHERE relkind = 'r' AND relnamespace::regnamespace::text NOT IN ('pg_catalog', 'information_schema') AND pg_relation_size(oid) > 0"
	}
	storage := min(10<<30*(1+size>>30), 1<<40) // the most that a plan allows
	return strings.NewReplacer(
		"PATH", path, "PROBE", images[len(images)-1], "RESTORE", restore, "IMAGE", image, "FORMAT", d.Format,
		"STORAGE", strconv.FormatInt(storage, 10), "QUERY", query, "SELECTION", strconv.Quote(selection), "TRUE", yes, "CONNECT", connect,
		"LIMIT", strconv.FormatInt(2*storage, 10),
	).Replace(databaseTemplate), images, nil
}

func firstFile(archive string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", usageError(fmt.Sprintf("the backup %q cannot be opened", archive))
	}
	defer f.Close()
	unusable := usageError(fmt.Sprintf("%q is neither a tar.gz file that contains files nor a dump of PostgreSQL, MySQL or MariaDB", archive))
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", unusable
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err != nil {
			return "", unusable
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeReg && sdk.CheckPath(name) == nil && !strings.HasPrefix(path.Base(name), "._") {
			return name, nil
		}
	}
}
