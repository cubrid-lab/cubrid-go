#!/usr/bin/env bash
# Use one commit of the driver as an outside program does, and run a query with it.
#
# Usage: scripts/consumer_test.sh <40-hex commit>
#
# Works in an empty module without a `replace` line. The commit must be pushed. The module is
# fetched from GitHub directly (GOPRIVATE), so the module proxy and the checksum database never see
# a commit that is not released.
set -euo pipefail

commit=${1:?commit}
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || { echo "::error::not a full commit: $commit"; exit 1; }
module=github.com/cubrid-lab/cubrid-go
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)

export GOPRIVATE=$module GOFLAGS=-mod=mod GOMODCACHE="$work/cache" GOWORK=off
trap 'go clean -modcache' EXIT
mkdir "$work/app"
cp "$here/serverversion/main.go" "$work/app/"
cd "$work/app"
go mod init example.com/consumer
go get "$module@$commit"

resolved=$(go list -m "$module")
modules=$(go list -m all | wc -l)
echo "resolved: $resolved"
[[ "$resolved" == *"${commit:0:12}"* ]] || { echo "::error::$resolved is not commit $commit"; exit 1; }
[ "$modules" -eq 2 ] || { echo "::error::the driver pulls in other modules:"; go list -m all; exit 1; }
# readonly: with -mod=mod, go would add the separate dialector module here.
if GOFLAGS=-mod=readonly go list "$module/dialector" >/dev/null 2>&1; then
  echo "::error::the driver module contains the dialector package"
  exit 1
fi
go vet .
# Assigned first: a failure inside the arguments of echo would not stop the script.
server=$(go run .)
echo "consumer query result: $server"
