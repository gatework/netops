#!/bin/sh
# Default to the four libraries. Set GATEWORK_CONSUMERS_DIR to a directory
# of candidate checkouts to include all 16 reviewed modules.
# Usage: check-consumers.sh [workspace|isolated|release] [module ...]
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
parent=$(dirname "$root")
tmp=$(mktemp -d "${TMPDIR:-/tmp}/netops-consumers.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
tmp=$(CDPATH= cd -- "$tmp" && pwd -P)
export GOWORK=off GOFLAGS=-mod=readonly
# The report directory is private and must be new. No part of the check
# writes a modfile, workspace or build output into a consumer checkout.
report=
if [ -n "${GATEWORK_REPORT_DIR:-}" ]; then
    (umask 077 && mkdir "$GATEWORK_REPORT_DIR")
    report=$(CDPATH= cd -- "$GATEWORK_REPORT_DIR" && pwd -P)
    export GATEWORK_REPORT_DIR="$report"
fi
mode=${1:-workspace}
if [ "$#" -gt 0 ]; then shift; fi
case "$mode" in
    workspace|isolated|release) ;;
    *) echo "usage: $0 [workspace|isolated|release] [module ...]" >&2; exit 2 ;;
esac
if [ "$#" -eq 0 ]; then
    set -- expect netops net-connector netparse
    if [ -n "${GATEWORK_CONSUMERS_DIR:-}" ]; then
        set -- "$@" go-standards bam go-netdisco go-zabbix fabric wireless baseline swtele bam-cli firemon netops-cli net-mcp
    fi
fi

# Read the actual go.mod metadata without loading (possibly unpublished)
# dependency graphs. Include only the requested modules and their local
# dependencies. Release builds never substitute a checkout for a version.
python3 - "$parent" "$tmp" "$mode" "$@" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys

parent, tmp = map(Path, sys.argv[1:3])
mode, *targets = sys.argv[3:]
consumers = Path(os.environ.get("GATEWORK_CONSUMERS_DIR") or parent).resolve()
business = {"fabric", "wireless", "baseline", "swtele", "bam-cli", "firemon", "motor"}
known = business | {"go-standards", "go-netdisco", "go-zabbix", "bam", "expect", "netops", "net-connector", "netparse", "netops-cli", "net-mcp"}
base = "github.com/gatework/"
legacy = base + "netops"
out = os.environ.get("GATEWORK_REPORT_DIR")
baseline = {}
sources = {}
requirements = {}
queue = list(targets)
while queue:
    name = queue.pop(0)
    if name not in known:
        sys.exit(f"unknown module: {name}")
    directory = (consumers if name in business else parent) / name
    if not (directory / "go.mod").is_file():
        sys.exit(f"missing module: {directory}")
    if name in requirements:
        continue
    mod = json.loads(subprocess.check_output(["go", "mod", "edit", "-json"], cwd=directory))
    path = mod["Module"]["Path"]
    if mod.get("Go") != "1.27.0":
        sys.exit(f"{name}: expected go 1.27.0")
    if path != base + name + ("/v2" if name == "netops" else ""):
        sys.exit(f"unexpected module path for {name}: {path}")
    deps = {item["Path"]: item["Version"] for item in mod.get("Require") or []}
    if legacy in deps:
        sys.exit(f"{name}: netops v1 dependency is forbidden")
    if mod.get("Replace"):
        sys.exit(f"{name}: persistent replace directives are forbidden")
    if mode == "release" and name in business and not (directory / ".git").exists():
        sys.exit(f"{name}: release checks require the actual migrated repository")
    if out:
        head = None
        if (directory / ".git").exists():
            def git(*args):
                return subprocess.check_output(["git", *args], cwd=directory)
            head = git("rev-parse", "HEAD").decode().strip()
            files = git("ls-files", "-z", "--cached", "--others", "--exclude-standard").decode().split("\0")
        else:
            files = [str(p.relative_to(directory)) for p in directory.rglob("*") if p.is_file()]
        digest = hashlib.sha256()
        for rel in sorted(set(files)):
            src = directory / rel
            if not rel or not src.is_file():
                continue
            digest.update(rel.encode() + b"\0")
            digest.update(hashlib.sha256(src.read_bytes()).digest())
        baseline[name] = {"module": path, "commit": head, "tree_sha256": digest.hexdigest(), "require": deps}
    sources[path] = directory
    requirements[name] = deps
    (tmp / (name + ".dir")).write_text(str(directory))
    if mode != "release":
        for dep in deps:
            if dep.startswith(base):
                local = dep[len(base):].split("/")[0]
                if local not in known:
                    sys.exit(f"{name}: unregistered suite module: {dep}")
                if local not in requirements:
                    queue.append(local)

if mode != "release":
    for name, deps in requirements.items():
        for path in deps:
            if path.startswith(base) and path[len(base):].split("/")[0] in known and path not in sources:
                sys.exit(f"{name}: checkout does not declare {path}")

