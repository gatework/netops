#!/bin/sh
# Validate sibling modules as unpublished sources, independent candidates,
# or their real released dependency graphs. Never edits a sibling go.mod.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
parent=$(dirname "$root")
tmp=$(mktemp -d "${TMPDIR:-/tmp}/netops-consumers.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
cd "$tmp"
tmp=$(pwd -P)
export GOWORK=off GOFLAGS=-mod=readonly
modules="expect netops net-connector netparse fabric wireless baseline swtele bam-cli firemon motor netops-cli net-mcp"
mode=${1:-workspace}
if [ "$#" -gt 0 ]; then shift; fi
if [ "$#" -eq 0 ]; then set -- $modules; fi
for m in "$@"; do
    case " $modules " in
        *" $m "*) ;;
        *) echo "unknown module: $m" >&2; exit 2 ;;
    esac
done
if [ "$mode" = workspace ]; then
    go work init
    export GOWORK="$tmp/go.work"
    for m in $modules; do go work use "$parent/$m"; done
elif [ "$mode" != isolated ] && [ "$mode" != release ]; then
    echo "usage: $0 [workspace|isolated|release] [module ...]" >&2
    exit 2
fi
run() {
    module=$1
    cd "$parent/$module"
    flags=
    # Alternate modfiles exist only during this process. The temporary
    # dependency graph may contain Go's automatic local placeholder version.
    if [ "$mode" = isolated ]; then
        file="$tmp/$module.mod"
        cp go.mod "$file"
        if [ -f go.sum ]; then cp go.sum "$tmp/$module.sum"; fi
        for dep in $modules; do
            if [ "$dep" != "$module" ]; then
                go mod edit -modfile="$file" "-replace=github.com/gatework/$dep=$parent/$dep"
            fi
        done
        go mod tidy -modfile="$file"
        flags="-modfile=$file"
    elif [ "$mode" = release ]; then
        go mod tidy -diff
        go mod verify
    fi
    go list -deps -test -export ${flags:+"$flags"} ./... >/dev/null
    go build ${flags:+"$flags"} ./...
    go vet ${flags:+"$flags"} ./...
    # Isolate transport deadlines and device lock tests from other suites.
    p=${TEST_PARALLELISM:-3}
    case "$module" in expect|net-connector|firemon) p=1 ;; esac
    go test ${flags:+"$flags"} -p "$p" -parallel "$p" -race -shuffle=on -count=1 -timeout 10m ./...
}
failed=0
for m in "$@"; do
    echo "==> $mode $m"
    set +e
    (set -e; run "$m")
    status=$?
    set -e
    if [ "$status" -ne 0 ]; then
        echo "FAIL $mode $m" >&2
        failed=1
    else
        echo "PASS $mode $m"
    fi
done
exit "$failed"
