# Work per job

Per-library notes read from the library sources at the versions in go.mod; the table is the index, the sections carry the evidence.

### Work table

| Subject | Ack on hot path | Wake mechanism | Idle wait | Round trips per job | Serialization | Pool size | Forced settings |
|---------|-----------------|----------------|-----------|---------------------|---------------|-----------|-----------------|
| VarMQ | one pop script per up to k jobs (`listAckPop`, `redisq/queue.go`: `TIME`, `HMGET` guard, one `EXISTS` for the pause and cancel gates, `LRANGE`+`LTRIM`, `HSET` in-flight, `ZADD` deadline, `HSET` start time, `ZADD` heartbeat, `LLEN`; `listAckPopOneLen` with `LPOP` at k = 1), then one settle script per m jobs (`redisq/finishbatch.go`): `settleOne` for a lone finish (`HGET` x2, `TIME`, `ZREM` x3, `HDEL` x3, `HINCRBY`), `settleBatch` for the finishes that overlap on one `Queue` object, up to 256 per call; no completed Job Record is written (completed retention not set) | push to one idle consumer per waiting item: the push script `SPOP`s `redisq:fifo:{bench}:idle` and `PUBLISH`es `enqueued` on `redisq:fifo:{bench}:wake:<id>` (`wakeFn`, `redisq/notification.go`); a 1 s `nudge` script per consumer re-delivers `enqueued` while items wait; sweep and `Close` wake for what they requeue | no polling on the hot path; the 1 s `nudge` script per consumer is a safety net for lost wakes; sweep script every 1 s per `Queue` object, the producer's included, and `trimScript` every 60th sweep; go-redis pub/sub `PING` every 3 s idle (`pubsub.go`, `initHealthCheck`) | consumer side 1 pop script per k jobs plus 1 settle script per m jobs: k = the free slots at each wake, at most min(workers, 64), sized by `popLen`; m = the finishes that overlap, at most min(workers, 256); producer side 1 push script per g jobs (`listPushWakeN`), g = the `Add` calls that overlap on the producer's `Queue` object, at most min(producers, 256), so 1 with one producer; 3 `EVALSHA` per job at g = k = m = 1, fewer as they grow (not measured) | varmq job envelope JSON (`{id, status, data, enqueued_at}`, `jobView` in `varmq/job.go`) wrapping the payload; `id` is empty | `poolSize(workers)` via `pool_size` in the URL, `poolSize(0)` for the producer; every hot-path call is a script on the main pool, no pipeline; pub/sub uses go-redis's own pub/sub pool | `concurrency = workers` (`varmq.NewWorker(fn, workers)`, `redis/varmq.go`), queue key `bench` (Redis key `redisq:fifo:{bench}`), `Add` with no job ID; defaults kept: visibility timeout 5 min, heartbeat timeout 30 s, completed retention not set (-1), failed retention 10000 for 7 days, dedup window 5 min (not used without a job ID) |
| Asynq | `EVALSHA` Lua scripts: dequeue (`RPOPLPUSH` pending to active, `HSET`/`HDEL`, `ZADD` lease, `HGET`), then done (`LREM`, `ZREM`, `DEL`, `INCR`/`GET`/`INCR`), 2 round trips | polling: no blocking pop, no push wake | `time.Sleep(TaskCheckInterval/2 + rand.N(TaskCheckInterval))` on an empty queue, `TaskCheckInterval` default 1 s, so 0.5 to 1.5 s; idle `Shutdown` waits out the current sleep | 2 consumer-side, 1 producer-side (plus 1 `SADD` per client) | protobuf `TaskMessage` wrapping the JSON payload, in a task hash | `poolSize(workers)` via `RedisClientOpt.PoolSize` | queue `bench`; defaults kept: retry 25, timeout 30 min, lease 30 s, no retention |
| Rmq | `LREM unacked 1 <payload>` per job (`redisDelivery.Ack`, `delivery.go`), 1 round trip; fetch is one `RPOPLPUSH` ready to unacked per job (`consumeBatch`, `queue.go`) | polling only: no blocking pop, no push | `time.Sleep(jitteredDuration(pollDuration))` after every fetch pass, +/-10% (0.9 to 1.1 ms at our setting), not only when empty; no back-off found in `consume` | 2 consumer-side (`RPOPLPUSH`, `LREM`) plus 1 `LLEN` per pass, 1 producer-side (`LPUSH`) | plain string payload (the JSON) | `poolSize(workers)` on our go-redis client (rmq does not create it) | poll duration 1 ms and prefetch limit `max(1000, 2*workers)`: rmq has no default for either; the prefetch follows `example/consumer/main.go` in rmq v5.2.0 (`prefetchLimit = 1000`), raised to 2 x workers because rmq's `README.md` says the prefetch limit should always be greater than the number of consumers; the poll duration is 1 ms rather than the example's 100 ms because `consume` sleeps it after every batch, which capped a connection near prefetch / 0.1 s (about 10,000 jobs/s; the first run measured 5.9k to 10.3k at C1); queue `bench`, tag `bench`; no cleaner |
| Taskq | `XACK`, then `XDEL`, run separately by the worker after the handler (`Queue.Delete`, `redisq/queue.go`), 2 round trips | blocking: `XREADGROUP ... BLOCK` by one fetcher per instance, woken by `XADD` | `WaitTimeout` 1 s: `redisq.NewQueue` sets it before the 10 s default in `QueueOptions.Init`; workers re-check an empty buffer every 1 s; 3 scheduler loops per queue sleep 1 to 1.5 s between passes; `Stop` waits out the fetcher's current block (up to 1 s) | 2 consumer-side (`XACK`, `XDEL`) plus 1 `XREADGROUP` per up to 10 jobs, 1 producer-side (`XADD`) | msgpack `Message` holding msgpack args holding the JSON payload as bytes, in the stream field `body` | `poolSize(workers)` on our go-redis v8 client (`Options.PoolSize`) | `MinNumWorker = MaxNumWorker = workers` (disables autotune, so one fetcher); defaults kept (all in `QueueOptions.Init`, `queue.go`, except as noted): `ReservationSize` 10, `BufferSize` = `ReservationSize`, `ReservationTimeout` 5 min, `WaitTimeout` 1 s (`redisq.NewQueue`, `redisq/queue.go`), retry limit 64 (`TaskOptions.init`, `task.go`); queue `bench`, task `bench`; handler always returns nil |
| GocraftWork | `LREM <inprogress> 1 <raw job>` in a `MULTI`/`EXEC` with `DECR lock` and `HINCRBY lock_info` (`removeJobFromInProgress`, `worker.go`), after the handler, 1 round trip; fetch is one Lua script (`redisLuaFetchJob`, `redis.go`) doing `RPOPLPUSH` to a per-pool in-progress list, 1 round trip | polling only: no blocking pop, no push | per-worker backoff `{0, 10, 100, 1000, 5000}` ms after consecutive empty fetches, reset to 0 by a job (`sleepBackoffsInMilliseconds`, `worker.loop`, `worker.go`); `Stop` does not wait out a sleep; other loops: observer 1 s per worker, heartbeat 5 s, requeuers 1 s, reaper first at 10 s then every 10 min, periodic enqueuer 2 min | 2 consumer-side (fetch script, `MULTI`/`EXEC`) plus 1 script per idle poll, 1 producer-side (`LPUSH`; plus at least 1 `SADD` per `Enqueuer`, one per concurrent first enqueue (8 and 10 seen in two runs with 100 producers), and again every 300 s) | JSON `Job` whose `args.p` holds the JSON payload as a string | `poolSize(workers)` for redigo `MaxActive` and `MaxIdle`, `Wait: true` (our choice) | none beyond pool size; `MaxFails` 4 and priority 1 stay at their defaults (`applyDefaultsAndValidate`, `worker_pool.go`) and are not reached because the handler returns nil; namespace `bench`, job `bench`; `logError` prints to stdout (`log.go`) and cannot be redirected |

