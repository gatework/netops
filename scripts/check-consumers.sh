#!/bin/sh
# Verify local, unpublished sources without changing module pins or checksums.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
parent=$(dirname "$root")
tmp=$(mktemp -d "${TMPDIR:-/tmp}/netops-consumers.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
cd "$tmp"
tmp=$(pwd -P)
export GOWORK=off GOFLAGS=-mod=readonly
go work init "$root"
export GOWORK="$tmp/go.work"
set --
for module in net-connector baseline fabric wireless firemon swtele bam-cli netops-cli motor net-mcp; do
    go work use "$parent/$module"
    if [ "$module" != net-connector ] && [ "$module" != firemon ]; then
        set -- "$@" "$parent/$module/..."
    fi
done

# Isolate transport deadlines and Firemon’s physical-device lock tests.
# The CLI and SDK still run concurrently within the same test.
go test -p 1 -parallel 1 -timeout 10m "$parent/net-connector/..." "$parent/firemon/..."
cd "$parent/wireless"
if [ -f development/netops-next.json ]; then
    set -- -overlay=development/netops-next.json "$@"
fi
go test -tags netops_next -parallel 2 -p "${TEST_PARALLELISM:-3}" -timeout 10m "$@"
