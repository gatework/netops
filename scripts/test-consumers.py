"""Offline smoke tests for the multi-checkout release gates."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


class Gates(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="gate work ")
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.lib = self.root / "netops"
        self.app = self.root / "netops-cli"
        self.script = self.lib / "scripts" / "check-consumers.sh"
        self.script.parent.mkdir(parents=True)
        self.app.mkdir()
        shutil.copyfile(Path(__file__).with_name(self.script.name), self.script)
        (self.lib / "go.mod").write_text("module github.com/gatework/netops/v2\n\ngo 1.27.0\n")
        (self.lib / "ops.go").write_text('package ops\nconst Name = "fixture"\n')
        (self.app / "go.mod").write_text(
            "module github.com/gatework/netops-cli\n\ngo 1.27.0\n\nrequire github.com/gatework/netops/v2 v2.0.0\n")
        cmd = self.app / "cmd" / "netops"
        cmd.mkdir(parents=True)
        (cmd / "main.go").write_text(
            'package main\nimport "github.com/gatework/netops/v2"\nfunc main(){ println(ops.Name) }\n')
        (cmd / "main_test.go").write_text('''package main
import ("os/exec"; "testing")
func TestBuild(t *testing.T) {
    cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-o", t.TempDir()+"/netops", ".")
    if b, err := cmd.CombinedOutput(); err != nil { t.Fatal(string(b), err) }
}
''')

    def check(self, mode, target, expected=None):
        report = self.root / "report"
        env = dict(os.environ, GATEWORK_REPORT_DIR=str(report), TMPDIR=str(self.root),
                   GATEWORK_CONSUMERS_DIR=str(self.root), GOPROXY="off", GOTOOLCHAIN="local")
        p = subprocess.run(["sh", self.script, mode, target], env=env, text=True,
                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=180)
        if expected:
            self.assertNotEqual(p.returncode, 0, p.stdout)
            self.assertIn(expected, p.stdout)
            return
        self.assertEqual(p.returncode, 0, p.stdout)
        doc = json.loads((report / "report.json").read_text())
        self.assertEqual(doc["mode"], mode)
        self.assertEqual(doc["device_qualification"], "not_assessed")
        self.assertTrue(doc["passed"])
        self.assertEqual(doc["results"][target]["exit"], 0)
        if target == "netops-cli":
            self.assertEqual(doc["results"][target]["passed_packages"], 1)
            self.assertIn("github.com/gatework/netops/v2", (report / "netops-cli.build").read_text())

    def test_subprocess_inherits_modfile(self):
        mod = self.app / "go.mod"
        before = mod.read_bytes()
        self.check("isolated", "netops-cli")
        self.assertEqual(before, mod.read_bytes())
        self.assertFalse((self.app / "go.sum").exists())

    def test_workspace(self):
        self.check("workspace", "netops-cli")

    def test_standalone(self):
        self.check("release", "netops")

    def test_auxiliary_inventories(self):
        for name in ("go-standards", "bam", "go-zabbix", "go-netdisco"):
            d = self.root / name
            d.mkdir()
            (d / "go.mod").write_text(f"module github.com/gatework/{name}\n\ngo 1.27.0\n")
            (d / "fixture.go").write_text("package fixture\n")
            with (self.app / "go.mod").open("a") as mod:
                mod.write(f"require github.com/gatework/{name} v0.1.0\n")
        self.check("isolated", "netops-cli")
        report = (self.root / "report" / "report.json").read_text()
        for name in ("go-standards", "bam", "go-zabbix", "go-netdisco"):
            self.assertIn(name, report)

    def test_unregistered_dependency(self):
        with (self.app / "go.mod").open("a") as mod:
            mod.write("require github.com/gatework/unknown v1.0.0\n")
        self.check("isolated", "netops-cli", "unregistered suite module")

    def test_wrong_edition(self):
        (self.app / "go.mod").write_text("module github.com/gatework/netops-cli\n\ngo 1.26.0\n")
        self.check("release", "netops-cli", "expected go 1.27.0")

    def test_forbids_v1(self):
        with (self.app / "go.mod").open("a") as mod:
            mod.write("require github.com/gatework/netops v1.3.0\n")
        self.check("workspace", "netops-cli", "netops v1 dependency is forbidden")

    def test_forbids_replace(self):
        with (self.app / "go.mod").open("a") as mod:
            mod.write("replace github.com/gatework/netops/v2 => ../netops\n")
        self.check("release", "netops-cli", "persistent replace directives are forbidden")

    def test_rejects_staged_consumer_for_release(self):
        d = self.root / "fabric"
        d.mkdir()
        (d / "go.mod").write_text("module github.com/gatework/fabric\n\ngo 1.27.0\n")
        self.check("release", "fabric", "actual migrated repository")


if __name__ == "__main__":
    unittest.main()
