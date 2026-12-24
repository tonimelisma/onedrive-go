# The Linux speed baseline

- Date: 2026-12-24
- Status: research record; it describes what was measured then, not current behavior.
- Method: `bench.yml` on `main`, each scenario with its default runs, on GitHub's
  `ubuntu-latest` runners ([performance-benchmarking.md](../design/performance-benchmarking.md)).

## Question

How fast is the client on Linux, and how far is it from the targets of R-6.1?

## Results

Wall time and memory are medians, processor time (user and system) is a mean, over
three samples; the startup scenario takes fifteen. MB is 10^6 bytes.

| Scenario | Wall | Processor | Peak memory | Commit, run |
| --- | --- | --- | --- | --- |
| `startup-empty-config` | 4.1 ms | 5 ms | 15 MB | 01132e83, 51452756008 |
| `engine-first-sync-10k` | 15.5 s | 23.2 s | 59 MB | 01132e83, 51449814404 |
| `engine-first-sync-100k` | 137 s | 166 s | 272 MB | 01132e83, 51449818302 |
| `engine-quiet-sync-10k` | 0.55 s | 0.71 s | 80 MB | 01132e83, 51449823863 |
| `engine-quiet-sync-100k` | 4.5 s | 6.3 s | 520 MB | #1332, 51466444966 |
| `engine-idle-watch-10k` | 6 min | 0.34 s (0.1%) | 95 MB | #1332, 51466438672 |
| `engine-idle-watch-100k` | 6 min | 2.7 s (0.8%) | 523 MB | #1332, 51466441841 |
| `sync-bidirectional-catchup-100m` | 20.9 s (19.5 to 23.1) | 1.3 s | 56 MB | c4a37537, 51474291805 |

The engine scenarios sync with a OneDrive that answers at once, so they leave out
the network; the last one ran against the live test drive. Runners differ, so wall
times of two runs are not a comparison.

## Against the targets

| Target | Measured | |
| --- | --- | --- |
| R-6.1.1: under 100 MB for 100,000 files | 272 to 523 MB | missed |
| R-6.1.2: under 1% processor in an idle watch | 0.1% and 0.8% | met here, without the network's part |
| R-6.1.3: first sync of 10,000 files under 10 minutes | 15.5 s of the client's own work | open: the network's part is not measured |
| R-6.1.4: startup under 1 second | 4 ms | met here, with no drive configured |

Binary size (R-6.1.5) is not a benchmark's to measure. Why a quiet sync of 100,000
files peaks higher than the first one was not looked into.

## What the baseline found

- An idle watch of 100,000 files first used 5.9% of a processor (run 51449836920),
  and one of 10,000 files 0.5% (51449832592): every 10 seconds the watch counted the
  whole drive to see whether a problem had appeared. It reads only the problems now
  (#1332).
- The live scenario could not prepare its files twice, as the upload gave up on some
  of them while OneDrive was limiting requests
  ([LI-20261223-03](../reference/live-incidents.md), #1333).
