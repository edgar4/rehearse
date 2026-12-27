---
title: Performance
headline: Restore speed and memory use
description: Baseline measurements of the restore throughput and memory use of Thawtest, and how to repeat them on your machine.
---

# Performance

The benchmark restores a `tar.gz` with one incompressible file from a local folder, through the complete program: hashing, copying, unpacking, the `file.sha256` check, the journal and the cleanup.

## Baseline

Measured on 2026-12-26 at commit `8018980`, on a GitHub-hosted `ubuntu-latest` runner with 4 vCPUs (AMD EPYC 7763), mean of 3 runs:

| Archive | Disk cache | Time | Throughput | Peak memory |
|---|---|---|---|---|
| 100 MB | warm | 0.39 s | 258 MB/s | 18.5 MiB |
| 100 MB | cold | 0.49 s | 203 MB/s | 18.5 MiB |
| 1 GB | warm | 4.8 s | 208 MB/s | 19.0 MiB |
| 1 GB | cold | 5.6 s | 178 MB/s | 18.7 MiB |

Memory use does not grow with the size of the backup. CI fails if a run needs more than 128 MiB.

GitHub assigns different processors. Earlier single runs with a warm cache restored 1 GB at 290 MB/s (EPYC 9V45) and 334 MB/s (Xeon 6975P-C), so only compare results from the same processor. CI therefore reports throughput but sets no limit for it.

## Measure it yourself

```sh
make bench                         # warm cache
THAWTEST_BENCH_COLD=1 make bench   # empties the disk cache first; Linux with sudo
```

The time of a run on your machine is `recoveryDurationMs` in its [report](results.md#reports).
