# Rehearse

**Don't assume you can recover. Rehearse it.**

Rehearse is an open-source command-line tool, written in Go, that tests whether your backups can really be restored. You describe a recovery in a YAML file and keep it in version control. Rehearse carries it out in a private, temporary place, checks the result, measures how long it took, writes a report and cleans up.

- **Files:** restore an archive into a temporary folder and check what is in it.
- **Applications:** restore a PostgreSQL dump and files into containers without any network access, start the application, and check that it works.
- **Backups** come from local folders or from a server that speaks the S3 protocol.
- **Results** have fixed exit codes and JSON or JUnit reports, for people and for CI.
- **Optional:** schedules, a dashboard on your own machine, and plugins in any language.

**Status: early development.** There is no release yet, and formats can still change; see [compatibility](docs/compatibility.md). Try it with copies of your backups.

## Try it

You need the Go version named in `go.mod`, and `make`.

```sh
make build
go run ./examples/makefixture
./bin/rehearse validate -f examples/filesystem.yaml
./bin/rehearse run -f examples/filesystem.yaml --allow-source-root examples/fixtures
```

The second command creates small synthetic backups. The last one restores one of them, checks it and prints:

```text
filesystem-demo: PASSED (exit 0)
```

To write a plan for your own backup, run `./bin/rehearse init` and continue with the [guide](docs/guide.md).

## What a result means

A passed run shows that this backup could be restored on this machine at this time, and that the listed checks passed. It does not show anything that no check looked at. Every report lists what it does not cover, and a result that cannot be proven is `inconclusive`, never `passed`.

## Safety

- A run reads only backups below folders, or from servers, that you approve on the command line.
- It writes only to its own state folder, and removes only what it can prove it created.
- Containers get no route to other machines or to yours. If Rehearse cannot prove that, it refuses to start the application.
- Containers still share the kernel of the machine. Restore only applications that you trust, on a machine that is set aside for it.
- Plugins are not confined. They run with the rights of your user.

See [security](SECURITY.md) for the limits of these protections and for reporting a vulnerability.

## Documentation

- [Guide](docs/guide.md): plans, results, applications, S3, schedules and the dashboard
- [Writing plugins](docs/plugins.md)
- [Compatibility](docs/compatibility.md)
- [Changes](CHANGELOG.md)
- [Contributing](CONTRIBUTING.md)

## License

Apache-2.0. See [LICENSE](LICENSE).
