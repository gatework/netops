#!/usr/bin/env python3
"""Check the user-visible NetOps CLI contract against one or more built binaries."""
import argparse
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import tempfile

COMMAND = re.compile(r"^  ([a-z][a-z0-9-]*) +\S")
COMMON = {"settings", "cache", "snapshot", "completion"}
CHANGE_TOOLS = {"baseline", "fabric", "firemon", "netops"}


def check(binary, home):
    env = {"HOME": home, "PATH": os.defpath, "TERM": "dumb", "NO_COLOR": "1"}

    def run(*args, code=0, failure_schema=None):
        p = subprocess.run([str(binary), *args], stdin=subprocess.DEVNULL, capture_output=True,
                           cwd=home, env=env, encoding="utf-8", timeout=10)
        if p.returncode != code or (code == 0 and p.stderr) or (code == 2 and failure_schema is None and p.stdout):
            raise ValueError(f"{binary.name} {' '.join(args)}: exit {p.returncode}, stderr {p.stderr[:240]!r}")
        if failure_schema:
            doc = json.loads(p.stdout)
            issues = doc.get("issues") or []
            if doc.get("schema") != failure_schema or not issues or issues[0].get("code") != "invalid_arguments" or issues[0].get("exit_code") != code:
                raise ValueError(f"{binary.name}: missing structured argument error for {failure_schema}")
        return p.stdout

    help_text = run("--help")
    name = run("--version").split()[0]
    if name != binary.name or run() != help_text:
        raise ValueError(f"{binary}: inconsistent version or default help")
    def sections(content):
        heading = ""
        children = {}
        examples = []
        for line in content.splitlines():
            if line and not line[0].isspace():
                heading = line
                continue
            if heading == "示例：" and line.lstrip().startswith(name + " "):
                examples.append(shlex.split(line.strip()))
            elif heading not in ("用法：", "示例：", "操作选项：", "全局参数："):
                if item := COMMAND.match(line):
                    child = item[1]
                    if child in children:
                        raise ValueError(f"{name}: {child} listed twice")
                    children[child] = heading
        return children, examples

    children, examples = sections(help_text)
    if len(examples) < 2 or children.get("help") != "其他命令：" or children.get("completion") != "其他命令：":
        raise ValueError(f"{name}: missing root examples or help/completion section")

    paths = set()
    def walk(path, content):
        paths.add(path)
        children, examples = sections(content)
        for child in children:
            route = (*path, child)
            if route in paths:
                raise ValueError(f"{name}: repeated command {route}")
            walk(route, run(*route, "--help"))
        for example in examples:
            # Resolve examples without opening files, contacting devices or writing.
            if "--" not in example and not any(token in example for token in ("|", ">", "&&", ";")):
                run(*example[1:], "--help")

    walk((), help_text)
    expected = {(c,) for c in COMMON} | {("cache","import"), ("cache","status"), ("snapshot","list"),
               ("snapshot","show"), ("settings","show"), ("settings","validate"), ("settings","import")}
    if name in CHANGE_TOOLS:
        expected.add(("change",))
    if ("change",) in paths:
        help_change = run("change", "--help")
        for action in ("plan", "show", "apply", "verify", "confirm"):
            if not re.search(rf"^\s+(?:-\w,\s+)?--{action}(?=[ ,=\t]|$)", help_change, re.MULTILINE):
                raise ValueError(f"{name}: change is missing --{action}")
        if any(len(path) > 1 and path[0] == "change" for path in paths):
            raise ValueError(f"{name}: change actions must be flags")
        digest = "a" * 64
        before = set(Path(home).rglob("*"))
        # These calls run offline with closed stdin and an empty home.
        # Every conflict must be rejected before reading a plan or opening an attempt.
        for args in (
            (),
            ("--plan=false",),
            ("--apply=",),
            ("--show=",),
            ("--show", "--plan"),
            ("--verify=",),
            ("--plan", "--show", digest),
            ("--apply", digest, "--verify", "attempt", "--confirm", digest),
            ("--show", digest, "--confirm", digest),
            ("--verify", "invalid-attempt"),
            ("--apply", digest),
            ("--apply", digest, "--confirm", digest[:12]),
            ("--apply", digest, "--confirm", "b" * 64),
            ("--apply", digest[:12], "--confirm", digest[:12]),
            ("plan",),
            ("show", digest),
            ("apply", digest, "--confirm", digest),
            ("verify", "attempt"),
        ):
            run("change", *args, code=2)
        run("help", "change", "apply", code=2)
        if set(Path(home).rglob("*")) != before:
            raise ValueError(f"{name}: rejected change arguments modified local state")
    if missing := expected - paths:
        raise ValueError(f"{name}: missing {sorted(missing)}")
    # With the reader gone before exec, the first help write is guaranteed
    # to fail. Each binary should exit through the ordinary output error path.
    reader, writer = os.pipe()
    os.close(reader)
    with os.fdopen(writer, "wb") as sink:
        broken = subprocess.run([str(binary), "--help"], cwd=home, env=env,
                                stdin=subprocess.DEVNULL, stdout=sink,
                                stderr=subprocess.PIPE, timeout=10)
    if broken.returncode != 1 or not broken.stderr:
        raise ValueError(f"{name}: closed output pipe returned {broken.returncode}")
    for flags in (("--format", "json"), ("--json",)):
        data = json.loads(run("settings", "show", *flags))
        if data.get("schema") != f"{name}.settings.show.v1" or not data.get("generated") or "result" not in data:
            raise ValueError(f"{name}: invalid settings result")
    run("settings", "show", "--format", "text", "--json", code=2, failure_schema=f"{name}.settings.show.v1")
    run("settings", "show", "--not-an-option", code=2)
    run("cache", "unknown-subcommand", "--help", code=2)
    run("help", "unknown-subcommand", code=2)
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
