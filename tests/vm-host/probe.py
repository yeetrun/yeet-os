"""Runs as root only inside the disposable NixOS test machine."""

import hashlib
import json
import os
from pathlib import Path
import pwd
import shutil
import socket
import subprocess
import sys
import time

guest = Path(sys.argv[1])
uefi = sys.argv[2] == "uefi"
pin = Path("/nix/var/nix/gcroots/yeet-vms/yeet-vm-probe.service/manifest.json")
assert pin.samefile("/etc/yeet-os/vm-host.json")
if "NOTIFY_SOCKET" in os.environ:
    with socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM) as notify:
        notify.sendto(b"READY=1", os.environ.pop("NOTIFY_SOCKET"))
host = json.loads(pin.read_text())
fc, qemu = host["firecracker"], host["qemu"]
jail = Path("/srv/vm-jailer/firecracker/yeet-test/root")
service = Path("/srv/test")
machine_id = "18bb7d6d-697d-4209-9e46-eb2c9480f8c1"
work = Path("/run/yeet-qemu") / machine_id
micro = pwd.getpwnam("yeet-vm")
full_uid = 2000000001


def ip(*args):
    subprocess.run(["ip", *args], check=True)


def disk(path, owner):
    if not path.exists():
        with path.open("wb") as f:
            f.truncate(4 * 1024**2)
        path.chmod(0o600)
        os.chown(path, owner.pw_uid, owner.pw_gid)


def firecracker():
    service.mkdir(parents=True, exist_ok=True)
    for name in ("vmlinux", "micro.cpio"):
        shutil.copyfile(guest / name, service / name)
    disk(service / "root.raw", micro)
    (service / "run").mkdir(exist_ok=True)
    (service / "run/firecracker.json").write_text(json.dumps({
        "boot-source": {"kernel_image_path": "/srv/test/vmlinux", "initrd_path": "/srv/test/micro.cpio",
                        "boot_args": "console=ttyS0 reboot=k panic=1 pci=off quiet"},
        "drives": [{"drive_id": "root", "path_on_host": "/srv/test/root.raw",
                    "is_root_device": True, "is_read_only": False}],
        "network-interfaces": [{"iface_id": "eth0", "host_dev_name": "tap1",
                                "guest_mac": "02:00:00:00:01:02"}],
        "machine-config": {"vcpu_count": 1, "mem_size_mib": 256},
    }))
    return {
        "Engine": "firecracker", "UUID": "1cb58e2f-10a7-41d7-bfb6-78c0fa942273",
        "Disk": {"Path": str(service / "root.raw")}, "CPUs": 1, "MemoryBytes": 256 << 20,
        "Sockets": {"APISocketPath": "/srv/test/api.sock"}, "Console": {"SocketPath": "/srv/test/console.sock"},
    }


def q35():
    root = Path("/srv/full")
    root.mkdir(exist_ok=True)
    for name in ("root", "scratch"):
        disk(root / name, pwd.getpwnam("root"))
    if uefi:
        shutil.copyfile(qemu["variables"], root / "vars")
    iso = root / ("uefi.iso" if uefi else "bios.iso")
    shutil.copyfile(guest / "installer.iso", iso)
    seed = guest / "seed.iso"
    return {
        "Engine": "qemu", "UUID": machine_id, "CPUs": 1, "MemoryBytes": 512 << 20,
        "Disk": {"Path": str(root / "root")},
        "Networks": [{"MAC": "02:00:00:00:02:02", "Tap": "tap2"}],
        "Sockets": {"APISocketPath": str(work / "qmp")}, "Console": {"SocketPath": "/srv/full/console.sock"},
        "QEMU": {
            "UID": full_uid, "Machine": "pc-q35-10.2", "Firmware": "uefi" if uefi else "bios",
            "FirmwareSHA256": host["digests"][qemu["uefi"]] if uefi else "",
            "Variables": str(root / "vars") if uefi else "", "NestedKVM": not uefi,
            "DataDisks": [{"Path": str(root / "scratch"), "Serial": "SCRATCH"}],
            "Display": True, "BootInstaller": True,
            "Seed": {"Path": str(seed), "SHA256": hashlib.sha256(seed.read_bytes()).hexdigest()},
            "Installer": {"Path": str(iso), "SHA256": hashlib.sha256(iso.read_bytes()).hexdigest()},
        },
    }


def boot(name, log):
    return subprocess.Popen([
        "systemd-run", "--quiet", "--collect", "--pipe", "--wait", f"--unit=yeet-vm-{name}",
        "/run/current-system/sw/bin/catch", "--data-dir=/srv", "--services-root=/srv", "vm-boot", name,
    ], stdin=subprocess.DEVNULL, stdout=open(f"/tmp/{log}.log", "w"), stderr=subprocess.STDOUT)


