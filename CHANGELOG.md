# Changelog

Versions follow the rules in [compatibility](docs/compatibility.md).

## 0.1.0-alpha.1 (2026-12-26)

The first version.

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
