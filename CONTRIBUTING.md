# Contributing

Run `make check` before you open a pull request. It checks the format, runs `go vet` and all tests, and builds the program.

- Keep to the [requirements](docs/decisions.md#requirements). They are non-negotiable.
- Report security problems as described in [SECURITY.md](SECURITY.md), not in an issue.
- Use only synthetic data in tests and examples.
- Prefer the standard library. Explain every new dependency.
- Never weaken a check to make a run pass. A result that cannot be proven is not a pass.
- Describe changes that users notice in [CHANGELOG.md](CHANGELOG.md).
- Error messages must not contain restored data, secrets or absolute paths.

Some tests need more than Go:

```sh
make race                                                 # the race detector
make fuzz                                                 # every fuzz test for 10 seconds; set FUZZTIME for longer
make bench                                                # restores 100 MB and 1 GB; needs 3 GB of free disk space
THAWTEST_BENCH_COLD=1 make bench                          # empties the disk cache before each run; Linux with sudo only
THAWTEST_TEST_DOCKER=1 go test -run Application ./cmd/thawtest   # needs Docker
THAWTEST_TEST_DOWNLOAD=1 go test -run Download ./cmd/thawtest    # needs Docker without the images of the example
```

The container tests use the images named in `examples/application.yaml`. Pull them first. The tests create only resources with the label of their own run and remove them again.

If you change the config of a built-in adapter, update its published schema with `go test ./internal/builtin -update`.

## Building a release

`go run ./scripts/release v0.1.0` builds the archives for all platforms, a bill of materials and checksums into `dist`. It publishes and signs nothing.

Pushing a tag such as `v0.1.0` runs the same command on GitHub, signs the provenance of the files and prepares a draft release. A maintainer checks and publishes the draft. Anyone can verify a download:

```sh
gh attestation verify thawtest_0.1.0_linux_amd64.tar.gz --repo edgar4/thawtest
```
