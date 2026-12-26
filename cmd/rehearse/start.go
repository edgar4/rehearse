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
	"strconv"
	"strings"
	"time"

	"github.com/edgar4/rehearse/examples"
	"github.com/edgar4/rehearse/internal/fixture"
	"github.com/edgar4/rehearse/pkg/sdk"
	"github.com/edgar4/rehearse/pkg/spec"
)

//go:embed template.yaml
var template string

const demoDir = "rehearse-demo"

func (c *cli) demo(args []string) error {
	var stateDir string
	if _, err := c.parse("demo", args, 0, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir) }); err != nil {
		return err
	}
	backups, plan := demoDir+"/fixtures", demoDir+"/"+defaultPlanFile
	again := "rehearse run -f " + plan + " --allow-source-root " + backups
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
	fmt.Fprintf(c.stdout, "\nThe backup was restored, checked and removed again. The plan is in %s.\nFor your own backup: rehearse init --backup FILE.tar.gz\n", plan)
	return nil
}

func (c *cli) init(args []string) error {
	file, backup, force := "", "", false
	if _, err := c.parse("init", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		fs.StringVar(&backup, "backup", "", "write the plan for this tar.gz `file`")
		fs.BoolVar(&force, "force", false, "replace an existing file")
	}); err != nil {
		return err
	}
	plan, approve := template, "FOLDER"
	if backup != "" {
		var err error
		if plan, err = planFor(backup, file); err != nil {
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
	run := "rehearse run"
	if file != defaultPlanFile {
		run += " -f " + file
	}
	if backup == "" {
		fmt.Fprintf(c.stdout, "Created %s. Fill in your backup and what to check, then try:\n", file)
	} else {
		fmt.Fprintf(c.stdout, "Created %s. It checks one file of the backup; add the files that matter to you. Then try:\n", file)
	}
	fmt.Fprintf(c.stdout, "\n  %s --allow-source-root %s\n\nThat flag approves the only folder that the run may read backups from.\n", run, approve)
	return nil
}

func planFor(backup, planFile string) (string, error) {
	first, err := firstFile(backup)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(backup) {
		if backup, err = filepath.Rel(filepath.Dir(planFile), backup); err != nil {
			return "", usageError("give --backup as an absolute path")
		}
	}
	return strings.NewReplacer(
		"path: backups/backup.tar.gz", "path: "+strconv.Quote(filepath.ToSlash(backup)),
		"path: restored/important.txt", "path: "+strconv.Quote("restored/"+first),
	).Replace(template), nil
}

func firstFile(archive string) (string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", usageError(fmt.Sprintf("the backup %q cannot be opened", archive))
	}
	defer f.Close()
	unusable := usageError(fmt.Sprintf("%q is not a tar.gz file that contains files", archive))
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
