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
CHANGE_TOOLS = {"baseline", "fabric", "firemon", "netops", "bam"}
RESULT_VERSIONS = {"firemon.settings.show": 2}


def operation_document(output, operation, status):
    doc = json.loads(output)
    if (not isinstance(doc, dict) or doc.get("schema") != "gatework.operation.v2"
            or doc.get("operation") != operation or type(doc.get("result_version")) is not int
            or doc["result_version"] != RESULT_VERSIONS.get(operation, 1) or doc.get("status") != status
            or not isinstance(doc.get("request_id"), str) or not doc["request_id"].strip()
            or not doc.get("generated") or "result" not in doc or "evidence" not in doc
            or not isinstance(doc.get("issues"), list) or not isinstance(doc.get("next_actions"), list)):
        raise ValueError(f"{operation}: invalid v2 operation document ({status})")
    return doc


def check(binary, home):
    env = {"HOME": home, "PATH": os.defpath, "TERM": "dumb", "NO_COLOR": "1"}

    root = Path(home) / ".gatework"
    root.mkdir(mode=0o700)
    marker = root / "gatework.yml"
    marker.write_text("layout_version: 4\n", encoding="utf-8")
    marker.chmod(0o600)

    def run(*args, code=0, failure_operation=None, config_field=None):
        p = subprocess.run([binary.name, *args], executable=str(binary), stdin=subprocess.DEVNULL, capture_output=True,
                           cwd=home, env=env, encoding="utf-8", timeout=10)
        if p.returncode != code or (code == 0 and p.stderr) or (code == 2 and failure_operation is None and p.stdout):
            raise ValueError(f"{binary.name} {' '.join(args)}: exit {p.returncode}, stderr {p.stderr[:240]!r}")
        if failure_operation:
            status, issue = ("invalid", "invalid_arguments") if code == 2 else ("failed", "operation_failed")
            if config_field:
                issue = "invalid_config"
            doc = operation_document(p.stdout, failure_operation, status)
            issues = doc["issues"]
            if (doc["result"] is not None or not issues or not isinstance(issues[0], dict)
                    or issues[0].get("code") != issue or issues[0].get("exit_code") != code
                    or (config_field and issues[0].get("field") != config_field)):
                raise ValueError(f"{binary.name}: missing structured error for {failure_operation}")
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
                heading = line.rstrip("：")
                continue
            if heading == "示例" and line.lstrip().startswith(name + " "):
                example = line.strip()
                if name == "bam":
                    example = re.split(r"  +", example, maxsplit=1)[0]
                examples.append(shlex.split(example))
            elif heading not in ("用法", "示例", "操作选项", "全局参数", "选项", "全局选项"):
                if item := COMMAND.match(line):
                    child = item[1]
                    if child in children:
                        raise ValueError(f"{name}: {child} listed twice")
                    children[child] = heading
        return children, examples

    children, examples = sections(help_text)
    if name == "bam":
        # BAM has an API-specific help page and a local config command.
        # The help topic itself is hidden from its command list.
        run("help", "config")
        help_ok = children.get("completion") == "更多功能"
    else:
        expected_section = "其他命令" if name == "firemon" else "帮助与工具"
        help_ok = children.get("help") == children.get("completion") == expected_section
        if help_text.count("https://github.com/gatework") != 1:
            raise ValueError(f"{name}: missing or duplicate project URL")
    if len(examples) < 2 or not help_ok:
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
    if name == "bam":
        expected = {("config",), ("config", "show"), ("config", "check"), ("completion",)}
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
        conflicts = (
            (),
            ("--plan", "--show", digest),
            ("--apply", digest, "--verify", "attempt", "--confirm", digest),
        )
        # The same reference and confirmation contract applies to BAM's
        # API object parser, including before any environment exists.
        device_errors = (
            ("--plan=false",),
            ("--apply=",),
            ("--show=",),
            ("--show", "--plan"),
            ("--verify=",),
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
        )
        for args in conflicts:
            run("change", *args, code=2)
        for args in device_errors:
            if name == "bam":
                action = args[0].partition("=")[0]
                operation = "bam.change." + action[2:] if action.startswith("--") else "bam.change"
                run("change", *args, "--json", code=2, failure_operation=operation)
            else:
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
    command = "config" if name == "bam" else "settings"
    if name == "bam":
        config = root / "environments" / "default" / "config" / "bam.yml"
        config.parent.mkdir(parents=True, exist_ok=True)
        config.write_text("bam: {url: https://bam.example.test, configuration_id: 1}\n", encoding="utf-8")
    operation = f"{name}.{command}.show"
    for flags in (("--format", "json"), ("--json",)):
        data = operation_document(run(command, "show", *flags), operation, "ok")
        if data["result"] is None or data["issues"]:
            raise ValueError(f"{name}: invalid settings result")
    operation_document(run("--format", "json", command, "show"), operation, "ok")
    for empty in (("--environment=",), ("--environment", "")):
        run(command, "show", *empty, "--json", code=2, failure_operation=operation,
            config_field="environment")
    run(command, "show", "--format", "text", "--json", code=2, failure_operation=operation)
    run(command, "show", "--json", "--not-an-option", code=2, failure_operation=operation)
    run(command, "show", "--not-an-option", code=2)
    run("help", "unknown-subcommand", code=2)
    if name == "bam":
        run("config", "check")
        return len(paths)
    run("cache", "unknown-subcommand", "--help", code=2)
    run("snapshot", "show", "invalid-id", code=2)
    run("cache", "import", str(Path(home) / "missing"), code=2)
    profiles = root / "environments" / "lab" / "config"
    profiles.mkdir(parents=True, exist_ok=True)
    (profiles / "environment.yml").write_text("inventory: devices.yml\n", encoding="utf-8")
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
            print(f"{file.name}: {count} help pages; gatework.operation.v2 settings JSON and exit codes OK")


if __name__ == "__main__":
    main()
