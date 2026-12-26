---
title: Plugins
description: Add your own source, step, check or environment to Rehearse, in any programming language.
---

# Writing plugins

A plugin is a program that adds one source, environment, step or check. It can be written in any language. [text-contains](https://github.com/edgar4/rehearse/blob/main/examples/plugins/text-contains) is a check in Python that shows the whole protocol in one file. [private-folder](https://github.com/edgar4/rehearse/blob/main/examples/plugins/private-folder) is an environment in Go that uses the `pkg/plugin` package.

## Trust

A plugin is **not confined**. It runs with all rights of the user who runs Rehearse. The permissions in its manifest decide what Rehearse tells it, and are shown before installation, but nothing enforces them. Install only programs that you would run yourself.

What Rehearse does ensure:

- It starts exactly the program that was approved, by its SHA-256 digest.
- The program gets no environment variables of the user.
- What it delivers goes through the same path, size and link checks as everything else.
- It and the programs it started are ended after each operation. On Linux and macOS, a program that deliberately leaves its process group can escape this.
- Its messages are never copied into reports.

## Manifest

The manifest is a JSON file next to the program. The [schema](https://github.com/edgar4/rehearse/blob/main/schemas/v1alpha1/adapter-manifest.schema.json) describes all fields.

- `name` should start with a prefix of your own, as in `example.text-contains`. Names of built-in adapters are refused.
- `executable` is one file in the same folder. Compute `executableSha256` after every build.
- `configSchema` describes the settings in a plan. Mark settings that name something with `x-rehearse-role`:

| Role | For | The plugin receives |
|---|---|---|
| `host-path` | sources | the approved file, in `hostPaths` |
| `source-id` | steps | the fetched backup, in `artifacts` |
| `workspace-path` | steps and checks | the setting, after the path was checked |

An environment may claim only `workspace.containment`, `cleanup.ownership`, `limits.bytes` and `limits.files`. Plugins cannot claim to isolate a running application.

## Protocol

Messages are [JSON-RPC 2.0](https://www.jsonrpc.org/specification) objects, one per line, on standard input and output. Write diagnostics to standard error. A message has at most 1 MiB and 32 levels. Unknown or repeated fields are errors.

A process serves one operation and then ends:

1. `initialize`: agree on protocol version `1` and repeat the identity from the manifest.
2. `validate`: check the settings, without side effects.
3. `preflight`: check whether the operation can work here, and return the available capabilities.
4. The operation, by kind:

| Kind | Methods | Result |
|---|---|---|
| source | `source.discover` | the backup: `id`, `sizeBytes`, and if known `recoveredAt`, `sha256`, `locator` |
| | `source.fetch` | the file `destination` |
| environment | `environment.prepare` | `path` of a new, empty folder |
| | `environment.inspect` | `ownership`: `absent`, `proven` or `unproven` |
| | `environment.destroy` | nothing |
| step | `step.run` | files in the folder `output`, which are then added to the workspace |
| check | `check.verify` | `status`: `passed` or `failed`, and a `code` |

5. `shutdown`: answer, then end.

The Go types in [protocol.go](https://github.com/edgar4/rehearse/blob/main/pkg/plugin/protocol.go) describe every field.

`cancel` is a notification that can arrive during an operation. Stop, and answer with the code `CANCELLED`. A plugin that does not react is ended.

An error uses the JSON-RPC code `-32001` and names a code of Rehearse in `data`, for example `{"code": "SOURCE_UNAVAILABLE"}`. Do not put restored data, secrets or absolute paths into messages.

An environment must store the `token` with everything it creates, and delete only what carries the same token. `environment.destroy` must succeed if nothing is left.

## Test and install

```sh
rehearse plugin test manifest.json --approve
rehearse plugin test manifest.json --approve --config sample.json --workspace sample-files
rehearse plugin install manifest.json --approve
rehearse plugin remove example.text-contains
```

`plugin test` starts the program and tries correct and wrong messages, cancellation, and with a sample config the operation itself. To update an installed plugin, remove it first. Plans that are registered for schedules have to be registered again.

In a plan, a plugin is used by its name, like any other adapter.
