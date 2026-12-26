# Contributing

Run `make check` before you open a pull request. It checks the format, runs `go vet` and all tests, and builds the program.

- Report security problems as described in [SECURITY.md](SECURITY.md), not in an issue.
- Use only synthetic data in tests and examples.
- Prefer the standard library. Explain every new dependency.
- Never weaken a check to make a run pass. A result that cannot be proven is not a pass.
- Error messages must not contain restored data, secrets or absolute paths.

Some tests need more than Go:

```sh
make race                                                 # the race detector
REHEARSE_TEST_DOCKER=1 go test -run Application ./cmd/rehearse   # needs Docker
```

The container tests use the images named in `examples/application.yaml`. Pull them first. The tests create only resources with the label of their own run and remove them again.

If you change the config of a built-in adapter, update its published schema with `go test ./internal/builtin -update`.

## Building a release

`go run ./scripts/release v0.1.0` builds the archives for all platforms, a bill of materials and checksums into `dist`. It publishes and signs nothing.
