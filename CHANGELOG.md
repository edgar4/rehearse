# Changelog

Versions follow the rules in [compatibility](docs/compatibility.md).

## Unreleased

This will be the first version.

### Added

- Recovery plans in YAML or JSON, with `init`, `validate`, `plan` and `run`
- Restoring tar.gz archives into a private folder, with checks for files and checksums
- Restoring PostgreSQL dumps and applications in containers without a network route out, with HTTP and SQL checks
- Backups from local folders and from S3-compatible servers
- Objectives for recovery time and backup age
- JSON and JUnit reports with fixed exit codes
- `history`, `cleanup` and `prune` for earlier and interrupted runs
- Plugins in any language, with a conformance test
- Schedules, a local dashboard and API, notifications and Prometheus metrics