### VarMQ

varmq and redisq are unreleased builds: varmq commit `fad1452a` (main, after goptics/varmq#200 and #207), redisq commit `ff29f0c2` (main, goptics/redisq#42 merged).
`redis/go.mod` pins both commits as pseudo-versions. varmq has
one durable queue kind: the producer is `varmq.NewQueue` and the consumer is
`varmq.NewWorker(fn, workers)` plus `WithQueue`, each over its own
`*redisq.Queue` (`varmqProducer`, `varmqConsumer`, `redis/varmq.go`). The
Redis key is `redisq:fifo:{bench}` (`queues.key`, `redisq/queues.go`); the
keys named `:<suffix>` below are `redisq:fifo:{bench}:<suffix>` (`newQKeys`,
`redisq/queue.go`).

- Dequeue: `WithQueue` (`varmq/worker_binder.go`) sees `IAcknowledgeable`
  and calls `bindDurable` (`varmq/durable_queue.go`). `bind`
  (`varmq/source.go`) sees that `*redisq.Queue` implements
  `IBatchAcknowledgeable` (`varmq/interface.go`; `DequeueBatchWithAckIds` in
  `redisq/queue.go`), so the worker's source is a `batchAckSource` and its
  manager a `creditManager` (`varmq/source_manager.go`). On every wake the
  event loop (`goEventLoop`, `varmq/worker_eventloop.go`) runs
  `dispatchCredit` (`varmq/worker_credit.go`), which asks the source for
  `min(free workers, maxCredit)` jobs, with `maxCredit` 64 and free workers
  `concurrency - busyWorkers`, in one `batchAckSource.fetch`, which is one
  `DequeueBatchWithAckIds` call. It pops nothing when the hint is dry or no
  worker is free. `dequeueBatch` (`redisq/queue.go`) runs one Lua script
  with `EVALSHA` (`Script.Run` in `go-redis/v9/script.go`, `EVAL` once on
  `NOSCRIPT`): `listAckPop` when it wants 2 or more items (`TIME`, `HMGET`
  of the reservation's ack ids on `:nacked` as a re-send guard, one `EXISTS`
  of `:paused` and `:cancelled` for the pause and cancel gates (`pauseGate`,
  `redisq/pause.go`), `LRANGE`+`LTRIM`, `HSET` on `:nacked`, `ZADD` on
  `:timeouts` with a deadline from `TIME`, `HSET` of the start time on
  `:started`, `ZADD` on `:heartbeats`, `LLEN` for the reply), or the leaner
  `listAckPopOneLen` (`TIME`, `HGET` guard, `EXISTS`, `LPOP`, `HSET`,
  `ZADD`, `HSET`, `ZADD`, `LLEN`) when it wants one. A pop that leaves the
  queue empty with fewer items than the caller's free slots also `SADD`s the
  consumer to `:idle` in the same script (`reply` in `popHead`). How many it
  wants is `min(free workers, 64, popLen)`; redisq's own cap `maxPop` 1000
  is never reached behind `maxCredit`. redisq sizes each call by what the
  last one left in the queue or, once the queue emptied, by the run taken
  since it was last seen empty (`popLen` and `popRun` in `dequeueBatch`;
  `popLen` starts at `maxPop`, so the first call asks for the full credit).
  Each popped job goes straight to its own pool goroutine (`node.Value.Send`
  in `dispatchCredit`); nothing is buffered. One pop is in flight at a time
  per worker, since the event loop runs `dispatchCredit` serially. After a
  pop the source stays ready while the reply says items remain, and after a
  full pop until the next pop finds otherwise, so `dispatchCredit` signals
  itself and the next pass with a free slot pops again; a short pop on an
  empty queue marks the source dry (`fetch`, `markDry` in
  `varmq/source.go`) and the next wake pokes it. The ack id is
  `<prefix>:<reservation>:<index>` (`ackIDOf`), the prefix 52 chars from
  `crypto/rand` per `Queue` object (`newOwnerID`).
- Enqueue: `durableQueue.Add` (`varmq/durable_queue.go`) calls
  `durableBase.add`. `loadJobConfigs` takes the job ID from the default
  `jobIdGenerator`, which returns `""` (`defaultConfig`, `varmq/config.go`),
  and the adapter passes no `WithJobId`, so the job has no ID: `add` calls
  no `WatchOutcome`, `enqueue` (`varmq/interface.go`) takes the plain
  `Enqueue` path, so `EnqueueOnce` and the dedup window are never used, and
  `Add` returns a detached handle (`detachedJob`, `varmq/remote_job.go`,
  ended at once with `ErrDetached`). `Queue.Enqueue` (`redisq/queue.go`)
  checks the bytes (`pushData`, `luaDecodable`) and queues them on a group
  commit (`group.do`, `redisq/group.go`): the caller that finds the group
  idle runs `pushBatch` (`redisq/pushbatch.go`) for what is queued, up to
  `maxPushBatch` 256 items and `maxGroupBytes` 4 MiB per call, and items
  that arrive while a call is in flight go together in the next one. There
  is no timer: a lone push runs at once. `pushBatch` runs one
  `listPushWakeN` script with `EVALSHA`: one `RPUSH` of every item,
  `HINCRBY submitted` on `:stats`, then `wake` (see Wake). No `PEXPIRE`: the
  queue expiration is 0. A lone push runs the same script with one item.
  With one producer goroutine (`1u-100Kt`, `Latency`) every call carries one
  job; with 100 (`100u-1Kt`) they share the producer's one `Queue` object
  and a call carries up to 100.
- Ack (settle): `initPoolNode` (`varmq/worker_pool.go`) calls `j.Close`
  right after the handler returns; `closeOnce` calls `acknowledge`
  (`varmq/job.go`), which calls `Queue.Acknowledge` (`redisq/queue.go`) and
  that `finish` (`redisq/finishbatch.go`), a second group commit: the
  finishes of one `Queue` object that overlap go in one call, up to
  `maxFinishBatch` 256. `settle` runs `settleOne` for a lone finish
  (`settleLone`): `HGET` on `:nacked`, `HGET` on `:started`, `TIME`, `ZREM`
  on `:failed`, `HDEL` on `:jobs`, `HDEL` on `:nacked`, `ZREM` on
  `:timeouts`, `HDEL` on `:started`, `ZREM` on `:cancelled`,
  `HINCRBY completed` on `:stats`. For 2 or more it runs `settleBatch`: the
  same steps with one command per key for the whole batch (`HMGET` x2, the
  `ZREM`s and `HDEL`s with every id, one `HINCRBY`), plus one `HDEL` on
  `:prio`. No completed Job Record is written: `keepCompleted` defaults to
  -1, "not set" (`defaultKeepCompleted`, `redisq/queue.go`), so the `HSET`
  on `:jobs` and `ZADD` on `:completed` are skipped and the script's own
  `trim` returns at once (`trimFn`, `keep < 0`). No outcome is published:
  the envelope's id is empty. The script does not decode the item either:
  the pop kept a hint for it (`itemHint`, `hintMap` in
  `redisq/finishbatch.go`). Failed records are kept by default (10000 for 7
  days, `SetFailedRetention` in `newQueueBase`), but `Reject` is reached
  only when the handler panics (`NewWorker`, `varmq/main.go`). The ack runs
  synchronously in the pool goroutine and returns only after Redis ran its
  call; the worker slot is freed after that
  (`freePoolNode`, `busyWorkers` decremented, then `finishJobs` and
  `notifyToPullNextJobs`), which is why the next pop's size tracks
  completions.
- Wake: push over pub/sub, to one idle consumer per waiting item. Every
  `Queue` object subscribes at construction (`start`, `redisq/queue.go`) to
  its own wake channel `redisq:fifo:{bench}:wake:<ackPrefix>` and to
  `redisq:fifo:{bench}:control`, on one pub/sub connection, and
  `Notification.Start` (`redisq/notification.go`) runs the reader goroutine
  and `nudgeLoop`. `bindDurable` calls `subscribeQueue`
  (`varmq/worker_binder.go`) because the queue is `ISubscribable`: it marks
  the source subscribed and registers a handler that pokes the ready hint
  and signals the event loop. The signal is a non-blocking send on a channel
  of capacity 1 (`notifyToPullNextJobs`, `eventLoopSignalCap` in
  `varmq/worker.go`), so signals coalesce. `Notification.Subscribe` makes
  the object a consumer and `SADD`s it to `:idle` (`markIdle`). In the push
  script `wake` (`wakeFn`) `SPOP`s `:idle` and `PUBLISH`es `enqueued` on
  that member's wake channel, up to once per item waiting after the push
  (the count is the `RPUSH` reply, the list length), stopping when the set
  runs out; an id whose `PUBLISH` reaches no subscriber does not count. A
  woken consumer is out of `:idle` until a pop of its own comes up short on
  an empty queue, or `nudge` or `lenIdle` puts it back. The producer is a
  separate `Queue` object, so every wake goes through Redis: the producer
  handle has no worker, and its `durableBase.wake` does nothing. A job
  finishing signals the event loop too (`initPoolNode`). No per-job `LLEN`:
  `creditManager.Len` returns the ready hint (`batchAckSource.ready`, no
  I/O).
- One call in flight per group: a `Queue` object runs at most one push call
  and one finish call at a time (`busy` in `group`, `redisq/group.go`), and
  a worker one pop. So a consumer instance has at most one pop and one
  settle on the wire, a producer one push, plus the background calls below.
  No lock is held across a Redis call: `group.mu` guards only the pending
  list and the `Queue` keeps its config in atomics. The Redis calls under a
  lock are at shutdown only: varmq's `Wait` (`varmq/worker_wait.go`) holds
  `w.mx` while `NumPending` runs its `lenIdle` script, and `Queue.Close`
  runs `releaseScript` inside its `closeOnce` `sync.Once`.
- Idle wait: no polling on the hot path. Per consumer, `nudgeLoop` runs the
  `nudge` script once a second (`LLEN`, then `SREM` of this consumer from
  `:idle` if items wait, else `SADD` if its own last look found nothing)
  and, when items wait, delivers `enqueued` to the handlers itself, so a
  lost wake costs at most about 1 s. There is no resync timer in steady
  state: `armResync` (`varmq/source.go`) returns at once for a subscribed
  source. The go-redis pub/sub channel health check sends a `PING` on the
  pub/sub connection when no message has arrived for 3 s (`initHealthCheck`
  in `go-redis/v9/pubsub.go`, ping timeout 5 s). It has no effect on job
  pickup.
- Start-up: `NewWorker` starts the worker (`autoRun` default, `newWorker`
  in `varmq/worker.go`) before `WithQueue` binds the queue; `bind` signals a
  first pop, and `subscribeQueue` pokes and signals once more after
  `Subscribe`. `Client.Subscribe` (`go-redis/v9/redis.go`) writes
  `SUBSCRIBE` and does not wait for the reply. The first pop can run before
  `Subscribe` sets the consumer id, in which case it does not join `:idle`
  in-script (`Subscribe` does right after) and, if it comes up short, arms
  one 1 s resync (`resyncEvery`): it fires once, runs one `lenIdle` script
  if the hint is still dry (`resync`), and is not re-armed. Jobs already
  waiting are found by that pop or by the nudge.
- Round trips per job, consumer side: 1 pop script per k jobs plus 1 settle
  script per m jobs. k is the free slots at each wake, at most
  `min(workers, 64)` and further limited by `popLen`; m is the finishes
  that overlap on the instance's `Queue` object, at most
  `min(workers, 256)`. Both are 1 with a trickle, where a job costs 2
  consumer round trips, and grow under load because one call is in flight
  per group and a slot is freed only after the handler and its ack return.
  Producer side: 1 push script per g jobs, g at most
  `min(producers, 256)`, so 1 per job with one producer. That is 3 script
  executions per job at g = k = m = 1 and fewer as they grow. k, m and g
  are not measured. Not per job: the background work below.
- Not per job: `start` (`redisq/queue.go`) runs the sweep once and then
  `sweep` runs `tickScript` every second per `Queue` object, the producer's
  included (`tickBody`): it prunes expired cancel marks, requeues items
  past their visibility deadline, renews this object's heartbeat if a pop
  set one, requeues the items of owners whose heartbeat ran out or whose
  wake channel has had no subscriber for 2.5 s (`PUBSUB NUMSUB`,
  `presenceGrace`), and reads `:paused`. Every 60th sweep also runs
  `trimScript`, which trims `:failed` and skips `:completed` while the
  completed retention is not set (`trimFn`). `sweepOutcomes` sends nothing:
  no outcome is watched. The producer's `nudgeLoop` ticks but sends nothing,
  since the producer never calls `Subscribe` (`consumer` stays false). So a
  run with C instances has C + 1 sweep scripts and C nudge scripts per
  second. Heartbeat timeout 30 s, visibility timeout 5 min and dedup window
  5 min stay at their defaults (`newQueueBase`). Each pop that hands out
  items beats inside its script (`beatFn`), so no extra round trip.
- Pool size: `redisq.New` (`redisq/queues.go`) parses the URL with
  `redis.ParseURL`, which reads `pool_size` (`setupConnParams`,
  `go-redis/v9/options.go`), so the adapter appends it with `withPoolSize`
  (`redis/types.go`): `poolSize(workers)` per consumer instance and
  `poolSize(0)`, which is `10*GOMAXPROCS`, for the producer. `New` also sets
  a 3 s read timeout and a 512 ms max retry backoff unless the URL sets
  them, and one dial attempt, which a URL cannot change (`DialerRetries`).
  Push, pop and finish are scripts on the main pool; none is a pipeline. The
  pub/sub connection comes from go-redis's separate pub/sub pool
  (`Client.pubSub` in `go-redis/v9/redis.go`), so it never counts against
  `pool_size`.
- Batch size: `maxCredit` is 64 (`varmq/worker_credit.go`), the most jobs
  one pop takes. `maxPushBatch` and `maxFinishBatch` are 256
  (`redisq/pushbatch.go`, `redisq/finishbatch.go`), the most jobs one push
  or settle call carries. `ackSource.maxBatch` stays 1 (`varmq/source.go`);
  it only applies to the classic loop, which pops through the source only
  while jobs parked by another manager drain (`creditManager`,
  `varmq/source_manager.go`).
- Shutdown: the consumer calls `WaitAndStop` (`varmq/worker_wait.go`), which
  polls `NumPending` (`varmq/worker.go`; one `lenIdle` script per check:
  `LLEN`, plus `SADD` to `:idle` when 0; re-checked every 10 ms while
  nothing runs, `waitRecheck`) until the queue and the processing count are
  0, then `Stop`. `durableBase.Close` then calls `Queue.Close`
  (`redisq/queue.go`): `leave` (`SREM` from `:idle`), cancel the sweep,
  `release` (`releaseScript` once if the object ever ran a pop: an `HKEYS`
  scan of `:nacked` that requeues this object's un-acked items and drops its
  heartbeat and presence, `releaseBody`, 3 s timeout; after `Wait` it finds
  nothing to move) and `Notification.Stop` (`SREM` again, cancel the nudge
  loop, close the pub/sub). Then `queues.Close` (`redisq/queues.go`) closes
  the client. The producer closes the same way, without the release script.
- Serialization: `job.Json` (`varmq/job.go`) marshals `jobView`:
  `{id, status, data, enqueued_at}` with the payload as `data`, `id` empty
  and `enqueued_at` the producer's clock in Unix ms; the consumer parses it
  back in `toJob` (`varmq/source.go`, `parseToJob`). redisq reads the bytes
  twice more on the client: `luaDecodable` before the push and `itemHint`
  after the pop (`json.Valid` plus a scan for the top-level `id`).
- Logging: varmq prints nothing (its default error handler is a no-op,
  `defaultConfig` in `varmq/config.go`). `redisq` logs through the std `log`
  package; `TestMain` (`redis/harness_test.go`) discards it and gives
  go-redis a no-op logger.

### Asynq

Library version `asynq v0.26.0`. Paths are inside the module (`go env GOMODCACHE`).

- Dequeue: `processor.exec` (`processor.go`) calls `RDB.Dequeue`
  (`internal/rdb/rdb.go`), which runs `dequeueCmd`, a Lua script, with
  `EVALSHA` (falling back to `EVAL` on `NOSCRIPT`, `Script.Run` in
  `go-redis/v9/script.go`). Keys: `asynq:{bench}:pending`, `:paused`, `:active`,
  `:lease`. The script checks `EXISTS` on the paused key, `RPOPLPUSH` pending to
  active, `HSET`+`HDEL` on the task hash `asynq:{bench}:t:<id>`, `ZADD` on the
  lease zset, then `HGET`s the message. Enqueue is `RDB.Enqueue`: one
  `enqueueCmd` script (`EXISTS`, `HSET`, `LPUSH`), plus one `SADD` of the queue
  name on a client's first enqueue (`Client.EnqueueContext`, `client.go`).
- Dequeue concurrency: one goroutine (`processor.start`) loops `exec`, so one
  `Dequeue` is in flight per server. The handler and its ack run in a goroutine
  per task, up to `Concurrency` (the `sema` channel).
- Ack: a handler that returns nil goes to `processor.handleSucceededMessage`.
  `Retention` is 0 unless the caller sets it (`composeOptions`, `client.go`),
  so it calls `markAsDone` and `RDB.Done`: one `doneCmd` script (`LREM` active,
  `ZREM` lease, `DEL` task hash, `INCR` the daily processed counter plus
  `EXPIREAT` on its first hit, `GET` then `INCR`/`SET` of the total). Completed
  tasks are not kept.
- Wake: none. Polling only. The comment in `processor.exec` says it polls the
  queues instead of using a blocking pop. An empty
  `Dequeue` makes the processor sleep. Pub/sub exists (`subscriber.go`,
  `RDB.CancelationPubSub`), but its use here is task cancelation, not job wake
  (read from the file name and calls; not traced further).
- Idle wait: when `Dequeue` returns `ErrNoProcessableTask`, `processor.exec`
  runs `time.Sleep(taskCheckInterval/2 + rand.N(taskCheckInterval))`.
  `TaskCheckInterval` defaults to 1 s (`defaultTaskCheckInterval`,
  `server.go`; `NewServerFromRedisClient`), so each idle sleep is uniform in
  [0.5 s, 1.5 s). The sleep is not interruptible and holds a worker token.
  Jobs enqueued during it wait it out. Measured in a separate 40-job probe, not
  the `Latency` benchmark: median enqueue-to-handled latency about 990 ms and
  max 1.4 s over 40 sequential jobs, so the `Latency` benchmark runs 1,000
  jobs, one at a time, for every subject: Asynq's default idle poll would make
  a 10,000-job paced run take about 2.75 hours per iteration.
- Shutdown: `Server.Shutdown` (`server.go`) calls `processor.shutdown`, whose
  `stop` does `p.done <- struct{}{}`. That send is received only after the
  processor goroutine finishes its current `exec`, including the sleep above.
  So an idle `Shutdown` inside the timed region blocks for the rest of a
  0.5 to 1.5 s sleep. Measured on an idle server: 41 ms, 296 ms, 432 ms,
  795 ms, 1.07 s over 5 runs; 6 ms when stopped right after `Start`. The
  8 s `ShutdownTimeout` (`defaultShutdownTimeout`) only bounds in-flight
  handlers, and idle shutdown does not wait for it. We do not tune either.
- Round trips per job, consumer side: 2 (`Dequeue` script, `Done` script).
  Not per job: `heartbeater.beat` (`heartbeat.go`) writes server state and
  extends leases for active tasks every 5 s. Producer side: 1 per job (one
  `EVALSHA`), plus 1 `SADD` per client.
- Serialization: `base.EncodeMessage` (`internal/base/base.go`) marshals a
  protobuf `TaskMessage` (`internal/proto/asynq.proto`) carrying type, payload
  (our JSON bytes), id (UUID), queue, retry, timeout and the other fields. It
  is stored in the task hash field `msg`; the pending list holds only the id.
- Pool size: `RedisClientOpt.PoolSize` goes to `redis.Options.PoolSize`
  (`asynq.go`, `MakeRedisClient`). The server uses one pool for the processor,
  heartbeater and the other background jobs. The adapter sets `poolSize(workers)`
  on the server and on the client; the client passes 0 workers, which gives
  `10*GOMAXPROCS`, the go-redis default.
- Forced settings: queue `bench` with priority 1 (`Config.Queues`; asynq falls
  back to a `default` queue if none is set, `NewServerFromRedisClient`),
  `Concurrency = workers`, `Logger` no-op and `LogLevel = FatalLevel`. Task
  options are the defaults: `MaxRetry` 25 and `Timeout` 30 min (`client.go`),
  lease 30 s (`rdb.LeaseDuration`), no `Retention`, no unique key.
- Logging: `internal/log` writes to stderr when no logger is set
  (`NewLogger`). The adapter passes a no-op `asynq.Logger`. Nothing else in
  the library's non-test code prints to stdout or stderr: no startup banner,
  and the only std `log.Printf` is a bad-call path in `internal/errors`, which
  `TestMain` discards.

### Rmq

Library version `rmq/v5 v5.2.0`. Paths are inside the module (`go env GOMODCACHE`).
The adapter opens one `rmq.OpenConnectionWithRedisClient` connection per
consumer instance and one for the producer, each on its own go-redis v9
client.

- Enqueue: `Queue.Publish` (`queue.go`) calls `RedisWrapper.LPush`
  (`redis_wrapper.go`): one `LPUSH` of the payload onto
  `rmq::queue::[bench]::ready`. One round trip per job. The producer's
  `Publish` takes no lock of its own.
- Fetch: `StartConsuming` (`queue.go`) starts one goroutine, `redisQueue.consume`,
  per queue. Each pass runs `consumeBatch`: one `LLEN` of this connection's
  unacked list (`unackedCount`), then, for `prefetchLimit - unacked` deliveries,
  one `RPOPLPUSH` ready to `rmq::connection::<conn>::queue::[bench]::unacked`
  per delivery (`RedisWrapper.RPopLPush`, not pipelined), each pushed into a
  channel of size `prefetchLimit`. An empty list ends the pass.
- Ack: `redisDelivery.Ack` (`delivery.go`) runs one `LREM unacked 1 <payload>`
  per job, one round trip. Nothing else is written per job. An ack that finds
  nothing to remove returns `ErrorNotFound`; the adapter ignores it.
- Round trips per job, consumer side: 2 (`RPOPLPUSH` and `LREM`), plus one
  `LLEN` per fetch pass, plus one `RPOPLPUSH` that returns nil when a pass
  drains the list.
- Wake and idle wait: polling only, no blocking pop and no push.
  `consume` calls `time.Sleep(jitteredDuration(pollDuration))` after every pass,
  including a pass that fetched jobs, not only an empty one. `jitteredDuration`
  (`queue.go`) is +/-10%, so 0.9 to 1.1 ms at our 1 ms. No back-off was found in
  `consume`: the sleep is the same on an empty queue. Redis errors only add an
  `errChan` send.
- Throughput cap: `consume` sleeps after every pass and a pass fetches at most
  `prefetchLimit - unacked` deliveries (`consumeBatch`), so one connection moves
  at most about `prefetchLimit / (pass time + pollDuration)` jobs per second.
  At the example's 100 ms that was 1000 / 0.1 s = 10,000 jobs/s per instance at
  `workers <= 500`, and the first run sat on it (5.9k to 10.3k jobs/s at C1);
  at our 1 ms the sleep is below the serial `RPOPLPUSH` cost of a pass, so the
  pass itself binds.
- Heartbeat: `openConnection` (`connection.go`) starts a goroutine that runs
  `SET rmq::connection::<name>::heartbeat 1` with a 1 minute TTL every second
  (`heartbeatInterval`, `heartbeatDuration`). It is per connection, not per
  job. `openConnection` also runs `SADD rmq::connections`, `OpenQueue` runs
  `SADD rmq::queues`, `StartConsuming` runs one `SADD` for the connection's
  queue set, and each `AddConsumerFunc` (`addConsumer`) runs one `SADD`, serially. At 1000 workers that is
  1000 setup round trips, inside the timed region.
- Cleaner: `NewCleaner` (`cleaner.go`) has no caller inside rmq, so no cleaner
  runs unless the application starts one. The adapter does not. Unacked
  deliveries left by a stopped connection stay in its unacked list.
- Tag: `openConnection` names the connection `<tag>-<random 6>`, so the tag
  `bench` need not be unique. Consumers get `<tag>-<random 6>` too.
- Stop: `StopAllConsuming` (`connection.go`) calls `Queue.StopConsuming` for
  each opened queue. Its channel closes after `stopWg.Wait`, which waits for
  every consumer goroutine, but not for the fetch goroutine or the heartbeat
  goroutine. The fetch goroutine exits at its next check, so it can run up to
  one sleep longer; the adapter closes the go-redis client right after, so
  anything it still sends fails. `TestRmqStopEndsPollers` checks that the
  fetch and consumer goroutines end. rmq has no exported way to stop the
  heartbeat goroutine (`stopHeartbeat` is unexported). After the client closes,
  its `SET` fails once a second, and at `HeartbeatErrorLimit` (45) it sends one
  blocking error to `errChan` and exits. The adapter gives `errChan` a
  buffer of 1024 so that send completes with no reader. Net effect: each
  stopped connection leaves one idle goroutine for about 45 s.
- Serialization: `Publish` takes `...string` (`queue.go`), so the adapter sends
  `string(payload.marshal())`, the same JSON bytes as the other subjects.
  `newDelivery` calls `ExtractHeaderAndPayload` (`header.go`), which only
  strips a header when the payload starts with the signature `\xFF\x00\xBE\xBEJ`.
  Our JSON starts with `{`, so it passes through.
- Pool size: with `OpenConnectionWithRedisClient` rmq does not create the
  client, so the adapter sets `PoolSize` on its own go-redis client:
  `poolSize(workers)` per consumer instance, `poolSize(0)` for the producer.
- Logging: rmq does not log. Errors go to `errChan`, which a goroutine drains
  until stop.

### Taskq

Library version `taskq/v3 v3.2.9`, redis backend `redisq` imported as
`taskqredis`, which uses go-redis **v8** (`github.com/go-redis/redis/v8 v8.11.5`)
rather than the v9 the other subjects use. Paths are inside the module (`go env
GOMODCACHE`). The adapter builds one go-redis v8 client, one `redisq` factory and
one queue named `bench` per consumer instance, and the same per producer.

- Enqueue: `Queue.Add` (`redisq/queue.go`) calls `Queue.add`, which runs one
  `XADD` on the stream `taskq:{bench}:stream` with a single field `body`. One
  round trip per job, not pipelined. `add` also fills in a random UUID as the
  message ID, unrelated to the stream entry ID. `isDuplicate` only touches Redis
  when the message has a `Name`; ours has none.
- Serialization: `Message.MarshalBinary` (`message.go`) msgpack-encodes the
  message (task name, args bytes, reserved count, ID). The args are
  `msgpack.Marshal([]interface{}{payloadJSON})` (`Message.MarshalArgs`), so the
  adapter's JSON bytes ride as one msgpack `bin` inside a msgpack message
  inside the stream field. `MarshalBinary` compresses the args with s2 only at
  512 bytes or more; our JSON is about 140 bytes (computed, not measured on the
  wire), so no compression applies.
- Fetch: `Consumer.fetchMessages` (`consumer.go`) calls `Queue.ReserveN`, which
  runs `XREADGROUP GROUP taskq <host:pid:rand> COUNT <n> BLOCK <WaitTimeout>
  STREAMS taskq:{bench}:stream >`. `n` is `ReservationSize`. On `NOGROUP` it
  runs `XGROUP CREATE ... MKSTREAM` from `0` and retries.
- Fetchers: with `MinNumWorker == MaxNumWorker`, `Consumer.Start` does not
  start the autotuner (`consumer.go`, `Start`: it only runs when min < max). It
  calls `replaceConfig` with `NumFetcher: 0`, and `ensureFetcher`
  (called from `waitMessage`) then starts one fetcher, id 0. Nothing raises
  the count afterwards, so each consumer instance has one fetcher, regardless
  of worker count, feeding a buffered channel of `BufferSize` (default =
  `ReservationSize`, 10). The fetcher takes up to 10 jobs per `XREADGROUP`
  and blocks on the channel when it is full.
- Ack: `Consumer.Put` calls `Consumer.delete`, which calls `Queue.Delete`
  (`redisq/queue.go`): `XACK` and then `XDEL`, two separate commands, two
  round trips, run by the worker goroutine after the handler returns. The
  handler always returns nil, because a returned error makes taskq `Release`
  the message for a retry.
- Round trips per job: 2 consumer-side (`XACK`, `XDEL`) plus one `XREADGROUP`
  per up to 10 jobs; 1 producer-side (`XADD`).
- Idle wait: the fetcher blocks in `XREADGROUP` for `WaitTimeout`. The default
  is 10 s in `QueueOptions.Init` (`queue.go`), but `redisq.NewQueue` sets it to
  1 s first when it is zero (`redisq/queue.go`), so it is 1 s here. A worker
  with an empty buffer waits on a 1 s timer (`waitMessage`,
  `workerIdleTimeout`) and then loops. Redis wakes the fetcher as soon as an
  `XADD` arrives, so blocking is a push wake for a single consumer.
- Scheduler loops: `NewQueue` starts three goroutines per queue, producers
  included (`scheduler`: `delayed`, `pending`, `clean_zombie_consumers`).
  Each pass takes a Redis lock with `redislock.Obtain` and releases it
  (`withRedisLock`), runs one query, and sleeps `1000 + rand(500)` ms when it
  found nothing (`schedulerBackoff`). They are idle work, not job work, but they
  issue a few Redis commands per second per queue and the producer's one
  queue runs them too (the harness calls the producer factory once per
  iteration; the N producer goroutines share its one enqueue function), so each
  iteration runs 3 loops for the producer plus 3 per consumer instance. `pending`
  (`schedulePending`) re-queues entries unacked for `ReservationTimeout`
  (5 min), so a run longer than 5 min with slow acks could redeliver; the
  collector counts duplicates, and none were seen in `TestSubjects`.
- Stop: `Consumer.Stop` (`consumer.go`, `StopTimeout`) stops the fetchers first
  and waits for them, which means waiting out the fetcher's current
  `XREADGROUP` block (up to 1 s); idle workers return immediately on `stopCh`.
  The adapter then calls `factory.Close`, which closes the queue
  (`Queue.CloseTimeout` sets `_closed` and runs `XGROUP DELCONSUMER`), and
  then closes the client. The scheduler goroutines are not waited on
  (`CloseTimeout` never touches the queue's `WaitGroup`): they exit at their
  next wake because `scheduler` checks `closed()` first, and any call they have
  in flight when the client closes fails. So every stop costs up to about
  1 s, inside the timed region. `TestTaskqStopLeavesNothingWriting` checks
  that nothing writes to Redis after stop returns (a mutant that skips the
  close makes it fail: a scheduler recreates the stream group).
- Registry: `taskq.RegisterTask` is global and panics on a second register of
  the same name (`task.go`, `RegisterTask`, which wraps `registry.go`
  `TaskMap.Register`, the function that returns the error), so the adapter registers
  the task `bench` once at package level and routes to the current handler
  through an `atomic.Pointer`. All instances of one run share one handler, and
  the harness stops a round before the next starts. The queue registry is per
  factory (`internal/base/factory.go`, `Factory.Register`), so each instance
  has its own factory.
- Pool size: `poolSize(workers)` on our go-redis v8 `Options.PoolSize` per
  consumer instance, `poolSize(0)` per producer (v8's own default is
  `10 * GOMAXPROCS` as well).
- Logging: taskq logs through `internal.Logger`, set with `taskq.SetLogger`,
  and go-redis v8 through `redis.SetLogger`; the adapter sets both to no-ops
  in `init`.

### GocraftWork

Library version `github.com/gocraft/work v0.5.1`, which imports redigo as
`github.com/gomodule/redigo/redis` (`worker_pool.go`, `enqueue.go`), so the
adapter uses redigo `v1.9.3` and no old `garyburd` import is involved. Paths are
inside the module (`go env GOMODCACHE`). The adapter builds one redigo pool per
consumer instance (one `WorkerPool`), and one per producer (one `Enqueuer`).
Namespace `bench`, job name `bench`, so the job list is `bench:jobs:bench`.

- Enqueue: `Enqueuer.Enqueue` (`enqueue.go`) runs one `LPUSH bench:jobs:bench
  <job JSON>`, then `addToKnownJobs`, which runs `SADD bench:known_jobs bench`
  at least once per `Enqueuer` and again after 300 s. The check is not atomic
  (read under `RLock`, then `SADD`, then write under `Lock`), so concurrent first
  enqueues each issue their own `SADD`: 8 and 10 seen in two runs with 100 producers (`INFO
  commandstats` after `BenchmarkEnqueue/100u-1Kt`, against 100,000 `LPUSH`). So
  one round trip per job, not pipelined, plus a few extra at the start. The adapter
  holds one `Enqueuer` per producer factory call; the N producer goroutines of
  a run share it and its pool.
- Serialization: `Job.serialize` (`job.go`) is `json.Marshal` of a `Job`
  (`name`, `id`, `t`, `args`). The adapter's JSON rides as the string argument
  `p` inside `args`, so it is JSON-escaped inside the job JSON. The `id` is 12
  bytes from `crypto/rand` as hex (`identifier.go`, `makeIdentifier`), made on
  every `Enqueue`. The consumer side runs `json.Unmarshal` into a `Job`
  (`newJob`, `job.go`) and the adapter then unmarshals `p` a second time.
- Fetch: each worker is one goroutine running `worker.loop` (`worker.go`),
  which calls `fetchJob` and `processJob` in turn, so `concurrency` workers mean
  `concurrency` jobs in flight. `fetchJob` runs one Lua script through
  `redis.Script.Do` (`redisLuaFetchJob`, `redis.go`), which sends `EVALSHA` and
  falls back to `EVAL` once on `NOSCRIPT` (redigo `redis/script.go`, `Do`). For a
  non-empty queue the script runs `GET max_concurrency`, `LLEN`, `GET paused`,
  `GET lock`, `INCR lock`, `HINCRBY lock_info` and `RPOPLPUSH
  bench:jobs:bench bench:jobs:bench:<poolID>:inprogress`: 1 round trip and 7
  commands inside the script. On an empty queue it stops after the first two
  (`GET`, `LLEN`) and returns nil. The in-progress list is per `WorkerPool`.
- Priority sampling: `prioritySampler.sample` (`priority_sampler.go`) runs on
  every fetch, but its loop only runs while more than one job type is
  registered; we register one, so it does nothing. The default priority is 1
  (`applyDefaultsAndValidate`, `worker_pool.go`).
- Ack: after the handler returns, `removeJobFromInProgress` (`worker.go`) sends
  `MULTI`, `LREM <inprogress> 1 <raw job JSON>`, `DECR lock` and `HINCRBY
  lock_info <poolID> -1` with `conn.Send`, then runs `EXEC` with `conn.Do`,
  which flushes all five commands and reads all five replies (redigo
  `redis/conn.go`, `DoWithTimeout`): 1 round trip. The handler returns nil, so `jobFate` is not
  reached: no retry or dead-queue write.
- Per job, consumer side: 2 round trips (the fetch script, then the
  `MULTI`/`EXEC` pipeline). Idle polls and the background loops below come on
  top. `Job.Unique` is false, so `deleteUniqueJob` (an extra `DEL`) is skipped.
- Idle wait: polling only, no blocking pop and no push wake-up.
  `sleepBackoffsInMilliseconds = {0, 10, 100, 1000, 5000}` (`worker.go`).
  `loop` counts consecutive empty fetches; the first empty fetch sleeps 10 ms
  (index 1; index 0 is never used after an empty fetch), the second 100 ms, the
  third 1 s, and the fourth and every later one 5 s. A fetched job resets the
  count and the timer to 0. The sleep is a timer in the same `select` as the
  stop channel, so `Stop` does not wait out a sleep; it waits for a worker's
  current job to finish.
- Background loops, per `WorkerPool` (`WorkerPool.Start`, `worker_pool.go`):
  - observer, one per worker (`observer.loop`, `observer.go`): 1 s ticker,
    writes `HMSET`+`EXPIRE` (or `DEL` when idle) only when something changed
    since the last write, and writes immediately on its first observation. The
    worker hands it a start and a done observation per job over a 1,024-slot
    channel without touching Redis. So up to one 2-command pipeline per worker
    per second.
  - heartbeater (`heartbeater.go`, `beatPeriod`): 5 s, `SADD` + `HMSET`
    pipelined, and once right at start; `SREM` + `DEL` on stop.
  - retry and scheduled requeuers (`requeuer.loop`, `requeuer.go`): 1 s ticker
    each, one Lua `ZRANGEBYSCORE` per tick on `bench:retry` and
    `bench:scheduled`, which stay empty.
  - dead pool reaper (`dead_pool_reaper.go`): first pass after `deadTime`
    10 s, then every `reapPeriod` 10 min plus up to 29 s of jitter. It treats a
    pool as dead when its `heartbeat_at` is 10 s old or its heartbeat key is
    gone (`findDeadPools`), and then requeues that pool's in-progress jobs
    (`requeueInProgressJobs`). Every instance runs one. With the 5 s heartbeat a
    live pool is not reaped unless its heartbeat is late by more than 5 s; if it
    were, its in-flight jobs would be redelivered. Four probe runs of about 10 to 17 s
    (W10C1 `Sleep1ms` on both workloads, W10C4 `Sleep1ms` and W1000C4 `Noop` on
    `1u-100Kt`) saw no duplicates; that was not kept as a test.
  - periodic enqueuer (`periodic_enqueuer.go`): `GET last_periodic_enqueue`, and a
    `SET` if the key is absent or more than 2 s old (`shouldEnqueue` compares
    against `int64(periodicEnqueuerSleep/time.Minute)`, which is 2 seconds), at
    start and then every 2 min plus up to 29 s of jitter. We register no
    periodic jobs.
  - `Start` also runs `SET max_concurrency 0` for the job synchronously and
    launches `SADD bench:known_jobs bench` in a goroutine it never waits for
    (`writeConcurrencyControlsToRedis`, `writeKnownJobsToRedis`).
  So each instance runs 2 goroutines per worker (loop and observer) plus 5
  background goroutines.
- Stop: `WorkerPool.Stop` (`worker_pool.go`) sends a stop message to every
  worker (which also drains and stops its observer), then to the heartbeater,
  both requeuers, the reaper and the periodic enqueuer, and waits for each
  reply, so all of them have returned when it returns. The only goroutine it
  does not wait for is the known-jobs `SADD` above, which normally finishes
  right after `Start`. The adapter then closes the pool.
  `TestGocraftStopLeavesNothingRunning` checks that no goroutine inside
  `gocraft/work` remains after stop, that nothing writes after `FLUSHDB` (waits
  6 s, longer than the 5 s heartbeat), and that stdout stays empty (a mutant that
  skips `wp.Stop()` fails it).
- Pool size: `poolSize(workers)` for `MaxActive` and `MaxIdle` per consumer
  instance, `poolSize(0)` per producer. `Wait: true` is our choice, not a
  default: without it `Pool.Get` returns `ErrPoolExhausted` at `MaxActive`
  (redigo `redis/pool.go`), which gocraft/work would log instead of waiting.
- Logging: `logError` (`log.go`) is `fmt.Printf` to **stdout**, not the std
  `log` package, and has no hook, so `log.SetOutput` does not silence it. It is
  only called when a Redis call or a job fails (fetch, ack, heartbeat, requeue
  and observer errors, handler panics), so a healthy run prints nothing; the
  stop test above pins that for a short run. A line there would break the
  `vizb` parse of `redis.txt` and is a run failure to investigate.
