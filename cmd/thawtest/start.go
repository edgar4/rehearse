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
	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/dump"
	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/internal/planner"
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

type extensionImage struct {
	extensions []string
	images     []serverImage
}

// extensionImages have what the official images of PostgreSQL lack.
var extensionImages = []extensionImage{
	{[]string{"postgis", "postgis_raster", "postgis_sfcgal", "postgis_topology"}, []serverImage{
		{[2]int{14, 99}, "postgis/postgis@sha256:3dc3341756d3c450be6d0beaf800651f3a9b0da39df977774a5ef2927f053867"},
		{[2]int{15, 99}, "postgis/postgis@sha256:c217861d2d86ee28f713e011d4b67708e8b8bd99192fcc0cb1b70cb3ff6aeeee"},
		{[2]int{16, 99}, "postgis/postgis@sha256:c0b558840d0973b53d4333d7f6314e202a144183c577c08d48c0cacff370d280"},
		{[2]int{17, 99}, "postgis/postgis@sha256:5e7de529a138ed368638dc22552de7e7de948789dee397ddf54587f64e4dedf0"},
		{[2]int{18, 99}, "postgis/postgis@sha256:ff98c115b17f2291395442fc1f376e20591a3e64f3c10758624532c4f2e2d7a6"},
		{[2]int{19, 99}, "postgis/postgis@sha256:dcf5c5c627cbbc1335676690aa9efb57221f25b93092a1433218741adc3eaccc"},
	}},
	// PostGIS 3.6, the last version with the geocoder and the address standardizer.
	{[]string{"postgis", "postgis_raster", "postgis_sfcgal", "postgis_tiger_geocoder", "postgis_topology", "address_standardizer", "address_standardizer_data_us"}, []serverImage{
		{[2]int{14, 99}, "postgis/postgis@sha256:bbbebdcaa27bdf1018fcb8babbb964b9581c5172deb2e6fd81b42c93f44b5986"},
		{[2]int{15, 99}, "postgis/postgis@sha256:b87bd91ea6c33c92beae29d94bdd252a7d07d0b1681523d2b803d971fcdb6952"},
		{[2]int{16, 99}, "postgis/postgis@sha256:d5955943c6e633219d80bd1d7fd986a097fdd44f3979c53d4839d62647bba478"},
		{[2]int{17, 99}, "postgis/postgis@sha256:cd2ae468934722d6f61691198ab29d4d2fd94f3a8684bc3ee6f79459e374c1b0"},
		{[2]int{18, 99}, "postgis/postgis@sha256:c53a483fc274072dfa02cd491efa79f3c8ae0a10774a0ece6c9c53b6a632cdef"},
	}},
	{[]string{"vector"}, []serverImage{
		{[2]int{14, 99}, "pgvector/pgvector@sha256:191aad5c6a538ab0d596b8bc43e15a10f447a4788b274b7f680399ad9c4028d9"},
		{[2]int{15, 99}, "pgvector/pgvector@sha256:a5d6858530e7969de86f546e075b1abb7fb875d002a7b3053154576ab7811a1a"},
		{[2]int{16, 99}, "pgvector/pgvector@sha256:e6d8e5e37ceb25639628e11ca011b90ff6f2b7beb9c2698b2575f3b0038a4c30"},
		{[2]int{17, 99}, "pgvector/pgvector@sha256:5b07d56d9dff59b4dcfa6bb385f1870c9c4a2f30389bab4444e8d361e0739061"},
		{[2]int{18, 99}, "pgvector/pgvector@sha256:63e9cea029fb69c2afb405eadc3e39e40d0619028d7745d203c04fd3352d3f2d"},
		{[2]int{19, 99}, "pgvector/pgvector@sha256:982950097fbc56a7e66f3e2a064d767c7421bd58cf879d9ea1e4be403e2bb837"},
	}},
}

// bundled extensions are part of every PostgreSQL image.
var bundled = strings.Fields(`adminpack amcheck autoinc bloom btree_gin btree_gist citext cube dblink dict_int dict_xsyn
	earthdistance file_fdw fuzzystrmatch hstore insert_username intagg intarray isn lo ltree moddatetime old_snapshot
	pageinspect pg_buffercache pg_freespacemap pg_logicalinspect pg_prewarm pg_stat_statements pg_surgery pg_trgm
	pg_visibility pg_walinspect pgcrypto pgrowlocks pgstattuple plpgsql postgres_fdw refint seg sslinfo tablefunc tcn
	tsm_system_rows tsm_system_time unaccent uuid-ossp xml2`)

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
	quiet := &cli{stdout: c.stdout, stderr: io.Discard}
	if err := quiet.run([]string{"-f", plan, "--allow-source-root", backups, "--state-dir", stateDir}); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "\nThe backup was restored, checked and removed again. The plan is in %s.\nFor your own backup: thawtest init --backup FILE\n", plan)
	return nil
}

