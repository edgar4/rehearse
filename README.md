# Rehearse

**Don't assume you can recover. Rehearse it.**

Rehearse is an open-source tool, written in Go, for rehearsing recovery from backups. You describe a recovery in a version-controlled plan, and Rehearse runs it in an isolated workspace and checks the result.

**Status: early development.** Rehearse cannot restore or verify anything yet. Today it only has a `version` command.

## Build

You need the Go version named in `go.mod`.

```sh
make check   # format check, vet, tests, build
./bin/rehearse version
```

## License

Apache-2.0. See [LICENSE](LICENSE).