def wait_for(check, processes):
    for _ in range(300):
        assert all(p.poll() is None for p in processes), "early VMM exit"
        if check():
            return
        time.sleep(0.1)
    raise TimeoutError("VM startup")


def check_qmp():
    with socket.socket(socket.AF_UNIX) as s:
        s.settimeout(5)
        s.connect(str(work / "qmp"))
        stream = s.makefile("rb")
        assert "QMP" in json.loads(stream.readline())
        for command in ("qmp_capabilities", "query-kvm", "query-status"):
            s.sendall(json.dumps({"execute": command}).encode() + b"\r\n")
            reply = json.loads(stream.readline())
            while "event" in reply:
                reply = json.loads(stream.readline())
            result = reply["return"]
            if command == "query-kvm":
                assert result["enabled"]
            if command == "query-status":
                assert result["running"]


def run():
    print("Starting both VMMs with", pin.resolve())
    processes = []
    try:
        services = {}
        for name, machine in (("test", firecracker()), ("full", q35())):
            machine["SetupState"] = "ready"
            services[name] = {"Name": name, "ServiceType": "vm", "VM": machine}
        Path("/srv/db.json").write_text(json.dumps({"DataVersion": 16, "Services": services}))
        processes.append(boot("test", "micro"))
        processes.append(boot("full", "qemu"))
        for name, uid, log in (("test", micro.pw_uid, "micro"), ("full", full_uid, "qemu")):
            output = Path(f"/tmp/{log}.log")
            wait_for(lambda: "ready " in output.read_text(errors="replace"), processes)
            group = subprocess.check_output(["systemctl", "show", "-p", "ControlGroup", "--value",
                                             f"yeet-vm-{name}.service"], text=True).strip()
            pids = Path("/sys/fs/cgroup" + group + "/cgroup.procs")
            pid = next(p for p in pids.read_text().split() if Path(f"/proc/{p}").stat().st_uid == uid)
            if name == "test":
                assert Path(f"/proc/{pid}/root").samefile(jail)
            else:
                assert not Path(f"/proc/{pid}/root/srv").exists()
                assert "CapEff:	0000000000000000" in Path(f"/proc/{pid}/status").read_text()
                check_qmp()
                print("QMP reports running with KVM")
                expected = "nested=off" if uefi else "nested=on"
                assert expected in output.read_text(errors="replace")
            if uefi:
                assert "disk vda previous=saved-vda" in output.read_text(errors="replace")
        with socket.socket(socket.AF_UNIX) as display:
            display.settimeout(3)
            display.connect(str(work / "vnc"))
            assert display.recv(4) == b"RFB "
        subprocess.run(["docker", "run", "--rm", "--network", "none",
                        "vm-host-probe:test", "/bin/echo", "concurrent"], check=True)
        if uefi:
            assert "disk vdb previous=saved-vdb" in Path("/tmp/qemu.log").read_text(errors="replace")
            assert "firmware=uefi" in Path("/tmp/qemu.log").read_text(errors="replace")
        else:
            subprocess.run(["/run/booted-system/specialisation/next/bin/switch-to-configuration", "test"], check=True)
            assert not pin.samefile("/etc/yeet-os/vm-host.json")
            live = subprocess.check_output(["nix-store", "--gc", "--print-live"], text=True)
            assert str(pin.resolve().parent) in live.splitlines()
            assert all(p.poll() is None for p in processes)
        for n in (1, 2):
            subprocess.run(["ping", "-c1", "-W2", f"192.0.{n}.2"], check=True)
        for n in (1, 2):
            ip("addr", "add", f"192.0.{n}.3/32", "dev", f"tap{n}")
        for p in processes:
            assert p.wait(timeout=15) == 0
        for n in (1, 2):
            ip("addr", "del", f"192.0.{n}.3/32", "dev", f"tap{n}")
    finally:
        for p in processes:
            if p.poll() is None:
                p.kill()
                p.wait()
        for log in ("micro", "qemu"):
            output = Path(f"/tmp/{log}.log")
            if output.exists():
                print(log, output.read_text(errors="replace")[-3800:])


for path, sha in host["digests"].items():
    assert hashlib.sha256(Path(path).read_bytes()).hexdigest() == sha
for n, owner in ((1, "yeet-vm"), (2, "root")):
    ip("tuntap", "add", f"tap{n}", "mode", "tap", "user", owner)
    ip("addr", "add", f"192.0.{n}.1/24", "dev", f"tap{n}")
    ip("link", "set", f"tap{n}", "up")
run()
for n in (1, 2):
    ip("link", "del", f"tap{n}")
