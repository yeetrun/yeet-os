import sys
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "installer"))
import guided_storage as g


def drive(name):
    return g.Drive("/dev/" + name, "/dev/disk/by-id/" + name, 64 << 30, "Disk", name)


class GuidedStorageTests(unittest.TestCase):
    def setUp(self):
        self.members = tuple(map(drive, ("app", "a", "b", "c")))
        self.plan = g.Plan(self.members[0], self.members[1:])

    def test_recheck_identity_and_reject_existing_pools_before_writing(self):
        with patch.object(g, "blank_drives", return_value=self.members[:-1]), patch.object(g, "run") as run:
            with self.assertRaises(g.SetupError):
                self.plan.create("/dev/boot")
            run.assert_not_called()
        with patch.object(g, "blank_drives", return_value=self.members), patch.object(g, "run", return_value=""), \
                patch.object(g, "importable", return_value=[("apps", "123")]):
            with self.assertRaisesRegex(g.SetupError, "already exists"):
                self.plan.create("/dev/boot")

    def test_only_reviewed_drives_and_topology_are_written(self):
        for count, vdev in ((0, None), (2, "mirror"), (3, "raidz1")):
            plan = g.Plan(self.members[0], self.members[1:count + 1])
            with patch.object(g, "blank_drives", return_value=self.members), \
                    patch.object(g, "run", return_value="") as run, patch.object(g, "importable", return_value=[]):
                plan.create("/dev/boot")
            commands = [c.args for c in run.call_args_list]
            writes = [cmd for cmd in commands if cmd[:2] == ("zpool", "create") and "-n" not in cmd]
            self.assertEqual(writes[0][-2:], ("apps", self.members[0].stable))
            self.assertTrue(all("-f" not in cmd for cmd in writes))
            self.assertEqual(len(writes), 2 if vdev else 1)
            if vdev:
                self.assertEqual(writes[1][-count-2:], ("tank", vdev, *(d.stable for d in plan.bulk)))
                self.assertEqual(plan.layout("12345678")["extraFilesystems"],
                                 [{"dataset": "tank/media", "path": "/srv/media"}])

    def test_one_or_duplicate_media_drive_is_rejected(self):
        for bulk in ((self.members[1],), (self.members[0], self.members[1])):
            with self.assertRaises(g.SetupError):
                g.Plan(self.members[0], bulk).validate("/dev/boot")

    def test_blank_drives_excludes_boot_partitions_and_filesystem_signatures(self):
        import tempfile
        with tempfile.TemporaryDirectory() as tmp:
            paths = {name: str(Path(tmp, name).resolve()) for name in ("boot", "app", "table", "children", "signature")}
            links = []
            rows = []
            for name, path in paths.items():
                link = Path(tmp, "scsi-" + name)
                link.symlink_to(path)
                links.append(link)
                rows.append(dict(path=path, size=32 << 30, model="sample", serial=name,
                                 pttype="gpt" if name == "table" else None,
                                 children=[{}] if name == "children" else []))
            def wipefs(*args):
                import json
                return json.dumps({"signatures": [{"type": "ext4"}] if args[-1] == paths["signature"] else []})

            with patch.object(g.Path, "glob", return_value=links), patch.object(g, "disks", return_value=rows), \
                    patch.object(g, "run", side_effect=wipefs) as signatures:
                self.assertEqual([d.path for d in g.blank_drives(paths["boot"])], [paths["app"]])
            self.assertEqual({c.args[-1] for c in signatures.call_args_list}, {paths["app"], paths["signature"]})
