# Redis job queue benchmarks

Five Go job-queue libraries backed by Redis, one subject each: [Asynq](https://github.com/hibiken/asynq), [gocraft/work](https://github.com/gocraft/work), [rmq](https://github.com/adjust/rmq), [taskq](https://github.com/vmihailenco/taskq) and VarMQ ([varmq](https://github.com/goptics/varmq) with [redisq](https://github.com/goptics/redisq)).
Chart: https://benchmarks.goptics.org/?id=redis

## Workloads

- One op of `BenchmarkDurable` moves 100,000 jobs through freshly built clients. The timed region covers building every consumer instance and, where it is separate, the producer client; the Redis connection dials; every enqueue; draining all 100,000 jobs; and stopping everything. The `FLUSHDB` before each iteration is not timed. Nothing is reused between iterations.
- Payload: JSON `{"id": N, "t": <enqueue time in ns>, "pad": <48 zero bytes as a JSON array>}`, 136 to 140 bytes. Each library wraps it in its own envelope (see [NOTES.md](NOTES.md)).
- `1u-100Kt` is 1 producer goroutine enqueuing 100,000 jobs one after another. `100u-1Kt` is 100 producer goroutines enqueuing 1,000 each, concurrently. All producers share one producer client, separate from the consumer instances.
- `W<n>` is the workers per instance, passed as each library's concurrency setting.
- `C<n>` is the number of library instances inside the same `go test` process, each with its own client and Redis connection pool. `C4` means four instances and 4 x W workers. They are not separate OS processes.
- `Noop` runs nothing in the handler beyond the harness's duplicate check. `Sleep1ms` sleeps 1 ms, so a row is capped at C x W x 1,000 jobs/s before setup and teardown are counted.
- Every subject runs `C1` and `C4`.
- `VarMQ` jobs are added with `Add` and no job ID (IDs are opt-in), so no outcome watch runs. redisq at its default retention writes no completed job record; failed-job records and the `:stats` counters stay on. Pushes and finishes that overlap on one queue object share a script call (up to 256), so the `100u` rows batch and the `1u` rows do not.
- `BenchmarkEnqueue` runs the producer only, with no consumers, on the same two workloads and payload. It is timed from building the producer to its close.
- `BenchmarkLatency` measures enqueue-to-handler latency: 1,000 jobs, one at a time, on one instance with 10 workers. Job i+1 is enqueued only after job i reached the handler, with a 10 s limit per job. Each sample is the time from just before the enqueue call to handler entry, so it includes the enqueue round trip. p50, p99 and max are over all samples of the row's iterations: 2,000 samples at `-benchtime=2x`.
- A `Durable` row fails if the 100,000 unique jobs are not all handled within 5 minutes, an enqueue fails, or any job is delivered more than once. Duplicates are counted after every consumer instance has stopped, so a redelivery during shutdown counts too. A `Latency` row fails on any delivery of a job other than the one just enqueued. `TestSubjects` (`task redis:test`) runs the same checks.
- `jobs/s` = jobs x iterations / timed seconds.

## Results

Run of 2026-12-02: varmq and redisq unreleased (varmq commit `fad1452a`, redisq commit `ff29f0c2`, both main), Go 1.27, `-benchtime=2x`, Redis 7.2 pinned to one core, 135 rows in `bench/redis.txt`.

`C1`: jobs/s, `Noop` task, one library instance.

| Row | VarMQ | Asynq | Rmq | Taskq | GocraftWork |
|---|---:|---:|---:|---:|---:|
| NoopW10C1 / 1u-100Kt | 18,820 | 15,739 | 29,329 | 17,521 | 25,603 |
| NoopW10C1 / 100u-1Kt | 40,814 | 15,725 | 25,620 | 34,429 | 48,242 |
| NoopW100C1 / 1u-100Kt | 17,140 | 15,146 | 25,779 | 17,091 | 24,236 |
| NoopW100C1 / 100u-1Kt | 115,905 | 16,724 | 26,919 | 33,930 | 43,912 |
| NoopW1000C1 / 1u-100Kt | 16,185 | 15,327 | 30,291 | 16,309 | 26,374 |
| NoopW1000C1 / 100u-1Kt | 139,974 | 15,813 | 29,853 | 27,627 | 38,119 |

Rmq leads every single-producer row; at 100 producers GocraftWork leads at W10 and VarMQ at W100 and W1000.

`C4`: jobs/s, `Noop` task, four library instances.

| Row | VarMQ | Asynq | Rmq | Taskq | GocraftWork |
|---|---:|---:|---:|---:|---:|
| NoopW10C4 / 1u-100Kt | 16,526 | 12,413 | 27,531 | 10,230 | 23,448 |
| NoopW10C4 / 100u-1Kt | 68,579 | 18,626 | 51,642 | 17,180 | 44,238 |
| NoopW100C4 / 1u-100Kt | 17,943 | 13,934 | 26,617 | 9,982 | 26,212 |
| NoopW100C4 / 100u-1Kt | 135,653 | 20,175 | 58,246 | 16,055 | 40,703 |
| NoopW1000C4 / 1u-100Kt | 17,936 | 15,642 | 26,046 | 7,594 | 14,994 |
| NoopW1000C4 / 100u-1Kt | 100,963 | 22,203 | 52,572 | 11,738 | 30,156 |

Rmq leads every single-producer row and VarMQ every 100-producer row.

`Sleep1ms` rows are capped at C x W x 1,000 jobs/s and are on the chart and in `bench/redis.txt`.

Enqueue only (`BenchmarkEnqueue`, jobs/s, highest first): at one producer Rmq 28,921, GocraftWork 25,013, Taskq 24,945, Asynq 22,641, VarMQ 19,613; at 100 producers VarMQ 666,392, Rmq 197,334, GocraftWork 196,789, Taskq 190,722, Asynq 120,414.

Enqueue-to-handler latency (`BenchmarkLatency`, ms, lowest p50 first):

| Subject | p50 | p99 | max |
|---|---:|---:|---:|
| Taskq | 0.06496 | 0.1362 | 1.883 |
| VarMQ | 0.07209 | 0.1540 | 1.576 |
| GocraftWork | 0.1799 | 0.5658 | 10.75 |
| Rmq | 1.464 | 3.098 | 5.392 |
| Asynq | 992.9 | 1492 | 1500 |

Asynq sleeps 0.5 to 1.5 s after an empty poll, and its numbers are that sleep.
Rmq sleeps 1 ms after every fetch pass, which puts its p50 at 1.464 ms.
Taskq's fetcher blocks in `XREADGROUP`, so the producer's `XADD` wakes it directly.
VarMQ's push script publishes a wake to an idle consumer, which then pops the job with one script.
The p50 of the sub-millisecond subjects moves between runs on this machine. Taskq measured 0.062 ms on 2026-10-25, 0.118 ms on 2026-11-19 and 0.065 ms here, with the same code. VarMQ measured 0.075 to 0.146 ms across five runs of the 2026-11-19 build. Do not rank these three subjects from one run.

Every row's setup and teardown are timed. In `C4` rows the four instances are stopped one after another, so Asynq and Taskq pay their idle poll up to four times.

Full run: `bench/redis.txt`.

## Subjects

| Subject (chart name) | Library | Version | Instances | Wake | Consumer round trips per job |
|---|---|---|---|---|---|
| VarMQ | [goptics/varmq](https://github.com/goptics/varmq) with [goptics/redisq](https://github.com/goptics/redisq) | unreleased: varmq commit `fad1452a`, redisq commit `ff29f0c2`; [go-redis](https://github.com/redis/go-redis) v9.23.0 | 1 and 4 | push: the enqueue script publishes to idle consumers; 1 s nudge as a safety net | 1 pop script per up to 64 jobs + 1 settle script per up to 256 jobs (1 + 1 when nothing overlaps) |
| Asynq | [hibiken/asynq](https://github.com/hibiken/asynq) | v0.26.0 with [go-redis](https://github.com/redis/go-redis) v9.23.0 | 1 and 4 | poll 0.5-1.5 s | 2 |
| Rmq | [adjust/rmq](https://github.com/adjust/rmq) | v5.2.0 with [go-redis](https://github.com/redis/go-redis) v9.23.0 | 1 and 4 | poll 1 ms | 2 |
| Taskq | [vmihailenco/taskq](https://github.com/vmihailenco/taskq) | v3.2.9 with [go-redis](https://github.com/redis/go-redis) v8.11.5 | 1 and 4 | blocking XREADGROUP | 2 + 1 per 10 jobs |
| GocraftWork | [gocraft/work](https://github.com/gocraft/work) | v0.5.1 with [redigo](https://github.com/gomodule/redigo) v1.9.3 | 1 and 4 | backoff poll 10 ms to 5 s | 2 |

What each library does per job, read from source: [NOTES.md](NOTES.md).

## Settings

Each subject runs at its library defaults except:

- Worker concurrency is W.
- The Redis pool size is `max(workers, 10 x GOMAXPROCS)` per consumer instance: 220 for W10 and W100 here (GOMAXPROCS 22), 1,000 for W1000. Every producer client gets 10 x GOMAXPROCS (220), go-redis's default.
- rmq polls every 1 ms with a prefetch limit of `max(1000, 2 x workers)`, because rmq has no default for either. The 100 ms of rmq's example capped a connection near prefetch / 0.1 s.
- taskq runs with `MinNumWorker = MaxNumWorker = workers`, which turns off its autotuning.
- gocraft/work's redigo pool has `Wait: true`, so a full pool blocks instead of failing.
- Asynq uses one queue, named `bench`.

Names: `BenchmarkDurable/<Task>W<workers>C<instances>/<workload>/<subject>`, `BenchmarkEnqueue/Enqueue/<workload>/<subject>`, `BenchmarkLatency/LatencyW10C1/1u-1Kt/<subject>`.

## Running

```sh
task redis:up      # Redis 7.2 (Debian image) on localhost:6390, pinned to CPU 14, no volume
task redis:test    # smoke tests
task redis:bench   # every benchmark once (-benchtime=1x)
task redis:txt     # full run into bench/redis.txt (hours)
task redis:down
```

One slice, after `task redis:up`:

```sh
go test -run xxx -bench 'Durable/NoopW10C1' -benchtime=1x -timeout 0
```

Set `REDIS_URL` to use another Redis (default `redis://localhost:6390/0`). The
tests and benchmarks skip when it isn't reachable. `FLUSHDB` runs before every
iteration, so don't point it at a Redis you care about.

`task redis:txt` runs the client with `taskset -c 0-13,16-23`, so Redis keeps core 14; compare runs on this setup only.
