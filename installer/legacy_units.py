"""Adapt the host-specific parts of active Yeet unit artifacts for NixOS."""

from pathlib import Path
import re
import shlex

from provision import SetupError, run

RUNNER = "/var/lib/yeet-host/run/catch"


def payload_units(row, catch_root):
    primary = row["name"]
    unit_names = {
        "systemd.service": primary + ".service",
        "systemd.timer": primary + ".timer",
        "netns.service": "yeet-" + primary + "-ns.service",
        "tailscale.service": "yeet-" + primary + "-ts.service",
    }
    result = {}
    root = Path(row["root"])
    for key, raw in row.get("contents", {}).items():
        if key == "systemd.service":
            raw = run("catch", "adapt-host-unit", stdin=raw)
        lines = []
        for line in raw.splitlines():
            directive, eq, value = line.partition("=")
            if directive in (
                "ExecStart",
                "ExecStartPre",
                "ExecStartPost",
                "ExecStop",
                "ConditionFileIsExecutable",
            ):
                words = shlex.split(value)
                program = Path(words[0]) if words else Path(".")
                if (
                    key == "systemd.service"
                    and directive == "ExecStart"
                    and row["sandbox"].get("State") == "on"
                    and program.name != "bwrap"
                ):
                    raise SetupError(
                        f"{primary} has a sandbox policy but its active unit lacks the sandbox launcher."
                    )
                if program == Path(catch_root, "run/catch") or (
                    program.parent == Path(catch_root, "bin")
                    and re.fullmatch(r"catch-[0-9]+", program.name)
                ):
                    value = value.replace(str(program), RUNNER, 1)
                elif program == Path(catch_root, "data/service-ns"):
                    value = value.replace(str(program), "/etc/yeet-os/service-ns", 1)
                elif program == Path(RUNNER):
                    pass
                elif (
                    program == Path("/run/current-system/sw/bin/bwrap")
                    and key == "systemd.service"
                ):
                    pass
                elif not program.is_relative_to(root) and program not in (
                    Path("/etc/yeet-os/service-ns"),
                    Path("/bin/systemctl"),
                    Path("/usr/bin/test"),
                ):
                    raise SetupError(
                        f"{primary} depends on {program}. Restore its original runtime."
                    )
                if ".." in program.parts:
                    raise SetupError(f"Invalid executable path for {primary}.")
            elif directive in ("User", "Group") and value not in ("root", "yeet-svc"):
                raise SetupError(
                    f"{primary} needs its original {directive.lower()} mapping."
                )
            elif directive in ("EnvironmentFile", "WorkingDirectory") and value != "/":
                path = Path(value.removeprefix("-"))
                if not path.is_relative_to(root) or ".." in path.parts:
                    raise SetupError(f"{primary} depends on an external {directive}.")
            lines.append(directive + eq + value)
        result[unit_names[key]] = "\n".join(lines) + "\n"
    if row["kind"] == "systemd" and primary + ".service" not in result:
        raise SetupError(f"{primary} is missing its active service unit.")
    return result


def network_units(data, units, docker_helpers):
    result = {}
    if any("yeet-iso-dns.service" in unit for unit in units.values()):
        result["yeet-iso-dns.service"] = f"""[Unit]
Requires=yeet-ns.service
After=yeet-ns.service

[Service]
ExecStart={RUNNER} -data-dir {data} iso-dns
Restart=on-failure
"""
    if docker_helpers:
        deps = " ".join(sorted(docker_helpers))
        result["yeet-docker-prereqs.target.d/payloads.conf"] = (
            f"[Unit]\nWants={deps}\nAfter={deps}\n"
        )
    return result


def recovery_start_unit(name, unit):
    link = "/var/lib/yeet-systemd/etc/systemd/system/multi-user.target.wants/" + unit
    return f"""[Unit]
Description=Start recovered Yeet service {name}
Requires=catch.socket catch.service
After=catch.socket catch.service
ConditionPathExists={link}

[Service]
Type=oneshot
Environment=HOME=/run/yeet-recover-{name}
RuntimeDirectory=yeet-recover-{name}
ExecStart=/run/current-system/sw/bin/yeet --no-tty --host=localhost start {name}
ExecStartPost=/bin/rm -f {link}
TimeoutStartSec=5min
"""
