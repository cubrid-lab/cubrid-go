#!/usr/bin/env bash
# Run the live tests and fail unless they really ran against the expected server.
#
# Usage: scripts/live_tests.sh <expected version, for example 11.4> <evidence file>
#
# CUBRID_GO_TEST_DSN names the server (default: see integration_test.go). The run fails when a test
# fails, when no live test passed, when one was skipped, or when the server is another version. The
# evidence file gets the commit, the Go version, the server version and the name of every live test
# that passed.
set -euo pipefail

expected=${1:?expected server version, for example 11.4}
evidence=${2:?evidence file}
results=$(mktemp)
trap 'rm -f "$results"' EXIT

status=0
go test -race -json -count=1 -run Integration ./... > "$results" || status=$?
jq -r 'select(.Action == "output") | .Output' "$results"

# Subtests are left out: TestOwnedTableFixtureIntegration/stops_after_an_error skips itself on purpose.
top='select(.Test != null and (.Test | contains("/") | not))'
passed=$(jq -r "$top | select(.Action == \"pass\" and (.Test | test(\"Integration\"))) | .Test" "$results" | sort)
skipped=$(jq -r "$top | select(.Action == \"skip\") | .Test" "$results" | sort)
server=$(go run ./scripts/serverversion)
count=$(grep -c . <<< "$passed" || true)

{
  echo "### Live tests, CUBRID $expected"
  echo
  echo "- Commit: $(git rev-parse HEAD)"
  echo "- Go: $(go version)"
  echo "- Server: $server"
  echo "- Passed: $count"
  echo
  sed 's/^./- &/' <<< "$passed"
} > "$evidence"

[ "$status" -eq 0 ] || { echo "::error::go test failed (exit $status)"; exit 1; }
[ "$count" -gt 0 ] || { echo "::error::no live test ran"; exit 1; }
[ -z "$skipped" ] || { echo "::error::skipped live tests: $skipped"; exit 1; }
[[ "$server" == "$expected".* ]] || { echo "::error::server is $server, expected $expected"; exit 1; }
echo "live tests passed on CUBRID $server: $count"
