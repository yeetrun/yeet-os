"""Plan new ZFS storage on blank whole disks. Write only after final review."""
from dataclasses import dataclass
import json
from pathlib import Path

from provision import SetupError, disks, run
from storage import importable, location


@dataclass(frozen=True)
class Drive:
    path: str
    stable: str
    size: int
    model: str
    serial: str

    @property
    def label(self):
        return f"{self.path}   {self.size / 1024**3:.1f} GiB   {self.model} {self.serial}".strip()


def blank_drives(boot):
    links = {}
    for link in sorted(Path("/dev/disk/by-id").glob("*")):
        if link.name.startswith(("ata-", "scsi-", "wwn-", "nvme-", "virtio-", "usb-", "mmc-")):
            links.setdefault(str(link.resolve()), str(link))
    result = []
    for d in disks():
        path = d["path"]
        if path == boot or path not in links or d.get("children") or d.get("fstype") or d.get("pttype"):
            continue
        if json.loads(run("wipefs", "--json", "--output", "TYPE", path))["signatures"]:
            continue
        result.append(Drive(path, links[path], d["size"], d["model"] or "", d["serial"] or ""))
    return result


@dataclass(frozen=True)
class Plan:
    app: Drive
    bulk: tuple

    @property
    def redundancy(self):
        return "mirror" if len(self.bulk) == 2 else "raidz1"

    def layout(self, hostid):
        layout = dict(data=location("apps/host", "/apps/host", True),
                      services=location("apps/services", "/apps/services", True), hostId=hostid)
        if self.bulk:
            layout["extraFilesystems"] = [location("tank/media", "/srv/media")]
        return layout

    def summary(self):
        lines = [f"Initialize for apps → apps   {self.app.label}"]
        if self.bulk:
            lines.append(f"Media → /srv/media   tank ({self.redundancy}, one-drive protection)")
            lines.extend("  " + d.label for d in self.bulk)
        return lines

    def validate(self, boot):
        chosen = (self.app, *self.bulk)
        if (len(self.bulk) == 1 or len({d.path for d in chosen}) != len(chosen)
                or not set(chosen) <= set(blank_drives(boot))):
            raise SetupError("The selected drives changed or contain data. Review storage again.")
        names = {"apps", "tank"} if self.bulk else {"apps"}
        present = set(run("zpool", "list", "-H", "-o", "name").splitlines())
        present.update(name for name, _ in importable())
        if names & present:
            raise SetupError("A pool named " + ", ".join(sorted(names & present))
                             + " already exists. Choose existing ZFS storage or use the storage tools.")

    def create(self, boot):
        self.validate(boot)
        groups = [("apps", self.app.stable)]
        if self.bulk:
            groups.append(("tank", self.redundancy, *(d.stable for d in self.bulk)))
        options = ("-o", "ashift=12", "-O", "compression=lz4", "-O", "canmount=noauto")
        for group in groups:
            run("zpool", "create", "-n", *options, *group)
        for group in groups:
            run("zpool", "create", *options, *group)
        if self.bulk:
            run("zfs", "create", "-u", "-o", "mountpoint=/srv/media", "tank/media")


def choose(ui, boot):
    choices = blank_drives(boot)
    if not choices:
        raise SetupError("Guided storage needs an unused disk with a stable device ID and no partitions or signatures.")
    i = ui.choose("APP STORAGE", "Which disk should hold your apps?",
                  "Choose a blank disk for Docker images, volumes, app files and the Yeet host identity. "
                  "An SSD is a good choice. The boot disk is excluded.", [d.label for d in choices])
    app = choices.pop(i)
    bulk = ()
    if len(choices) >= 2 and ui.choose("MEDIA STORAGE", "Add storage for media and backups?",
            "Use two blank drives for a mirror, or three or more for RAIDZ1. Either layout can lose one drive.",
            ["Keep only the app disk", "Add a protected media pool"]):
        message = "Select the drives to combine and press Enter. Files will be available under /srv/media."
        while True:
            selected = ui.choose_many("MEDIA STORAGE", "Choose the media drives", message, [d.label for d in choices])
            if len(selected) >= 2:
                bulk = tuple(d for d in choices if d.label in selected)
                break
            message = "Select at least two drives. Press Esc to return to setup."
    plan = Plan(app, bulk)
    plan.validate(boot)
    return plan
