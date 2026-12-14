"""Safety boundaries for the offline DB 15 -> 16 cutover."""
import json
import runpy
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

converter = runpy.run_path(str(Path(__file__).resolve().parents[1] / "tools/convert-vm-host"))


class Cutover(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = root = Path(tmp.name).resolve()
        self.args = SimpleNamespace(data=root, services=root / "services", units=root / "units",
                                    catch=root / "catch", manifest=root / "manifest")
        self.args.units.mkdir()
        self.archive = root / "archive"
        self.db = root / "db.json"
        self.unit = self.args.units / "yeet-vm-a.service"
        self.unit.write_text("old")
        self.db.write_text("old db")
        self.changes = [(self.unit, b"old", b"new"), (self.db, b"old db", b"new db")]
        self.journal = root / "vm-conversion.pending"

    def test_no_publication_while_writers_active(self):
        converter["save"](self.archive, [self.unit.name], self.changes)
        for active in ["catch.service", "catch.socket", "yeet-dashboard.service",
                       "yeet-dns.service", "yeet-iso-dns.service", self.unit.name]:
            def status(args, **_):
                return "active" if args[-1] == active else "inactive"
            with self.subTest(active=active), patch("subprocess.check_output", status):
                with self.assertRaisesRegex(ValueError, "stop and fence"):
                    converter["apply"](self.root, self.archive, False)
                self.assertFalse(self.journal.exists())
                self.assertEqual(self.unit.read_text(), "old")

    @patch("subprocess.check_output", return_value="inactive")
    def test_interruption_resume_reversal_and_conflict(self, _):
        converter["save"](self.archive, [self.unit.name], self.changes)
        apply = converter["apply"]

        def fail(path, payload, mode):
            if path == self.db:
                raise OSError("power loss")
            converter["publish"](path, payload, mode)

        with patch.dict(apply.__globals__, publish=fail):
            with self.assertRaises(OSError):
                apply(self.root, self.archive, False)
        self.assertTrue(self.journal.exists())
        self.assertEqual(self.unit.read_text(), "new")
        self.assertEqual(self.db.read_text(), "old db")
        apply(self.root, self.archive, False)
        self.assertFalse(self.journal.exists())
        self.assertEqual(self.db.read_text(), "new db")
        self.db.write_text("unrelated edit")
        with self.assertRaisesRegex(ValueError, "changed since planning"):
            apply(self.root, self.archive, True)
        self.assertEqual(self.unit.read_text(), "new")
        self.db.write_text("new db")
        apply(self.root, self.archive, True)
        self.assertEqual(self.unit.read_text(), "old")
        self.assertEqual(self.db.read_text(), "old db")

    def test_mixed_guest_revisions_and_roots_preserve_disks_and_network(self):
        host = {"schema": 1, "architecture": "amd64", "firecracker": {}, "digests": {}}
        active = {"ID": "v1"}
        for key, name in (("Firecracker", "binary"), ("Jailer", "jailer")):
            path = self.root / name
            path.write_text(name)
            host["firecracker"][name] = active[key] = str(path)
            host["digests"][str(path)] = active[key + "SHA256"] = converter["file_hash"](path)
        self.args.manifest.write_text(json.dumps(host))
        services = {"app": {"ServiceType": "docker-compose"}}
        for i, name in enumerate(("a", "b")):
            root = (self.args.services if not i else self.root / "pool") / name
            (root / "data").mkdir(parents=True)
            (root / "run").mkdir()
            kernel = root / "kernel"
            kernel.write_text(name)
            disk = root / "disk"
            disk.write_text(name)
            runtime = {"Configured": active, "Trial": {"State": "healthy", "CandidateID": "v1"}}
            vm = dict(Runtime="firecracker", SetupState="ready", Disk=dict(Path=str(disk)),
                      Networks=[dict(MAC=f"02:00:00:00:00:0{i}")],
                      Components=dict(Runtime=runtime, Kernel=dict(ID=name, Path=str(kernel),
                                      SHA256=converter["file_hash"](kernel)), GuestBase=dict(ID=name)))
            svc = services[name] = dict(Name=name, VM=vm, ServiceType="vm")
            if i:
                svc["ServiceRoot"] = str(root)
            (root / "run/vmm-isolation").write_text("jailer")
            (root / "data/vmm-runtime.json").write_text(json.dumps(dict(
                schemaVersion=1, service=name, configured=active)))
            (root / "run/firecracker.json").write_text(json.dumps({
                "boot-source": {"kernel_image_path": str(kernel)},
                "drives": [dict(path_on_host=str(disk), is_root_device=True)]}))
            (self.args.units / f"yeet-vm-{name}.service").write_text("old")

        def render(_, input):
            return f" vm-boot {json.loads(input)['Name']} --prepare-network\n".encode()

        def plan():
            self.db.write_text(json.dumps(dict(DataVersion=15, Services=services)))
            with patch("subprocess.check_output", render):
                return converter["plan"](self.args)

        _, changes = plan()
        after = json.loads(changes[-1][2])
        self.assertEqual(after["DataVersion"], 16)
        self.assertEqual(after["Services"]["app"], services["app"])
        for name in ("a", "b"):
            old, new = services[name]["VM"], after["Services"][name]["VM"]
            self.assertEqual(new["Engine"], "firecracker")
            self.assertEqual(old["Networks"], new["Networks"])
            self.assertEqual(old["Disk"], new["Disk"])
            self.assertEqual(old["Components"]["Kernel"], new["Components"]["Kernel"])
            self.assertEqual(old["Components"]["GuestBase"], new["Components"]["GuestBase"])
            self.assertNotIn("Runtime", new["Components"])
        rt = services["b"]["VM"]["Components"]["Runtime"]
        for bad in (dict(Staged=active), dict(Trial=dict(State="pending")),
                    dict(Trial=dict(State="healthy", CandidateID="v1", RecoveryPoint="held"))):
            with self.subTest(bad=bad), patch.dict(rt, bad):
                with self.assertRaisesRegex(ValueError, "pending runtime"):
                    plan()
        (root / "run/vmm-isolation").write_text("pending")
        with self.assertRaisesRegex(ValueError, "jailer transition"):
            plan()
        (root / "run/vmm-isolation").write_text("jailer")
        kernel.write_text("wrong")
        with self.assertRaisesRegex(ValueError, "wrong kernel"):
            plan()
        self.assertEqual(self.unit.read_text(), "old")
        self.assertFalse(self.journal.exists())
