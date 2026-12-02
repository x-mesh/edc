#!/usr/bin/env bash
# ci-test-shards.sh는 go test ./...를 대신한다. internal/edc 시험은 거의 차례로 돌아서 한 process로는 CPU를 놀린다.
# 시험 binary를 한 번 컴파일하고, 실행할 때 뽑은 시험 이름을 이름 순서대로 묶음마다 번갈아 넣어 동시에 돌린다.
# 시험을 더하거나 이름을 바꿔도 이 파일을 고칠 필요가 없다. 묶음이 돌린 시험을 모아 목록과 비교해, 빠진 시험이 있으면 실패한다.
# 저장소 root에서 실행한다. EDC_TEST_SHARDS로 묶음 수를 바꾼다. macOS runner의 bash 3.2에서도 돌게 쓴다.

set -euo pipefail

shards=${EDC_TEST_SHARDS:-4}
package=./internal/edc
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export LC_ALL=C

go test -c -o "$work/edc.test" "$package"

# 다른 package는 작아서 그대로 돌린다.
others=$(go list ./... | grep -v '/internal/edc$')
# shellcheck disable=SC2086 # package 경로는 공백이 없고 낱말마다 인자로 넘겨야 한다.
go test $others

cd "$package"
"$work/edc.test" -test.list '.*' | grep -E '^(Test|Example|Fuzz)' | sort > "$work/all"
if [ ! -s "$work/all" ]; then
	echo "no tests listed" >&2
	exit 1
fi
awk -v n="$shards" -v dir="$work" '{ file = dir "/shard" (NR - 1) % n; printf "%s%s", (seen[file]++ ? "|" : ""), $0 > file }' "$work/all"

# 비대화형 bash는 &로 띄운 process가 SIGINT를 무시한 채 시작하게 한다. 그러면 Ctrl-C를 보내는 시험이 실패하므로 job control을 켠다.
set -m
pids=()
names=()
for index in $(seq 0 $((shards - 1))); do
	[ -f "$work/shard$index" ] || continue
	# go test처럼 10분 제한을 건다. 시험 binary를 바로 부르면 제한이 없다.
	"$work/edc.test" -test.run "^($(cat "$work/shard$index"))\$" -test.count=1 -test.timeout=10m -test.v > "$work/out$index" 2>&1 &
	pids+=("$!")
	names+=("$index")
done

failed=0
started=$SECONDS
for index in "${!pids[@]}"; do
	if wait "${pids[$index]}"; then
		echo "shard ${names[$index]}: ok in $((SECONDS - started))s"
	else
		failed=1
		echo "shard ${names[$index]}: FAIL"
		grep -v -E '^(=== (RUN|PAUSE|CONT|NAME)|[[:space:]]*--- (PASS|SKIP))' "$work/out${names[$index]}" || true
	fi
done

# -test.v는 시작한 최상위 시험마다 "=== RUN   이름"을 쓴다. 하위 시험은 이름에 /가 있다.
sed -n 's/^=== RUN   \([^/]*\)$/\1/p' "$work"/out* | sort -u > "$work/ran"
missing=$(comm -23 "$work/all" "$work/ran")
if [ -n "$missing" ]; then
	echo "tests that no shard ran:" >&2
	echo "$missing" >&2
	failed=1
fi
if [ "$failed" -ne 0 ]; then
	exit 1
fi
echo "ok  	github.com/x-mesh/edc/internal/edc	$(wc -l < "$work/all" | tr -d ' ') tests in $shards shards"
