#!/usr/bin/env bash
# GoKer 回归：对 gobench/goker/{nonblocking,blocking} 下每个内核跑 gorace，输出报告数。
# 用法: goker_regress.sh <gorace-binary> <gobench-root> [out-file]
# 例:   eval/goker_regress.sh /tmp/gorace-m3-bin /tmp/gobench/gobench /tmp/m3.txt
set -u
BIN="${1:?binary}"; ROOT="${2:?gobench root}"; OUT="${3:-/dev/stdout}"
: > "$OUT"
for split in nonblocking blocking; do
  d="$ROOT/goker/$split"
  [ -d "$d" ] || continue
  for k in "$d"/*/*; do
    [ -d "$k" ] || continue
    n=$("$BIN" "$k" 2>/dev/null | grep -c '^\[' || true)
    printf '%s/%s/%s\t%s\n' "$split" "$(basename "$(dirname "$k")")" "$(basename "$k")" "$n" >> "$OUT"
  done
done
sort -o "$OUT" "$OUT"
echo "wrote $(wc -l < "$OUT") kernels -> $OUT" >&2