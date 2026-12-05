# Performance results

## v0.1 baseline (tag `v0.1`, commit `a5572e2`), 2026-12-05

**Environment:** single laptop, 24 cores, 15 GB RAM. Infra in Docker Desktop (VM: 24 CPUs, ~3.9 GB RAM
shared by all containers). Single-node Kafka (topic `log`, 3 partitions, RF 1) and single-node ES
(`logs` index, 1 primary shard, 512 MB heap). k6 v2.4.0, run natively.

**Headline:** the collector accepts ~7,000 logs/s, but the indexer drains only ~120–150 logs/s per
worker. **v0.1 end-to-end capacity is bounded by the indexer at roughly 150–230 logs/s**, and v0.1
**loses data** under multiple workers (see Correctness).

### Collector

| Run | Load model | Throughput | p95 | Failed |
|---|---|---|---|---|
| `/v1/log`, valid key | 10 looping VUs, 30 s (closed model) | ~6,960 req/s | 1.83 ms | 0% |

Every accepted log reached Kafka (208,842 messages, all unique event IDs).
Caveat: closed model, so this measures throughput at concurrency 10, not the saturation knee.
The constant-arrival-rate step-up is still to do.

### Indexer (drain tests)

Rate = (first lag − last lag) ÷ elapsed time. These are single runs and need repeats at fixed N.

| Workers | Logging | ES translog | N | Rate (rec/s) | Raw file |
|---|---|---|---|---|---|
| 1 | terminal | request | 49k | **118** | `raw/v0.1-w1-p3-terminal-request.txt` |
| 1 | /dev/null | request | n/a | 148 | not saved |
| 3 | terminal | request | 98k | **231** | `raw/v0.1-w3-p3-terminal-request.txt` |
| 3 | /dev/null | request | 49k | 168 (183 steady) | overwritten |
| 1 | /dev/null | **async** | 25k | **417** | not saved |
| 3 | /dev/null | **async** | 98k | **1,529** | `raw/v0.1-w3-p3-devnull-async.txt` |

### Findings

1. **Per-record cost is ~7 ms, and ES itself uses ~0.15 ms of it** (`index_time_in_millis / index_total`).
   The indexer is latency-bound: it processes one record at a time with two synchronous round trips
   (an ES index request, then a Kafka offset commit). Little's Law: 1 ÷ 7 ms ≈ 140 rec/s per worker.
2. **Logging to the terminal is not a meaningful cost.** 118–139 vs 148 rec/s is within noise.
3. **ES translog fsync is about 4.4 ms of the ~7 ms.** With `index.translog.durability: request`
   (the default), ES fsyncs on every request, and the indexer sends one document per request.
   Switching to `async` gave 2.8× with 1 worker. It is NOT a fix: it can lose acknowledged writes
   after the Kafka offset is already committed. Reverted to `request`.
4. **Poor scaling was caused by a serialization point.** One primary shard means one translog, so all
   workers' fsyncs queue on it. 1→3 workers gave ~1.2–1.9× with `request` and ~3.7× with `async`
   (roughly linear; superlinear only because N differed).
5. **Stragglers:** the drain tail is one worker finishing one partition, at ~86 rec/s. The slowest
   partition bounds total drain time.
6. **Monitoring artifact:** `kafka-consumer-groups.sh` takes 1–2 s (JVM start), so samples are 6–7 s apart, not 5.

### Correctness (bug)

- One run: 208,842 messages in Kafka, consumer-group offsets committed to the end (lag 0), but only
  ~100k in ES, and **0 new DLQ messages** (the `log-dlq` topic held 7 from earlier DLQ testing on
  previous days). The middle ~50% of every partition was missing. ES `index_total` shows those
  records were **never sent to ES**, and none reached the DLQ either: the indexer never attempted
  them, yet committed offsets past them, so Kafka will never redeliver them. This rules out the
  ES-failure / retry / DLQ path and points at records skipped before `processMessage`.
- Total lag **rose** 2–6k at times with no producer running (4 and 6 spikes in the 3-worker runs, 0
  with 1 worker). This means committed offsets moved backwards, most likely during rebalances.
- Suspects in `internal/infra/kafka/consumer.go`: the whole fetch is dropped when `fetches.Errors()`
  is non-empty, unmarshal failures are skipped without DLQ, and there is no rebalance handling.
  Not yet confirmed. Next: capture raw `--describe` output per sample.

### Other observations

- Nothing consumes `log-dlq` (no consumer group exists for it). Failed records sit there unread;
  v0.2 needs DLQ detection, inspection and replay.

- ES stores the epoch-seconds `timestamp` as epoch-millis (dates show as 1970-01-21).
- Each first-page query opens a 5-minute PIT, so PITs can be exhausted under query load.

### Implications for v0.2 indexer

The cost is per **request**, not per document, so send fewer, larger requests: ES `_bulk` (one
fsync per batch, full durability) and one offset commit per batch. Fix offset handling across
rebalances and fetch errors first, and re-measure with the correctness check.
