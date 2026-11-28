import plistlib
import runpy
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

HELPER = Path(__file__).resolve().parents[1] / "tools/headless-usb"
external_usb = runpy.run_path(str(HELPER))["external_usb"]


class MacUsbTests(unittest.TestCase):
    def test_write_target_must_be_external_whole_usb_with_room(self):
        disk = {"WholeDisk": True, "Internal": False, "BusProtocol": "USB", "TotalSize": 5000}
        for listed, attrs, allowed in [
            (True, {}, True),
            (False, {}, False),
            (True, {"WholeDisk": False}, False),
            (True, {"Internal": True}, False),
            (True, {"BusProtocol": "Apple Fabric"}, False),
            (True, {"TotalSize": 4000}, False),
        ]:
            with self.subTest(listed=listed, attrs=attrs):
                replies = [plistlib.dumps({"WholeDisks": ["disk4"] if listed else []}),
                           plistlib.dumps({**disk, **attrs})]
                with patch("sys.platform", "darwin"), patch("subprocess.check_output", side_effect=replies):
                    if allowed:
                        self.assertEqual(external_usb("/dev/disk4", 4500), disk)
                    else:
                        with self.assertRaises(ValueError):
                            external_usb("/dev/disk4", 4500)


@unittest.skipUnless(shutil.which("xorriso"), "xorriso is needed to pair ISO media")
class PairingTests(unittest.TestCase):
    def test_pair_existing_keys_and_pin_installer(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / "source"
            source.mkdir()
            (source / "yeet-headless-format").write_text("1\n")
            iso = root / "generic.iso"
            subprocess.run(["xorriso", "-as", "mkisofs", "-o", str(iso), str(source)],
                           check=True, capture_output=True)
            keys = [root / name for name in ("operator", "teammate")]
            for k in keys:
                subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(k)], check=True)
            public = [k.with_suffix(".pub") for k in keys]
            args = [str(HELPER), str(iso), "--output", str(root / "kit")]
            for pub in [*public, public[0]]:
                args.extend(["--public-key", str(pub)])
            subprocess.run(args, check=True, capture_output=True)
            media = root / "extracted"
            kit = root / "kit"
            subprocess.run(["xorriso", "-osirrox", "on", "-indev", str(kit / "yeet-os-headless.iso"),
                            "-extract", "/yeet-headless", str(media)], check=True, capture_output=True)
            self.assertEqual((media / "authorized_keys").read_text().splitlines(),
                             [" ".join(pub.read_text().split()[:2]) for pub in public])
            host = subprocess.check_output(["ssh-keygen", "-y", "-f", str(media / "host_key")], text=True)
            self.assertEqual((kit / "known_hosts").read_text().split()[:3],
                             ["[yeet-os.local]:2222", *host.split()[:2]])
            self.assertIn(f'IdentityFile "{keys[0]}"', (kit / "ssh_config").read_text())
