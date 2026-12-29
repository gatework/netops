#!/usr/bin/env python3
"""Check the purpose-first layout across a sibling checkout and a built NetOps CLI."""
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

MODULES = ("netops", "netops-cli", "net-mcp", "baseline", "fabric",
           "wireless", "swtele", "firemon", "bam-cli")
RULES = (
    (re.compile(r'snapshot\.(?:ImportSet|OpenSet|OpenBoundSet|SetIDs)\('), "pass a snapshot root explicitly"),
    (re.compile(r'filepath.Join\([^\n]*,\s*"(?:data|cache|logs|run)",'), "use a layout accessor"),
    (re.compile(r'os\.(?:CreateTemp|MkdirTemp)\(\s*""'), "bind scratch files to the module run directory"),
    (re.compile(r'environment\.(?:Path|Publish\w*|IndexChange)\([^\n]*\.DataRoot\('), "use DatabaseTarget"),
)


def check_sources(work, resolved):
    """A release check uses the modules selected by Go, including the gateway."""

    problems = []
    for module in MODULES:
        base = work / module
        if resolved:
            path = "github.com/gatework/" + ("netops/v2" if module == "netops" else module)
            base = Path(subprocess.check_output(
                ["go", "list", "-m", "-f", "{{.Dir}}", path], text=True).strip())
        if not (base / "go.mod").is_file():
            raise SystemExit(f"missing module {base}")
        # Only the shared implementation is allowed to construct managed roots.
        if (base / ".git").exists():
            files = subprocess.check_output(
                ["git", "ls-files", "-z", "-co", "--exclude-standard", "--", "*.go"],
                cwd=base, text=True).split("\0")
        else:
            files = [str(p.relative_to(base)) for p in base.rglob("*.go")]
        for file in files:
            if not file or file.endswith("_test.go") or "testdata" in Path(file).parts:
                continue
            if module == "netops" and file.startswith("internal/layout/"):
                continue
            body = (base / file).read_text()
            for rx, message in RULES:
                for match in rx.finditer(body):
                    line = body.count("\n", 0, match.start()) + 1
                    problems.append(f"{module}/{file}:{line} {message}")
    if problems:
        raise SystemExit("\n".join(problems))


def check_startup(binary, home):
    """Run the native entry point with only our isolated, synthetic settings."""
    root = home / ".gatework"

    def invoke(*args, code=0, **overrides):
        env = {"HOME": str(home), "PATH": os.defpath, "NO_COLOR": "1", **overrides}
        response = subprocess.run([binary, *args], cwd=home, env=env, stdin=subprocess.DEVNULL,
                                  capture_output=True, text=True, timeout=30)
        assert response.returncode == code, (args, response.stdout, response.stderr)
        doc = json.loads(response.stdout)
        assert doc["schema"] == "gatework.operation.v2"
        return doc

    # A global flag value must never masquerade as a subcommand.
    assert not invoke("--format", "json", "settings", "paths")["result"]["initialized"]
    assert not root.exists()
    for name in ("lab", "stage"):
        invoke("--format", "json", "settings", "init", "--environment", name)
        inventory = root / "environments" / name / "config" / "inventory.yml"
        inventory.write_text(f"devices: [{{id: {name}, name: {name}, mgmt: 192.0.2.1, platform: cisco_ios}}]\n")

    marker = root / "gatework.yml"
    marker.write_text(marker.read_text().replace("enabled: false", "enabled: true"))
    assert "enabled: true" in marker.read_text()

    def tree():
        return {p.relative_to(root): p.stat().st_mtime_ns for p in root.rglob("*")}

    before = tree()
    for cmd in ("paths", "doctor", "show", "validate"):
        for args in (("--format", "json", "settings", cmd), ("settings", cmd, "--json")):
            assert invoke(*args)["operation"] == "netops.settings." + cmd
            assert tree() == before, f"read-only diagnostics changed files: {args}"

    query = ("inventory", "list", "--offline", "--json")
    for invalid in (("--environment=",), ("--environment", ""), ("--environment", "missing"),
                    ("--environment", "../other")):
        result = invoke(*query, *invalid, code=2, GATEWORK_ENVIRONMENT="stage")
        assert result["result"] is None and result["issues"][0]["field"] == "environment"
    assert tree() == before
    for flags, expected in (((), "stage"), (("--environment=lab",), "lab")):
        result = invoke(*query, *flags, GATEWORK_ENVIRONMENT="stage")
        assert [t["device"]["id"] for t in result["result"]["targets"]] == [expected]
        logs = root / "environments" / expected / "logs" / "netops"
        assert any(logs.glob("diagnostic-*.jsonl"))
    invalid = invoke(*query, code=2, GATEWORK_LOG_LEVEL="not-a-level")
    assert invalid["issues"][0]["field"] == "GATEWORK_LOG_LEVEL"