if out:
    summary = {"mode": mode, "targets": targets, "modules": baseline,
               "device_qualification": "not_assessed", "toolchain": subprocess.check_output(["go","version"], text=True).strip()}
    (Path(out) / "inputs.json").write_text(json.dumps(summary, sort_keys=True, indent=2) + "\n")

if mode == "workspace":
    subprocess.run(["go", "work", "init", *sources.values()], check=True, cwd=tmp)
    # A workspace main module cannot be replaced at every version. Replace
    # each required pin explicitly so local development also works offline.
    pins = {(dep, v) for deps in requirements.values() for dep, v in deps.items() if dep in sources}
    if pins:
        flags = [f"-replace={dep}@{v}={sources[dep]}" for dep, v in sorted(pins)]
        subprocess.run(["go", "work", "edit", *flags, tmp / "go.work"], check=True, cwd=tmp)
elif mode == "isolated":
    for name in targets:
        directory = Path((tmp / (name + ".dir")).read_text())
        file = tmp / (name + ".mod")
        shutil.copyfile(directory / "go.mod", file)
        if (directory / "go.sum").is_file():
            shutil.copyfile(directory / "go.sum", file.with_suffix(".sum"))
        replacements = [f"-replace={path}={src}" for path, src in sources.items() if src != directory]
        if replacements:
            subprocess.run(["go", "mod", "edit", f"-modfile={file}", *replacements], check=True, cwd=directory)
PY

if [ "$mode" = workspace ]; then export GOWORK="$tmp/go.work"; fi
run() {
    module=$1
    cd "$(cat "$tmp/$module.dir")"
    if [ "$mode" = isolated ]; then
        file="$tmp/$module.mod"
        go mod tidy -modfile="$file"
        # Child processes (such as CLI tests rebuilding their own executable)
        # must resolve the same candidates. GOFLAGS tokenizes quoted arguments.
        export GOFLAGS="-mod=readonly \"-modfile=$file\""
    elif [ "$mode" = release ]; then
        go mod tidy -diff
        go mod verify
    fi
    go list -deps -test -export -f '{{with .Module}}{{.Path}} {{.Version}}{{if .Replace}} => {{.Replace.Path}}{{end}}{{end}}' ./... > "$tmp/$module.deps"
    if grep -Eq '^github.com/gatework/netops[[:space:]]' "$tmp/$module.deps"; then
        echo "$module: netops v1 remains in the dependency graph" >&2
        return 1
    fi
    if [ -n "$report" ]; then
        LC_ALL=C sort -u "$tmp/$module.deps" > "$report/$module.modules"
    fi
    case "$module" in
        netops-cli) entry=netops ;;
        net-mcp) entry=net-mcp ;;
        *) entry= ;;
    esac
    if [ -n "$entry" ]; then
        go build -o "$tmp/entry" "./cmd/$entry"
        go version -m "$tmp/entry" > "$tmp/$module.build"
        if [ -n "$report" ]; then cp "$tmp/$module.build" "$report/$module.build"; fi
        if ! grep -Eq 'dep[[:space:]]+github.com/gatework/netops/v2[[:space:]]' "$tmp/$module.build" ||
            grep -Eq 'dep[[:space:]]+github.com/gatework/netops[[:space:]]' "$tmp/$module.build"; then
            echo "$module: unexpected netops linkage" >&2
            return 1
        fi
    fi
    go build ./...
    go vet ./...
    # Isolate transport deadlines and device lock tests from other suites.
    p=${TEST_PARALLELISM:-3}
    case "$module" in expect|net-connector|firemon) p=1 ;; esac
    go test -p "$p" -parallel "$p" -race -shuffle=on -count=1 -timeout 10m ./...
}
failed=0
for m in "$@"; do
    echo "==> $mode $m"
    set +e
    if [ -n "$report" ]; then
        (set -ex; run "$m") > "$report/$m.log" 2>&1
        status=$?
        cat "$report/$m.log"
        printf '%s %s\n' "$m" "$status" >> "$report/exit-codes"
    else
        (set -e; run "$m")
        status=$?
    fi
    set -e
    if [ "$status" -ne 0 ]; then
        echo "FAIL $mode $m" >&2
        failed=1
    else
        echo "PASS $mode $m"
    fi
done
if [ -n "$report" ]; then
    python3 - "$report" <<'PY'
from pathlib import Path
import json
import sys
out = Path(sys.argv[1])
data = json.loads((out / "inputs.json").read_text())
data["results"] = {}
for line in (out / "exit-codes").read_text().splitlines():
    name, code = line.split()
    lines = (out / (name + ".log")).read_text(errors="replace").splitlines()
    data["results"][name] = {
        "exit": int(code),
        "passed_packages": sum(s.startswith("ok  ") for s in lines),
        "untested_packages": sum(s.startswith("? ") and "[no test files]" in s for s in lines),
        "failed_packages": sum(s.startswith("FAIL\t") for s in lines),
    }
data["passed"] = all(r["exit"] == 0 for r in data["results"].values())
(out / "report.json").write_text(json.dumps(data, sort_keys=True, indent=2) + "\n")
PY
fi
exit "$failed"
