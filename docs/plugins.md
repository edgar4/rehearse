---
title: Plugins
headline: Write a plugin for your backup format
description: Add your own source, step, check or environment to Thawtest, in any programming language.
---

# Writing plugins

A plugin is a program that adds one source, environment, step or check. It can be written in any language.

```sh
thawtest plugin new example.my-backup --kind source --language python
```

This makes a folder with a program that already works, its manifest and a sample. `--kind` is `source`, `environment`, `step` or `check`; `--language` is `python` or `go`. The command prints what to do next. A Python plugin is one file and needs no packages.

Complete examples:

| Example | Kind | Shows |
|---|---|---|
| [text-contains](https://github.com/edgar4/thawtest/blob/main/examples/plugins/text-contains) | check, Python | the older protocol 1 in one file |
| [private-folder](https://github.com/edgar4/thawtest/blob/main/examples/plugins/private-folder) | environment, Go | the `pkg/plugin` package |
| [redis-restore](https://github.com/edgar4/thawtest/blob/main/examples/plugins/redis-restore) | step, Python | starting and filling a database in the recovery environment |

## Trust

A plugin is **not confined**. It runs with all rights of the user who runs Thawtest. The permissions in its manifest decide what Thawtest tells it and does for it, and are shown before installation, but they do not limit the program itself. Install only programs that you would run yourself.

What Thawtest does ensure:

- It starts exactly the program that was approved, by its SHA-256 digest.
- The program gets no environment variables of the user.
- What it delivers goes through the same path, size and link checks as everything else.
- It and the programs it started are ended after each operation. On Linux and macOS, a program that deliberately leaves its process group can escape this.
- Its messages are never copied into reports.

## Manifest

The manifest is a JSON file next to the program. The [schema](https://github.com/edgar4/thawtest/blob/main/schemas/v1alpha2/adapter-manifest.schema.json) describes all fields.

- `name` should start with a prefix of your own, as in `example.text-contains`. Names of built-in adapters are refused.
- `executable` is one file in the same folder. After every build, `thawtest plugin seal manifest.json` writes its digest into `executableSha256`.
- `protocolVersions` lists what the program speaks. Thawtest and the plugin must use the newest version that both know.
- `idempotent` is recorded and has no effect: Thawtest never repeats an operation by itself.
- `configSchema` describes the settings in a plan. Mark settings that name something with `x-thawtest-role`:

| Role | For | Needs | The plugin receives |
|---|---|---|---|
| `host-path` | sources | `sourceRead` | the approved file, in `hostPaths` |
| `source-id` | steps | `sourceRead` | the fetched backup, in `artifacts` |
| `workspace-path` | steps and checks | | the setting, after the path was checked |
| `endpoint` | sources | `network`, protocol 2 | the setting, after the operator approved the server |
| `credential` | sources and steps | protocol 2 | the secret, in `credentials` |
| `image` | steps and checks | `executionScoped` | the setting, after the operator approved the image |

An environment may claim only `workspace.containment`, `cleanup.ownership`, `limits.bytes` and `limits.files`. Plugins cannot claim to isolate a running application.

## Lifecycle

| Kind | Order of the operations | What each one has to keep |
|---|---|---|
| source | `source.discover`, then `source.fetch` | `discover` writes nothing and states a time only if the backup has one. `fetch` copies exactly that backup, or fails with `SOURCE_CHANGED`. |
| environment | `environment.prepare`, `inspect`, `destroy` | Everything carries the `token`. `inspect` changes nothing. `destroy` deletes only what carries the token, and succeeds if nothing is left. It can be called again later by `thawtest cleanup`. |
| step | `step.run` | It answers only when its effect is complete. |
| check | `check.verify` | It changes nothing. `failed` means that the assertion is false; an error means that nobody knows. |

For all of them:

- Every operation runs in a new process. Keep nothing in memory for the next one. An environment keeps its records in `dataDir`.
- No operation is repeated automatically. After a failure, the run ends and its environment is destroyed.
- Stop when `cancel` arrives, and at the `deadline`. A plugin that does not react is ended.

The same rules for adapters in Go are in the package [sdk](https://github.com/edgar4/thawtest/blob/main/pkg/sdk/sdk.go).

## Protocol

Messages are [JSON-RPC 2.0](https://www.jsonrpc.org/specification) objects, one per line, on standard input and output. Write diagnostics to standard error. A message has at most 1 MiB and 32 levels. Unknown or repeated fields are errors.

A process serves one operation and then ends:

1. `initialize`: choose one of the offered `protocolVersions`, and repeat the identity from the manifest.
2. `validate`: check the settings, without side effects.
3. `preflight`: check whether the operation can work here, and return the available capabilities.
4. The operation, by kind:

| Kind | Methods | Result |
|---|---|---|
| source | `source.discover` | the backup: `id`, `sizeBytes`, and if known `recoveredAt`, `sha256`, `locator`, `consistencyGroup` and, with protocol 2, `parts`. With `target`, choose the newest one that is not after this time. |
| | `source.fetch` | the file `destination` |
| environment | `environment.prepare` | `path` of a new, empty folder |
| | `environment.inspect` | `ownership`: `absent`, `proven` or `unproven` |
| | `environment.destroy` | nothing |
| step | `step.run` | files in the folder `output`, which are then added to the workspace |
| check | `check.verify` | `status`: `passed` or `failed`, and a `code` |

5. `shutdown`: answer, then end.

The Go types in [protocol.go](https://github.com/edgar4/thawtest/blob/main/pkg/plugin/protocol.go) describe every field.

`cancel` is a notification that can arrive during an operation. Stop, and answer with the code `CANCELLED`.

An error uses the JSON-RPC code `-32001` and names a code of Thawtest in `data`, for example `{"code": "SOURCE_UNAVAILABLE"}`. Do not put restored data, secrets or absolute paths into messages.

### Using the recovery environment

With protocol 2 and the permission `executionScoped`, a step or check can send requests to Thawtest while `step.run` or `check.verify` is active. The plugin never talks to Docker itself, and the workload of the plan must not be `data-only`.

| Method | Effect |
|---|---|
| `runtime.startService` | starts a container that others reach by its `name`. The `image` must be the value of a setting with the role `image`. Its file system is read-only, except for `scratch` folders in memory and `disk` folders, whose size counts against `maxBytes`. `aliases` are further host names. |
| `runtime.waitPort` | answers once a service accepts connections |
| `runtime.exec` | runs a program in a service and returns `exitCode` and `stdout` |
| `runtime.exchange` | sends bytes to a port of a service and returns the answer |

`stdin` of `runtime.exec` names one thing, which Thawtest passes on, so a dump of any size works: `artifact` (a source in the settings), `file` (in the workspace), `output` (below the output folder) or `text`. `gzip` decompresses it. `stdout`, `request` and `response` are Base64. An answer has at most 512 KiB.

Services have the isolation, limits and cleanup of the [environment](applications.md). Requests may overlap, up to 64 at the same time; each needs its own `id`.

### Protocol 1

Protocol 1 has no credentials, no `target` and no requests from the plugin. It is [deprecated](compatibility.md#deprecation) but still works. To move a plugin to protocol 2:

1. Accept `"2"` in `initialize`.
2. In the manifest, set `manifestVersion` to `"2"` and add `"2"` to `protocolVersions`. Keep `"1"` only if the plugin uses none of the new roles and permissions.
3. Run `thawtest plugin seal` and `thawtest plugin test`, then remove the old version and install the new one.

## Test and install

```sh
thawtest plugin test manifest.json --approve
thawtest plugin test manifest.json --approve --config sample.json --workspace sample-files
thawtest plugin install manifest.json --approve
thawtest plugin remove example.text-contains
```

`plugin test` starts the program and tries correct and wrong messages, and with a sample config the operation itself, in every protocol version that it lists. `--backup` supplies a backup for a step, and `--credential NAME=FILE` a secret. For a plugin with `executionScoped` the containers are simulated: every program succeeds and prints nothing. Test the rest with a real plan.

To update an installed plugin, remove it first. Plans that are registered for schedules have to be registered again.

In a plan, a plugin is used by its name, like any other adapter.
