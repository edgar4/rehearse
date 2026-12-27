# Changelog

Versions follow the rules in [compatibility](docs/compatibility.md).

## 0.1.0-alpha.7 (2026-12-27)

The program is the same as in 0.1.0-alpha.6.

### Changed

- Linux arm64 is now tested like Linux amd64, including applications, except for PostGIS.

### Fixed

- The crontab examples set the `PATH` or name the full path of `thawtest`. Before, cron could answer "command not found".

## 0.1.0-alpha.6 (2026-12-27)

### Added

- A run ends before it copies anything if the backups are larger than the free disk space. On macOS, which can free space by itself, it only warns.

## 0.1.0-alpha.5 (2026-12-27)

### Added

- Plan version `thawtest/v1alpha3`, in which only `sources`, `steps` and `checks` are required. [Everything else has a default](docs/plans.md#fields-of-spec). Older plans still run and keep their digest; `thawtest migrate` changes them.
- At a terminal, `run` and `plans add` ask for missing approvals, and download missing images after a yes. Scripts still need flags.
- `thawtest plan` lists all approvals that the plan needs, and its limits.
- `init` recognizes the extensions of a PostgreSQL dump and chooses an image with PostGIS or pgvector if the dump needs one. `--image` names any other image.

### Changed

- `init` writes much shorter plans. For a large archive, it raises `maxBytes`.
- In `thawtest/v1alpha3`, `scope` says what was proven, and follows from the checks. A plan that restores only a database has the scope `data`, and no longer has to claim an application.
- `postgres.restore` loads a dump that creates extensions into a database without those of the image. Before, such dumps could fail because something already existed.

### Deprecated

- Plans with `thawtest/v1alpha2`. They work [at least until 0.3.0](docs/compatibility.md#deprecation).

## 0.1.0-alpha.4 (2026-12-27)

### Added

- `thawtest status` tells whether every registered plan passed lately, with an exit code for monitoring. It does not need the daemon.
- Notifications about scheduled runs that were refused, skipped or missed, and about runs without a report. They have the outcome `not-run`.
- Notifications have an `id`.
- `plans add --no-schedule` removes a schedule.
- `init --backup` writes a plan for dumps of PostgreSQL, MySQL and MariaDB. It chooses the image that fits the dump and prints the commands to fetch and run it.

### Changed

- `postgres.restore` creates the roles that a dump names, without the right to log in. Before, a dump with other owners than `postgres` could not be restored unless it was in the `custom` format.
- `sql.query` sees all rows of tables with row-level security. Before, it saw none.
- `plans add` keeps the schedule of a plan that is registered again, and shows when it is next due. Before, it removed the schedule without saying so.
- `plans add` refuses a plan that needs an approval you did not give. Before, only the run failed.
- `plans add --timezone` needs `--schedule`.
- Notifications are kept until they are delivered, for up to 7 days and across restarts. Before, they were lost after three attempts.

### Fixed

- `history` names the plan of a run whose report is damaged.
- The dashboard no longer shows the result of an earlier version of a plan as that of the registered one.
- The dashboard no longer calls a plan overdue because of a time before it had its schedule.
- The daemon no longer logs a clock jump when a run ends while another plan is waiting.

## 0.1.0-alpha.3 (2026-12-27)

### Added

- Plan version `thawtest/v1alpha2`. Plans with `thawtest/v1alpha1` still run and keep their digest.
- `thawtest migrate`, which changes a plan to the newest version and keeps its comments
- A [deprecation policy](docs/compatibility.md#deprecation), and tests that released schemas never change
- Checks can depend on steps, and steps on checks, so that an application starts only if its data is complete.
- `maxParallel` lets steps and checks run at the same time. It had no effect before, and still has none in plans with `thawtest/v1alpha1`.
- `externalDependencies` names systems that a plan does not restore. The report lists them.
- `mysql.restore` and `mysql.query` for MySQL and MariaDB, and `container.exec` and `container.check` for any other system
- `storage: disk` for databases that do not fit into memory
- `container.start` has `user`, `aliases` and `readyPath`.
- `consistencyGroup` in the metadata of a backup, so that the RPO of several sources can be evaluated
- [Point-in-time recovery](docs/point-in-time.md): `recoveryPoint` in a plan, or `run --target-time`, restores to an exact moment.
- `filesystem.chain` and `s3.chain` read full backups, incremental backups and logs from a catalog.
- `postgres.recover` restores physical backups of PostgreSQL and replays the write-ahead log. `archive.extract` restores incremental archives of GNU tar.
- `objectives.skew` limits how far the recovery points of several sources may lie apart.
- [Rehearsals](docs/machines.md) on several machines: `thawtest rehearse` starts registered plans over SSH and writes one report, and `thawtest plans run` runs a registered plan once.
- Plugin protocol 2: steps and checks can start approved images in the recovery environment, and sources and steps can receive credentials. Plugins with protocol 1 still work.
- `thawtest plugin new`, which writes a working plugin in Python or Go, and `thawtest plugin seal`, which writes the digest of the program into its manifest
- An example plugin that restores Redis
- Reports show how long copying each backup took, as `fetchDurationMs`.

### Changed

- Reports have the version `1alpha2`.

### Deprecated

- Plans with `thawtest/v1alpha1`, plugin protocol 1 and manifests with version 1. They keep working until at least 0.3.0; see the [deprecation policy](docs/compatibility.md#deprecation).

### Fixed

- `serve` creates the access token file before it prints its location.
- A plan with `sql.query` and an empty `expected` no longer passes if the query finds no row.
- A dump is read to its end, so damage after the part that a program uses is noticed.
- Settings of plugins with a special role must be text. A list of endpoints was not checked against the approved ones.
- `plugin seal` refuses links and replaces the manifest as a whole.
- Reports in the state folder are checked completely when they are read, so a damaged one never counts as passed.
- A plan with very many failed optional checks gets its report.
- A clock that is changed during a run no longer changes the recovery time.
- `plugin test` ends if a plugin does not answer or does not stop.
- A run also cleans up if nobody reads its output any more, for example after `thawtest run | head`.

## 0.1.0-alpha.2 (2026-12-27)

### Changed

- **Rehearse is now called Thawtest.** Another backup testing tool already used the old name. To move from 0.1.0-alpha.1:
  1. Run `rehearse cleanup` for interrupted runs while the old program is installed. Thawtest does not find containers that it left behind.
  2. In plans, change `apiVersion` to `thawtest/v1alpha1`, and rename `rehearse.yaml` to `thawtest.yaml`.
  3. To keep the history, rename the [state folder](docs/results.md) from `rehearse` to `thawtest`, and register scheduled plans again.
  4. In plugin manifests, change `x-rehearse-role` to `x-thawtest-role`, and install the plugins again.
  5. Metrics now start with `thawtest_`, and notifications are signed in `X-Thawtest-Signature`.

## 0.1.0-alpha.1 (2026-12-26)

The first version, published as Rehearse.

### Added

- `demo`, which tries everything with a small made-up backup, and `init --backup FILE.tar.gz`, which writes a plan for yours
- Recovery plans in YAML or JSON, with `init`, `validate`, `plan` and `run`
- Restoring tar.gz archives into a private folder, with checks for files and checksums
- Restoring PostgreSQL dumps and applications in containers without a network route out, with HTTP and SQL checks
- Backups from local folders and from S3-compatible servers
- Objectives for recovery time and backup age
- JSON and JUnit reports with fixed exit codes; `outputs: [junit]` writes a JUnit file with every run
- `recordActual` for `file.sha256`, which puts the actual checksum into the report
- `--max-bytes`, which limits what a plan may request
- `history`, `cleanup` and `prune` for earlier and interrupted runs
- Plugins in any language, with a conformance test
- Schedules, a local dashboard and API, notifications and Prometheus metrics
