---
title: Security review
headline: Security review and threat model
description: Review of Thawtest against its threat model, with controls, tests, findings and open points.
---

# Security review

An internal review of the whole code against the [threat model](https://github.com/edgar4/thawtest/blob/main/SECURITY.md), made on 2026-12-26 before the first alpha version. **It is not an independent audit.** One is still needed before Thawtest can be recommended for sensitive production backups.

**Result:** no critical or high findings. One medium and six low findings, all resolved or documented below.

## Controls

| Threat | Control | Proven by |
|---|---|---|
| Restore into production | targets are paths inside the workspace; the plan has no field for anything else | `TestCheckPath`, `TestBuildRejects` |
| Unapproved or special source files | approved roots, no symlinks, regular files only | `TestOnlyApprovedFilesCanBeOpened`, `TestUnapprovedSourceStartsNoRun` |
| Source changes during the run | digest or ETag pinned at discovery | `TestFilesystemSource`, `TestS3` |
| Path traversal, links, name collisions | `os.Root`, `O_EXCL`, portable names | `TestHostileArchives`, `TestLinksAreNeverFollowed`, `TestNoOverwriteAndNoCaseCollision`, `FuzzExtract` |
| Incremental archives that name other files | the list of names is checked like the names of entries | `TestIncrementalArchivesAreNotTrusted` |
| A gap in a chain of backups | links, sizes and checksums of the catalog; the end of the replay is compared with the last log | `TestChoiceOfAChain`, `TestIncrementalArchives`, `TestApplicationPointInTime` |
| Archive bombs | quotas on every write | `TestLimitsCountActualWrites` |
| Egress from an application | internal network, proven from inside before the workload starts | `TestUnprovenIsolationStartsNothing`, `TestApplicationCannotReachAnythingOutside` |
| Unapproved images or hosts | digests, `--trust-image`, `--dedicated-host`, local engine only | `TestApplicationRefusals`, `TestEnginesOnOtherMachinesAreRefused` |
| Approval by accident, or of something else than shown | only `y` or `yes` typed at a terminal counts; the question names exact folders, servers and digests; text from the plan is printed without control characters; nothing is downloaded before | `TestApprovalAtTheTerminal`, `TestApprovalOfImages`, `TestShellWord` |
| Writes through a SQL check | one query inside `COPY (…)`, read-only role and transaction | `TestSQLCannotLeaveItsReadOnlyQuery`, `TestSQLQuery` |
| Command injection or a false result in a rehearsal | names and paths of a fixed set of characters, no shell on this side, strict host keys; reports are checked against the request; a forced command for the SSH key | `TestAddressesOfMachines`, `TestForcedCommandForRehearsals`, `TestRehearsalNeverPassesWithoutProof`, `TestRehearsalOverSSH` |
| Changed or misbehaving plugins | pinned digests, strict framing, process groups or job objects | `TestInstalledPluginsMustStayUnchanged`, `TestMisbehavior`, `TestNoProcessSurvives` |
| A plugin that asks for more than the plan approves | requests are checked against the manifest, the approved images and the settings; no Docker access is handed over | `TestRuntimeOfAPlugin` |
| Secrets in logs and reports | fixed messages | `TestNothingSensitiveIsRecorded`, `TestAdapterCrashAndRawErrorsStayInside` |
| Cleanup deletes something else | ownership token, inspected before and after | `TestCrashes`, `TestDestroyNeedsProof`, `TestCleanupRefusesForeignAndActiveWorkspaces` |
| Other users read the state | mode 0700, or a protected DACL on Windows | `TestPrivateFoldersAreRecognized`, `TestSharedStateFolderIsRefused` |
| Concurrent writers | operating system lock per run | `TestOnlyOneWriter` |
| Attacks on the dashboard | loopback only, token, `Host` and `Origin` checks, CSRF token, CSP | `TestAPIAccess`, `TestHostileTextIsEscaped`, `TestLoginIsLimited`, `TestOnlyThisMachineIsServed` |
| False success | unknown is never passed | `TestOutcomes`, `TestPrecedenceOfEveryPair`, `TestJUnitNeverHidesAFailure` |
| Compromised dependencies | three direct dependencies, `go.sum`, actions pinned by commit, SBOM, signed provenance | `govulncheck` in CI |

## Findings

| Severity | Finding | Resolution |
|---|---|---|
| Medium | A `sql.query` could close the `COPY` and append statements, which ended the read-only transaction. The effect was limited to the restored, disposable database. | A semicolon is only accepted at the end of the query. |
| Low | After a killed `serve`, `thawtest cancel` could send the API token to whatever listened on the old port. | The stored address is removed when the next service starts. |
| Low | A remote Docker engine was accepted, although `--dedicated-host` and the host canary describe this machine. | Only engines behind a local socket are accepted. |
| Low | A plan could set any `maxBytes`, and copies for containers did not count. | `--max-bytes` sets a limit for the operator; copies count. CPU, memory and process limits remain up to the plan, per container. |
| Low | A pipe swapped in for a backup file at the right moment could block a run. | Files are opened without waiting. |
| Low | With several approved endpoints and credentials, a plan can combine them freely. | Documented: [approve only what one plan needs](plans.md#s3-sources). |
| Low | No vulnerability scan in CI and no signing of releases. | Both added. Releases have signed provenance since `v0.1.0-alpha.1`. |

## Not covered

- Hostile container images and hostile plugins, which the threat model excludes
- Exploits in Docker, the kernel, Go or PostgreSQL
- Applications on macOS and Windows; the isolation tests run on Linux
- Unusual file systems, such as network shares
- Disk space for restored data: before a run copies anything, only the size of the backups is compared with the free space, and on macOS this gives only a warning. A disk that fills up later ends the run with an error
