# Performance testing

Load tests and measurement tooling for Luma. Results live in
[`results/RESULTS.md`](results/RESULTS.md), raw samples in `results/raw/`.

## Tools

| Tool | Version | Install |
|---|---|---|
| k6 | v2.4.0 | Grafana apt repo (`sudo apt-get install k6`). Run natively, not in Docker Desktop: its VM networking adds latency and `--network host` does not reach the host. |

k6 is not Node.js: there is no `package.json`. Built-in modules are imported by name
(`k6/http`), extras by versioned URL (`https://jslib.k6.io/<lib>/<version>/...`).

## Setup

1. `make up && make migrate`
2. Build binaries (never benchmark `go run`):
   `go build -o bin/collector ./cmd/collector && go build -o bin/log-indexer ./cmd/log-indexer`
3. Get an API key through the query service (`make query`):
   - `POST localhost:8081/v1/createaccount` `{"email","password","tenantname"}`
   - `POST localhost:8081/v1/login` → `data.token`
   - `POST localhost:8081/v1/apikey` with `Authorization: Bearer <token>`, body `{"name":"perf"}` → `data.api_key`
4. Stop Kibana during tests (`docker compose stop kibana`): the Docker Desktop VM has ~3.9 GB for all containers.

Never put API keys in scripts. Pass them as environment variables.

## Tests

### Collector (HTTP ingest)

```
API_KEY=<key> k6 run perf/log_load_test.js
```

### Indexer (drain test)

The indexer has no HTTP surface, so it is measured by how fast it drains a known backlog,
via consumer lag.

1. Stop all indexers.
2. Reset the group to the end:
   `docker exec kafka /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 --reset-offsets --to-latest --group log-consumer --topic log --execute`
3. With indexers stopped, send N logs through the collector (k6), tagged with a unique run id.
4. Start the lag sampler with a new file per run:
   `perf/lag.sh perf/results/raw/<version>-w<workers>-p<partitions>-<logging>-<translog>-r<repeat>.csv`
5. Start the indexer(s), output silenced: `./bin/log-indexer &> /dev/null`
   (`log` writes to **stderr**, so `> /dev/null` alone is not enough).
6. Ctrl-C the sampler once lag reaches 0.
7. Verify ES gained exactly N documents for the run tag.

## Measurement protocol

- **Same N** for every run of a comparison (default 50k).
- **Rate = (first lag − last lag) ÷ (last ts − first ts).** Do not average per-interval rates:
  they are noisy and sensitive to sampling artifacts.
- Report two numbers:
  - **Drain rate**: whole run, including the tail. This is real time-to-catch-up.
  - **Steady rate**: the stable middle section, where all workers are busy.
- **3 repeats** per configuration. Report the median and the range. Overlapping ranges mean "no difference".
- **Correctness every run**: ES count == N. A rate counts only if no records were lost.
- **One file per run, never overwritten.** Put the configuration in the file name.
- Change **one variable at a time**, and write down a prediction before each run.

Older raw files (v0.1) are space-separated `ts lag` with no header. Newer files are CSV `ts,lag`.
