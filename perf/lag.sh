#!/bin/bash
# Samples total consumer-group lag for a topic and appends "ts,lag" rows to a CSV.
#
# Usage: perf/lag.sh <output.csv> [group] [topic] [interval_seconds]
# Example: perf/lag.sh perf/results/raw/v0.2-w1-p3-devnull-request-r1.csv
#
# Stop with Ctrl-C. Each row carries its own timestamp: samples are NOT exactly
# <interval> apart because each kafka-consumer-groups.sh call starts a JVM (~1-2s).
# Lag is written as NA when any partition has no committed offset ("-"), so that
# "unknown" is never silently reported as zero.

set -euo pipefail

out=${1:?usage: perf/lag.sh <output.csv> [group] [topic] [interval_seconds]}
group=${2:-log-consumer}
topic=${3:-log}
interval=${4:-5}

if [[ -e "$out" ]]; then
  echo "refusing to overwrite existing file: $out" >&2
  exit 1
fi

mkdir -p "$(dirname "$out")"
echo "ts,lag" >"$out"

while true; do
  ts=$(date +%s)
  lag=$(docker exec kafka /opt/kafka/bin/kafka-consumer-groups.sh \
    --bootstrap-server localhost:9092 --describe --group "$group" 2>/dev/null |
    awk -v topic="$topic" '
      $2 == topic { if ($6 == "-") unknown = 1; else sum += $6; seen = 1 }
      END { if (!seen || unknown) print "NA"; else print sum }')
  echo "$ts,$lag" | tee -a "$out"
  sleep "$interval"
done