def check_binary(binary, home):
    env = {"HOME": str(home), "PATH": os.defpath, "NO_COLOR": "1"}
    root = home / ".gatework"

    def settings(*args, code=0):
        response = subprocess.run([binary, "settings", *args, "--json"],
                                  cwd=home, env=env, capture_output=True, text=True, timeout=30)
        assert response.returncode == code, (args, response.stdout, response.stderr)
        doc = json.loads(response.stdout)
        assert doc["schema"] == "gatework.operation.v2" and doc["operation"] == "netops.settings." + args[0]
        return doc["result"]

    assert not settings("paths")["initialized"] and not root.exists()
    root.mkdir(mode=0o700)
    old = root / "netops.yml"
    old.write_text("directory: /omitted\n")
    settings("init", code=2)
    result = settings("migrate", "--from-config", str(root), "--dry-run")
    assert result["dry_run"] and "/omitted" not in json.dumps(result)
    assert list(root.iterdir()) == [old] and old.read_text() == "directory: /omitted\n"
    root.rename(home / "history")
    settings("init", "--environment", "lab")
    settings("init", "--environment", "prod")
    (home / "netops.yml").write_text("this: [invalid")
    settings("validate", "--all-environments")
    report = settings("doctor")
    assert report["layout_version"] == 4 and report["environment"] == "lab"
    for row in report["paths"]:
        purpose, app, path = row["purpose"], row["module"], Path(row["path"])
        base = root / "environments" / "lab"
        assert path.is_relative_to(root)
        if purpose in ("logs", "run", "cache"):
            assert row["disposable"] and path == base / purpose / app and not path.exists()
        elif purpose in ("leases", "config", "artifacts", "database", "secrets"):
            assert not row["disposable"]
        else:
            assert path == base / "data" / purpose / app
    assert not any(r["module"] == "bam" and r["purpose"] == "cache" for r in report["paths"])
    config = base / "config"
    (config / "net-mcp").mkdir(mode=0o700)
    policy = config / "net-mcp" / "policy.yml"
    policy.write_text("version: 1\n")
    (config / "net-mcp.yml").write_text("version: 1\npolicy: net-mcp/policy.yml\n")
    (config / "net-mcp.yml").chmod(0o600)
    (config / "known_hosts").touch(mode=0o600)
    (base / "artifacts").mkdir(mode=0o700)
    artifact = base / "artifacts" / "sample.txt"
    artifact.write_text("synthetic")
    assert (base / "secrets").stat().st_mode & 0o777 == 0o700
    example = base / "secrets/devices.env"
    assert example.stat().st_mode & 0o777 == 0o600
    assert all(line.startswith("#") for line in example.read_text().splitlines())
    transfer = settings("paths", "--transfer")["paths"]
    assert all(row["purpose"] not in {"leases","secrets","logs","run","cache","security","recordings"}
               for row in transfer)
    copy = home / "transfer"
    for row in transfer:
        src = Path(row["path"])
        dst = copy / src.relative_to(root)
        if not src.exists():
            continue
        dst.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        if src.is_dir():
            shutil.copytree(src, dst)
        else:
            shutil.copy2(src, dst)
    for directory in [copy, *copy.rglob("*")]:
        if directory.is_dir():
            directory.chmod(0o700)
    assert not (copy / base.relative_to(root) / "secrets").exists()
    for original in [config / "inventory.yml", config / "known_hosts", policy, artifact]:
        assert (copy / original.relative_to(root)).read_bytes() == original.read_bytes()
    env["GATEWORK_HOME"] = str(copy)
    settings("validate", "--all-environments")
    settings("doctor")
    moved = home / "new-root"
    root.rename(moved)
    env["GATEWORK_HOME"] = str(moved)
    report = settings("doctor", "--environment", "prod")
    assert report["environment"] == "prod" and all(Path(x["path"]).is_relative_to(moved) for x in report["paths"])
    assert not root.exists()


if __name__ == "__main__":
    if not __debug__:
        raise SystemExit("layout checks require assertions")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--workspace", type=Path, default=Path(__file__).resolve().parents[2])
    parser.add_argument("--netops", type=Path)
    parser.add_argument("--resolved", action="store_true", help="check the selected Go modules from net-mcp")
    args = parser.parse_args()
    check_sources(args.workspace, args.resolved)
    if args.netops:
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp).resolve()
            startup = home / "startup"
            startup.mkdir(mode=0o700)
            check_startup(args.netops.resolve(), startup)
            check_binary(args.netops.resolve(), home)
    print("Gatework layout checks passed")
