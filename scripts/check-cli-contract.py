#!/usr/bin/env python3
"""Check the user-visible NetOps CLI contract against one or more built binaries."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

SECTIONS = ("查询与定位：", "检查与分析：", "采集与数据：", "变更管理：", "设置与工具：")
COMMAND = re.compile(r"^  ([a-z][a-z0-9-]*) {2,}\S")
COMMON = {"settings", "cache", "snapshot", "completion"}


def check(binary, home):
    env = {"HOME": home, "PATH": os.defpath, "TERM": "dumb", "NO_COLOR": "1"}

    def run(*args, code=0):
        p = subprocess.run([str(binary), *args], stdin=subprocess.DEVNULL, capture_output=True,
                           cwd=home, env=env, encoding="utf-8", timeout=10)
        if p.returncode != code or (code == 0 and p.stderr) or (code == 2 and p.stdout):
            raise ValueError(f"{binary.name} {' '.join(args)}: exit {p.returncode}, stderr {p.stderr[:240]!r}")
        return p.stdout

    help_text = run("--help")
    name = run("--version").split()[0]
    if name != binary.name or run() != help_text:
        raise ValueError(f"{binary}: inconsistent version or default help")
    active = [line for line in help_text.splitlines() if line in SECTIONS]
    if active != [s for s in SECTIONS if s in active] or "设置与工具：" not in active:
        raise ValueError(f"{name}: help sections missing or out of order")

    paths = set()
    def walk(path, content):
        paths.add(path)
        for line in content.splitlines():
            item = COMMAND.match(line)
            if item and item[1] != name:
                child = (*path, item[1])
                if child not in paths:
                    walk(child, run(*child, "--help"))

    walk((), help_text)
    expected = {(c,) for c in COMMON} | {("cache","import"), ("cache","status"), ("snapshot","list"),
               ("snapshot","show"), ("settings","show"), ("settings","validate"), ("settings","import")}
    if ("change",) in paths:
        expected.update(("change", c) for c in ("plan", "show", "apply", "verify"))
    if missing := expected - paths:
        raise ValueError(f"{name}: missing {sorted(missing)}")
    for flags in (("--format", "json"), ("--json",)):
        data = json.loads(run("settings", "show", *flags))
        if data.get("schema") != f"{name}.settings.show.v1" or not data.get("generated") or "result" not in data:
            raise ValueError(f"{name}: invalid settings result")
    run("settings", "show", "--format", "text", "--json", code=2)
    run("settings", "show", "--not-an-option", code=2)
    run("snapshot", "show", "invalid-id", code=2)
    run("cache", "import", str(Path(home) / "missing"), code=2)
    profiles = Path(home) / ".gatework" / "environments"
    profiles.mkdir(parents=True, exist_ok=True)
    (profiles / "lab.yml").write_text("inventory: devices.yml\n", encoding="utf-8")
    (profiles / "devices.yml").write_text("devices: []\n", encoding="utf-8")
    run("snapshot", "show", "a" * 64, "--environment", "lab", code=1)
    return len(paths)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("binaries", type=Path, nargs="+")
    args = cli.parse_args()
    for file in args.binaries:
        with tempfile.TemporaryDirectory() as home:
            try:
                count = check(file.resolve(strict=True), home)
            except (OSError, ValueError, subprocess.TimeoutExpired, IndexError) as err:
                cli.exit(1, f"{err}\n")
            print(f"{file.name}: {count} help pages; settings JSON and exit codes OK")


if __name__ == "__main__":
    main()