func (c *cli) init(args []string) error {
	file, backup, image, force := "", "", "", false
	if _, err := c.parse("init", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		fs.StringVar(&backup, "backup", "", "write the plan for this `file`: a tar.gz archive, or a dump of PostgreSQL, MySQL or MariaDB")
		fs.StringVar(&image, "image", "", "restore the dump with this `image`, as NAME@sha256:DIGEST, instead of the one that Thawtest picks")
		fs.BoolVar(&force, "force", false, "replace an existing file")
	}); err != nil {
		return err
	}
	if image != "" && !planner.PinnedImage.MatchString(image) {
		return usageError("--image must look like NAME@sha256:DIGEST")
	}
	plan := template
	if backup != "" {
		var err error
		if plan, err = planFor(backup, file, image); err != nil {
			return err
		}
	} else if image != "" {
		return usageError("--image needs --backup")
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
		run += " -f " + shellWord(file)
	}
	next := "Fill in your backup and what to check"
	if backup != "" {
		next = "It makes one simple check; add what matters to you"
	}
	fmt.Fprintf(c.stdout, "Created %s. %s. Then try:\n\n  %s\n\nIt asks before it reads the backup, and before it downloads or starts anything.\nFor scripts, thawtest plan lists the flags that approve the same.\n", file, next, run)
	return nil
}

func planFor(backup, planFile, image string) (string, error) {
	f, err := os.Open(backup)
	if err != nil {
		return "", usageError(fmt.Sprintf("the backup %q cannot be opened", backup))
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", usageError(fmt.Sprintf("the backup %q cannot be read", backup))
	}
	d, err := dump.Inspect(f)
	if err != nil && err != dump.ErrNoDump {
		return "", usageError(fmt.Sprintf("%q: %v", backup, err))
	}
	path := backup
	if !filepath.IsAbs(path) {
		if path, err = filepath.Rel(filepath.Dir(planFile), path); err != nil {
			return "", usageError("give --backup as an absolute path")
		}
	}
	path = strconv.Quote(filepath.ToSlash(path))
	if d != nil {
		return databasePlan(d, path, image, info.Size())
	}
	if image != "" {
		return "", usageError("--image is for database dumps")
	}
	first, err := firstFile(backup)
	if err != nil {
		return "", err
	}
	return strings.NewReplacer(
		"path: backups/backup.tar.gz", "path: "+path,
		"path: restored/important.txt", "path: "+strconv.Quote("restored/"+first),
	).Replace(template) + limit(10*info.Size()), nil
}

// limit states maxBytes if the default is too small.
func limit(bytes int64) string {
	if bytes <= config.DefaultBytes {
		return ""
	}
	return fmt.Sprintf("  policies:\n    maxBytes: %d\n", bytes)
}

// imagesFor returns the image of the database server and one for the probe.
func imagesFor(d *dump.Dump) (server, probe string, err error) {
	known := serverImages[d.System]
	missing := slices.DeleteFunc(slices.Clone(d.Extensions), func(x string) bool { return slices.Contains(bundled, x) })
	if len(missing) > 0 {
		i := slices.IndexFunc(extensionImages, func(e extensionImage) bool {
			return !slices.ContainsFunc(missing, func(x string) bool { return !slices.Contains(e.extensions, x) })
		})
		if i < 0 {
			return "", "", usageError(fmt.Sprintf("the dump needs extensions for which Thawtest knows no image: %q; name one that has them with --image NAME@sha256:DIGEST", missing))
		}
		known = extensionImages[i].images
	}
	i := slices.IndexFunc(known, func(s serverImage) bool { return slices.Compare(d.Version[:], s.upTo[:]) <= 0 })
	if i < 0 {
		return "", "", usageError(fmt.Sprintf("the dump is from %s %d, which is newer than this version of Thawtest knows; name an image with --image NAME@sha256:DIGEST", d.System, d.Version[0]))
	}
	server = known[i].name
	if strings.HasPrefix(server, "postgres@") || strings.HasPrefix(server, "postgis/") {
		return server, server, nil // based on Alpine Linux, which has what the probe needs
	}
	return server, busybox, nil
}

func databasePlan(d *dump.Dump, path, image string, size int64) (string, error) {
	probe := busybox
	if image == "" {
		var err error
		if image, probe, err = imagesFor(d); err != nil {
			return "", err
		}
	}
	restore, query, yes := "mysql.restore", "mysql.query", "1"
	if d.System == dump.PostgreSQL {
		restore, query, yes = "postgres.restore", "sql.query", "t"
	}
	selection := "SELECT count(*) > 0 FROM " + d.Table
	if d.Table == "" {
		selection = "SELECT count(*) > 0 FROM pg_class c WHERE relkind = 'r' AND relnamespace::regnamespace::text NOT IN ('pg_catalog', 'information_schema') AND pg_relation_size(oid) > 0 AND NOT EXISTS (SELECT FROM pg_depend WHERE objid = c.oid AND deptype = 'e')"
	}
	storage := min(10<<30*(1+size>>30), 1<<40) // the most that a plan allows
	return strings.NewReplacer(
		"PATH", path, "PROBE", probe, "RESTORE", restore, "IMAGE", image, "FORMAT", d.Format,
		"STORAGE", strconv.FormatInt(storage, 10), "QUERY", query, "SELECTION", strconv.Quote(selection), "TRUE", yes,
	).Replace(databaseTemplate) + limit(2*storage), nil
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
