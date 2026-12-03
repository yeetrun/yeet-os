#!/usr/bin/env python3
import argparse
import contextlib
import curses
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile
import textwrap
from http.client import HTTPException
from urllib.error import HTTPError
from urllib.parse import urlparse
from urllib.request import urlopen

from provision import (
    SetupError,
    disks,
    discovery_interfaces,
    existing_host,
    install,
    locked,
    machine_profile,
    run,
    ssh_fingerprint,
    validate_network,
)

TAILNET_GUIDE = "https://yeetrun.com/docs/concepts/tailscale#yeet-os-installer"
CLIENT_GUIDE = "https://yeetrun.com/docs/getting-started/host-setup"
CLIENT_INSTALL = "curl -fsSL https://yeetrun.com/install.sh | sh"


class Cancelled(Exception):
    pass


def qr_matrix(url):
    xpm = run("qrencode", "-t", "XPM", "-s", "1", "-m", "4", "-o", "-", url)
    lines = re.findall(r'^\s*"([^"]*)"', xpm, re.M)
    width, height, colors, stride = map(int, lines[0].split())
    dark = {
        s[0]
        for s in lines[1 : 1 + colors]
        if "#000000" in s.lower() or "black" in s.lower()
    }
    if stride != 1 or not dark:
        raise SetupError("QR encoder returned an unsupported palette.")
    return [
        [cell in dark for cell in row[:width]]
        for row in lines[1 + colors : 1 + colors + height]
    ]


def installer_addresses(interfaces):
    addresses = []
    for interface in interfaces:
        # iproute2 can return empty objects for filtered addresses.
        candidates = [
            a
            for a in interface.get("addr_info", [])
            if a.get("scope") == "global"
            and a.get("local")
            and not a.get("tentative")
            and not a.get("deprecated")
        ]
        if candidates:
            best = min(
                candidates,
                key=lambda a: (a["family"] != "inet", bool(a.get("temporary"))),
            )
            addresses.append(best["local"])
    return addresses


def live_addresses():
    return installer_addresses(json.loads(run("ip", "-j", "address", "show", "up", "scope", "global")))


HEADLESS_MEDIA = Path("/iso/yeet-headless")


def installer_ssh_endpoints():
    if HEADLESS_MEDIA.is_dir():
        return [("yeet-os.local", 2222)]
    if Path("/etc/yeet-machine.json").exists():
        # Prepared media forwards tailnet port 22 to a loopback-only sshd.
        ready = Path("/run/yeet-live/ready")
        if ready.is_file() and (host := ready.read_text().strip()):
            return [(host, 22)]
        raise SetupError("The installer's Tailscale connection is not ready. Check the network and try again.")
    connection = os.environ.get("SSH_CONNECTION", "").split()
    if len(connection) == 4:
        return [(connection[2], int(connection[3]))]
    return [(host, 2222) for host in live_addresses()]


def github_keys(username):
    if not re.fullmatch(r"[a-zA-Z0-9](?:[a-zA-Z0-9_-]{0,37}[a-zA-Z0-9])?", username):
        raise SetupError("Enter your GitHub username, such as octocat.")
    url = f"https://github.com/{username}.keys"
    limit = 256 * 1024
    try:
        with urlopen(url, timeout=10) as response:
            if response.geturl() != url:
                raise SetupError("GitHub redirected this username. Check the account name.")
            data = response.read(limit + 1)
    except HTTPError as exc:
        if exc.code == 404:
            raise SetupError(f"GitHub could not find @{username}. Check the username.") from exc
        raise SetupError(f"GitHub returned HTTP {exc.code}. Try again or paste a key.") from exc
    except (OSError, HTTPException) as exc:
        raise SetupError("Could not reach GitHub. Check the network or paste a key.") from exc
    if len(data) > limit:
        raise SetupError("The GitHub key list is too large. Paste a key instead.")
    try:
        lines = data.decode("utf-8").splitlines()
    except UnicodeDecodeError as exc:
        raise SetupError("Could not read GitHub’s key list. Try pasting a key.") from exc
    keys = {}
    for line in lines:
        if line.strip():
            fingerprint = ssh_fingerprint(line)
            keys.setdefault(fingerprint, line)
    if not keys:
        raise SetupError(f"@{username} has no public SSH keys on GitHub.")
    return keys


def choose_login_keys(ui):
    step = "SSH ACCESS"
    message = "Choose how you’ll sign in as yeet after reboot."
    while True:
        choice = ui.choose(step, "SSH into the installed host", message, [
            "Import keys from GitHub", "Paste a public key", "Use the local console only",
        ])
        if choice == 2:
            return []
        try:
            if choice == 1:
                key = ui.field(step, "Paste a public key", "Paste the contents of your .pub file.",
                               limit=16384).strip()
                ssh_fingerprint(key)
                return [key]
            username = ui.field(step, "Your GitHub username",
                                "Use the account where you added your SSH keys.").strip()
            ui.page(step, "Looking up public keys", f"Checking GitHub for @{username}…")
            keys = github_keys(username)
        except SetupError as exc:
            message = str(exc)
            continue
        selected = []
        for index, (fingerprint, key) in enumerate(keys.items(), 1):
            choice = ui.choose(step, f"Key {index} of {len(keys)} from @{username}",
                               f"{key.split()[0]}\n{fingerprint}\n"
                               "Anyone with the matching private key can sign in as yeet and use sudo.",
                               ["Use this key", "Skip this key", "Start over"])
            if choice == 2:
                break
            if choice == 0:
                selected.append(key)
        else:
            if selected:
                return selected
        message = "Choose how you’ll sign in as yeet after reboot."


def tailnet_setup(ui, name, server, *, recovery):
    from tailnet import Enrollment, validate_settings

    machine_tag, service_tag, auto = "tag:yeet-host", "tag:app", True
    message = ""
    secret = ""
    while True:
        settings = dict(osTag=machine_tag, serviceTag=service_tag, autoServices=auto)
        choices = ["Continue", "Change machine tag", "Change service tag", "Change service networking"]
        if not recovery:
            choices.append("Change Yeet server name")
        help_label = "How to set up these tags in Tailscale"
        choices.append(help_label)
        action = ui.choose("TAILSCALE", "Review tailnet settings",
            f"Machine   {name}   {machine_tag}\nYeet server   {server}   tag:catch\n"
            f"New services   {service_tag}   " + ("automatically join" if auto else "join with --net=ts")
            + ("\n" + message if message else ""), choices)
        if choices[action] == help_label:
            try:
                ui.choose("TAILSCALE", help_label,
                    f"Machine: {machine_tag}    Yeet server: tag:catch    New services: {service_tag}\n"
                    "In the Tailscale admin console, open Access controls and check tagOwners. "
                    "Your OAuth client needs Auth Keys write and an owner tag allowed to assign these tags.\n"
                    f"Open the setup guide on your workstation:\n{TAILNET_GUIDE}", ["Back to settings"])
            except Cancelled:
                pass
        elif action == 1:
            machine_tag = ui.field("TAILSCALE", "Machine tag", "Use the tag your client can assign to the OS.", machine_tag)
        elif action == 2:
            service_tag = ui.field("TAILSCALE", "Service tag", "Use the tag your client can assign to apps.", service_tag)
        elif action == 3:
            auto = ui.choose("TAILSCALE", "Give new services a Tailscale address?", "",
                             ["Automatically enroll new services", "Enroll only with --net=ts"]) == 0
        elif action == 4:
            server = ui.field("TAILSCALE", "Name your Yeet server", "Use this address for Yeet commands.", server)
        else:
            try:
                validate_settings(settings, name, server)
                secret = ui.field("TAILSCALE", "Paste your OAuth client secret",
                    "Use a Tailscale OAuth client with Auth Keys write and permission to assign the three tags. "
                    "Paste the secret here in your SSH session.", secret, secret=True).strip()
                with tempfile.NamedTemporaryFile(dir="/run", mode="w") as credential:
                    credential.write(secret)
                    credential.flush()
                    enrollment = Enrollment(Path(credential.name))
                    ui.page("TAILSCALE", "Checking tag permissions", "Contacting Tailscale…")
                    enrollment.preflight((machine_tag, "tag:catch", service_tag))
                return server, settings, secret
            except SetupError as exc:
                message = str(exc)


def static_addresses(ui):
    return {
        "address": ui.field(
            "NETWORK", "Host address and prefix", "For example, 192.168.1.42/24"
        ),
        "gateway": ui.field(
            "NETWORK", "Default gateway", "Enter your router's IPv4 address."
        ),
        "dns": ui.field(
            "NETWORK", "DNS servers", "Separate multiple addresses with spaces."
        ).split(),
    }


class Console:
    def __init__(self, screen, escape_hint="Main menu"):
        self.escape_hint = escape_hint
        self.s = screen
        screen.keypad(True)
        curses.noecho()
        self.cursor(False)
        self.colors = {1: 0, 2: curses.A_REVERSE, 3: 0, 4: curses.A_REVERSE}
        if curses.has_colors():
            curses.start_color()
            background = curses.COLOR_BLACK
            try:
                curses.use_default_colors()
                background = -1
            except curses.error:
                pass
            for pair, fg, bg in [
                (1, curses.COLOR_CYAN, background),
                (2, curses.COLOR_BLACK, curses.COLOR_CYAN),
                (3, curses.COLOR_WHITE, background),
                (4, curses.COLOR_BLACK, curses.COLOR_WHITE),
            ]:
                curses.init_pair(pair, fg, bg)
                self.colors[pair] = curses.color_pair(pair)
        self.step = ""
        self.footer = ""

    @staticmethod
    def cursor(visible):
        with contextlib.suppress(curses.error):
            curses.curs_set(int(visible))

    def put(self, y, x, value, style=0):
        h, w = self.s.getmaxyx()
        if 0 <= y < h and x < w - 1:
            self.s.addnstr(y, x, value, w - x - 1, style)

    def wrap_copy(self, copy):
        width = max(24, min(76, self.s.getmaxyx()[1] - 9))
        return [part for line in copy.splitlines() for part in textwrap.wrap(line, width)]

    def page(self, step, title, copy="", footer=""):
        self.s.erase()
        h, w = self.s.getmaxyx()
        self.put(1, 3, " YEET OS ", self.colors[2] | curses.A_BOLD)
        self.put(1, max(14, w - len(step) - 4), step, self.colors[1])
        self.put(2, 3, "─" * max(10, w - 7), self.colors[1])
        self.put(4, 4, title, self.colors[3] | curses.A_BOLD)
        lines = self.wrap_copy(copy)
        for n, line in enumerate(lines):
            self.put(6 + n, 4, line)
        self.put(h - 2, 4, footer, self.colors[1])
        self.s.refresh()
        return 8 + len(lines)

    def choose(self, step, title, copy, choices):
        index = 0
        while True:
            y = self.page(
                step,
                title,
                copy,
                f"↑ ↓  Select      Enter  Continue      Esc  {self.escape_hint}",
            )
            h, _ = self.s.getmaxyx()
            count = max(1, (h - 3 - y) // 2)
            start = max(0, index - count + 1)
            for n, label in enumerate(choices[start : start + count], start):
                selected = n == index
                self.put(
                    y + (n - start) * 2,
                    4,
                    (" ›  " if selected else "    ") + label + "  ",
                    self.colors[2] if selected else 0,
                )
            self.s.refresh()
            key = self.s.getch()
            if key in (curses.KEY_UP, ord("k")):
                index = (index - 1) % len(choices)
            elif key in (curses.KEY_DOWN, ord("j")):
                index = (index + 1) % len(choices)
            elif key in (10, 13, curses.KEY_ENTER):
                return index
            elif key == 27:
                raise Cancelled()

    def choose_many(self, step, title, copy, choices):
        names = list(choices)
        enabled = set()
        index = 0
        while names:
            top = self.page(
                step, title, copy,
                "↑ ↓  Select    Space  Toggle    A  Toggle all    Enter  Accept    Esc  Back",
            )
            count = max(1, self.s.getmaxyx()[0] - top - 3)
            start = max(0, index - count + 1)
            for n, name in enumerate(names[start : start + count], start):
                self.put(
                    top + n - start,
                    4,
                    ("[x] " if name in enabled else "[ ] ") + name,
                    self.colors[2] if n == index else 0,
                )
            self.s.refresh()
            key = self.s.getch()
            if key in (curses.KEY_UP, ord("k")):
                index = (index - 1) % len(names)
            elif key in (curses.KEY_DOWN, ord("j")):
                index = (index + 1) % len(names)
            elif key == ord(" "):
                enabled.symmetric_difference_update([names[index]])
            elif key in (ord("a"), ord("A")):
                enabled = set() if len(enabled) == len(names) else set(names)
            elif key in (10, 13, curses.KEY_ENTER):
                break
            elif key == 27:
                raise Cancelled()
        return sorted(enabled)

    def field(self, step, title, copy, initial="", secret=False, limit=255):
        value = initial
        try:
            self.cursor(True)
            while True:
                y = self.page(
                    step,
                    title,
                    copy,
                    f"Enter  Continue      Backspace  Delete      Esc  {self.escape_hint}",
                )
                text = "*" * len(value) if secret else value
                visible = text[-max(1, self.s.getmaxyx()[1] - 8) :]
                self.put(y, 4, "› " + visible, self.colors[1] | curses.A_BOLD)
                self.s.move(y, min(self.s.getmaxyx()[1] - 2, 6 + len(text)))
                key = self.s.get_wch()
                if key in ("\n", "\r", curses.KEY_ENTER):
                    return value
                if key == "\x1b":
                    raise Cancelled()
                if key in (curses.KEY_BACKSPACE, "\x7f", "\b"):
                    value = value[:-1]
                elif isinstance(key, str) and key.isprintable() and len(value) < limit:
                    value += key
        finally:
            self.cursor(False)

    def qr(self, step, title, url, labels, footer):
        matrix = qr_matrix(url)
        self.s.erase()
        h, w = self.s.getmaxyx()
        side = len(matrix[0])
        qrrows = (len(matrix) + 1) // 2
        if w < side + 28 or h < qrrows + 3:
            self.page(step, title, url, footer)
            self.s.refresh()
            return
        self.put(0, 2, " YEET OS ", self.colors[2] | curses.A_BOLD)
        self.put(0, 13, step, self.colors[1])
        top = max(2, (h - qrrows) // 2)
        for i in range(0, len(matrix), 2):
            # In a Linux text console each half-block is one square QR module.
            row = "".join(
                (" ", "▄", "▀", "█")[2 * int(a) + int(b)]
                for a, b in zip(
                    matrix[i], matrix[i + 1] if i + 1 < len(matrix) else [False] * side
                )
            )
            self.put(top + i // 2, 2, row, self.colors[4])
        col = side + 5
        self.put(3, col, title, curses.A_BOLD)
        line = 5
        for label in labels:
            for part in textwrap.wrap(label, max(15, w - col - 3)):
                self.put(line, col, part)
                line += 1
            line += 1
        self.put(h - 1, 2, footer, self.colors[1])
        self.s.refresh()

    def event(self, event, detail):
        if event == "poll":
            self.s.timeout(0)
            try:
                key = self.s.getch()
            finally:
                self.s.timeout(-1)
            if key in (ord("k"), ord("K")):
                while True:
                    path = self.field(
                        "TAILNET ENROLLMENT",
                        "Use a tagged key file",
                        "Enter the path to a single-use, persistent tag:catch key on this machine.",
                        "/run/yeet-authkey",
                    )
                    if Path(path).is_file():
                        return Path(path)
                    self.page(
                        "TAILNET ENROLLMENT",
                        "File unavailable",
                        path,
                        "Enter  Try again",
                    )
                    self.s.getch()
        elif event == "pair":
            if urlparse(detail).scheme != "https":
                raise SetupError("Expected an HTTPS login address.")
            self.qr(
                "TAILNET ENROLLMENT",
                "Scan to sign in",
                detail,
                [
                    "Open your phone camera and scan the code.",
                    "Approve this host in your Tailscale account. Your account needs permission to apply tag:catch.",
                    detail,
                ],
                "Waiting for approval…      K  Use key file",
            )
        else:
            self.page(
                "INSTALLING",
                "Setting up your host",
                detail,
                "Keep the installer attached until setup finishes.",
            )

    def clients(self, name, live):
        self.qr(
            "WORKSTATION SETUP",
            "Your Yeet client",
            CLIENT_GUIDE,
            [
                "Use a computer on the same tailnet.",
                "Scan for the client installation guide.",
                name,
            ],
            "Enter  Show commands",
        )
        self.s.getch()
        y = self.page(
            "WORKSTATION SETUP",
            "Deploy your first payload",
            "On your Mac or Linux workstation, sign into this tailnet and run these commands.",
            "Enter  Finish installation" if live else "Enter  Return to shell",
        )
        for i, cmd in enumerate(
            (
                CLIENT_INSTALL,
                "yeet config --host=" + name,
                "yeet run web nginx:alpine -p 8080:80",
                "yeet ssh",
            )
        ):
            self.put(y + 2 * i, 4, cmd, self.colors[1])
        self.s.refresh()
        self.s.getch()
        if live:
            self.finish_install("Yeet OS is installed")

    def finish_install(self, title, login=""):
        while True:
            self.page(
                "FIRST BOOT", title,
                "Press Enter to power off. If you’re connected over SSH, your session will close.\n"
                "Wait until the machine is fully off or the VM shows Stopped. "
                "Then pull the installer USB or eject the ISO from the VM’s virtual CD/DVD drive.\n"
                "Turn the machine back on to boot Yeet OS from disk.\n" + login,
                "Enter  Power off",
            )
            if self.s.getch() in (10, 13, curses.KEY_ENTER):
                run("systemctl", "poweroff")
                return

    def show_login(self):
        password_file = Path("/run/yeet-installer-login/password")
        host_key = Path("/etc/ssh/ssh_host_ed25519_key.pub")
        self.s.timeout(1000)
        try:
            while True:
                addresses = live_addresses()
                commands = [f"ssh -p 2222 -t root@{addr}" for addr in addresses]
                if HEADLESS_MEDIA.is_dir() and host_key.is_file() and commands:
                    lines = ["From your headless USB folder on your laptop:",
                             "ssh -F ssh_config -t yeet-os.local"]
                elif password_file.is_file() and host_key.is_file() and commands:
                    fingerprint = run("ssh-keygen", "-lf", str(host_key)).split()[1]
                    lines = commands + [
                        "Password: " + password_file.read_text().strip(),
                        "SSH host key: " + fingerprint,
                    ]
                else:
                    lines = [
                        "Waiting for the SSH server and a network address.",
                        "Connect Ethernet to a network with DHCP, or continue here.",
                    ]
                self.page(
                    "LIVE INSTALLER",
                    "Install from your laptop",
                    "On the same network, open a terminal and run:\n"
                    + "\n".join(lines),
                    "Enter  Set up here     N  Configure live network",
                )
                key = self.s.getch()
                if key in (ord("n"), ord("N")):
                    curses.endwin()
                    subprocess.run(["nmtui"])
                    self.s.refresh()
                if key in (10, 13, curses.KEY_ENTER):
                    return
        finally:
            self.s.timeout(-1)

    def wait_for_zfs_key(self, dataset, verified):
        endpoints = installer_ssh_endpoints()
        if not endpoints:
            raise SetupError("Connect the installer to your network, then return here to send the key.")
        index = 0
        if len(endpoints) > 1:
            index = self.choose("ZFS KEYS", "Which installer address can your workstation reach?",
                                "", [host for host, _ in endpoints])
        host, port = endpoints[index]
        ssh = ["ssh"] + (["-F", "ssh_config"] if HEADLESS_MEDIA.is_dir() else []) + ["-T"] + (["-p", str(port)] if port != 22 else [])
        command = shlex.join([*ssh, "root@" + host, "yeet-zfs-key", dataset]) + " < KEYFILE"
        self.s.timeout(500)
        try:
            redraw = True
            while True:
                if verified():
                    self.s.timeout(-1)
                    self.choose("ZFS KEYS", "Key verified", f"{dataset} is unlocked.",
                                ["Back to encrypted datasets"])
                    return
                if redraw:
                    width = max(24, min(76, self.s.getmaxyx()[1] - 9))
                    lines = textwrap.wrap(command, width - 2, break_on_hyphens=False, break_long_words=False)
                    self.page("ZFS KEYS", "Waiting for the key",
                              "In a second terminal on your workstation, run this command. Replace KEYFILE "
                              "with the path to your backup.\n" + " \\\n".join(lines)
                              + "\nThis screen updates when the key is verified.",
                              "Enter  Back to datasets      Esc  Main menu")
                key = self.s.getch()
                if key in (10, 13, curses.KEY_ENTER):
                    return
                if key == 27:
                    raise Cancelled()
                redraw = key == curses.KEY_RESIZE
        finally:
            self.s.timeout(-1)

    def review_text(self, step, title, summary):
        lines = self.wrap_copy("\n".join(summary))
        while len(lines) > (capacity := max(1, self.s.getmaxyx()[0] - 12)):
            self.choose(step, title, "\n".join(lines[:capacity]),
                        ["Continue review"])
            lines = lines[capacity:]
        return "\n".join(lines)

    def confirm_disk(self, summary, disk):
        copy = self.review_text("REVIEW", "Review installation", [*summary, f"Type {disk} to erase the OS disk."])
        return self.field("REVIEW", "Review installation", copy)

    def wizard(self):
        live = "YEET_OS_SOURCE" in os.environ
        if not live:
            with locked():
                self.clients(existing_host(self.event), False)
            return
        while True:
            try:
                from storage_ui import fresh_layout, open_shell, recover

                machine = machine_profile(self)
                choice = self.choose(
                    "INSTALLER",
                    "Set up Yeet OS",
                    "Fresh installs and replacement disks need internet access to download packages. Storage is reviewed before any disk is erased.",
                    [
                        "Install a fresh host",
                        "Recover an existing host",
                        "Open a rescue shell",
                    ],
                )
                if choice == 2:
                    open_shell(
                        self, "Yeet OS rescue shell. Type exit to return to setup."
                    )
                    continue
                recovery = recover(self) if choice == 1 else None
                if choice == 1 and recovery is None:
                    continue
                devices = disks()
                if not devices:
                    raise SetupError(
                        "No unused disk of at least 10 GiB is available. The boot media is excluded."
                    )
                sel = self.choose(
                    "1 / 4   STORAGE",
                    "Choose the installation disk",
                    "Setup will replace every partition on the selected disk.",
                    [
                        f"{d['path']}   {d['size'] / 1024**3:.1f} GiB   {d['model'] or ''} {d['serial'] or ''}"
                        for d in devices
                    ],
                )
                dev = devices[sel]
                disk = dev["path"]
                name = (
                    recovery[1]["hostname"]
                    if recovery
                    else (
                        machine["hostname"]
                        if machine
                        else self.field(
                            "IDENTITY",
                            "Name your host",
                            "Choose the name you will use from your workstation.",
                            "yeet-home",
                        )
                    )
                )
                layout, guided = (
                    (recovery[1]["layout"], None)
                    if recovery
                    else fresh_layout(self, name, machine, disk)
                )
                server = (layout or {}).get("catchHostname", name)
                settings = (layout or {}).get("tailnet") if recovery else None
                password = ""
                public_keys = [machine["sshPublicKey"]] if machine else []
                network = None
                auth_key = ""
                if not machine:
                    if self.choose(
                        "NETWORK",
                        "Network after reboot",
                        "The installer keeps its current address until you reboot.",
                        ["Automatic (DHCP)", "Static IPv4"],
                    ):
                        nics = discovery_interfaces({})
                        if not nics:
                            raise SetupError("No Ethernet adapter was found.")
                        nic = nics[
                            self.choose(
                                "NETWORK", "Choose the Ethernet adapter", "", nics
                            )
                        ]
                        network = dict(
                            mode="static", interface=nic, **static_addresses(self)
                        )
                        validate_network(network)
                    public_keys = choose_login_keys(self)
                    password = self.field(
                        "LOCAL ACCESS",
                        "Set a console password",
                        "Use this password to sign in locally as yeet. Use sudo -s for a root shell.",
                        secret=True,
                    )
                    if not password or password != self.field(
                        "LOCAL ACCESS",
                        "Confirm your password",
                        "Enter your console password again.",
                        secret=True,
                    ):
                        raise SetupError(
                            "The passwords must match and contain at least one character."
                        )
                if not settings:
                    options = ["Connect the machine, Yeet server and services"]
                    options.append("Keep the recovered Yeet server" if recovery else
                                   "Connect only the Yeet server")
                    mode = self.choose("TAILSCALE", "Connect to your tailnet",
                                       "Full setup uses one OAuth client secret from your tailnet.", options)
                    if mode == 0:
                        server, settings, auth_key = tailnet_setup(
                            self, name, server if recovery else "yeet-" + name, recovery=bool(recovery))
                    elif not recovery and not machine:
                        auth_key = self.field("TAILSCALE", "Connect your Yeet server",
                            "Press Enter for browser sign-in or paste a one-time key for tag:catch.",
                            secret=True).strip()
                        if auth_key and not auth_key.startswith("tskey-auth-"):
                            raise SetupError("Enter a Tailscale auth key or leave the field blank.")
                summary = [
                    f"Erase {disk}   {dev['size'] / 1024**3:.1f} GiB   {dev['model'] or 'Disk'} {dev['serial'] or ''}".rstrip(),
                    f"Host   {name}",
                    "SSH login as yeet   " + (
                        f"{len(public_keys)} authorized " + ("key" if len(public_keys) == 1 else "keys")
                        if public_keys else "No public keys"
                    ),
                ]
                if settings:
                    summary.extend([f"SSH   yeet@{name}", f"Yeet server   {server}",
                                    f"Service enrollment   {settings['serviceTag']}"])
                    if recovery and (layout or {}).get("tailnet"):
                        summary.append("Restore the saved machine and Yeet server identities.")
                if guided:
                    summary.extend(guided.summary())
                elif layout:
                    from zfs_keys import verified_keys

                    roots = sorted(verified_keys(layout))
                    if roots:
                        summary.append("Verified ZFS keys: " + ", ".join(roots))
                        summary.append("Yeet OS will save these keys on the new OS disk and unlock your data "
                                       "on every reboot. Keep your key backup.")
                if network:
                    summary.append(
                        f"Network   {network['address']} on {network['interface']}"
                    )
                for label, loc in (
                    (
                        ("Yeet host data", layout["data"]),
                        ("App files", layout["services"]),
                    )
                    if layout
                    else (
                        ("Yeet host data", {"path": "/var/lib/yeet"}),
                        ("App files", {"path": "/var/lib/yeet/services"}),
                    )
                ):
                    action = (
                        "Preserve"
                        if recovery
                        else "Create" if loc.get("create") else "Use"
                    )
                    summary.append(
                        f"{label}   {action} {loc.get('dataset', loc['path'])}"
                    )
                if layout and layout.get("engineStorage"):
                    summary.append(
                        "Reuse the selected Docker and containerd filesystems."
                    )
                elif layout and layout["data"].get("dataset"):
                    summary.append(
                        "Docker volumes and images will be stored with your Yeet host data."
                    )
                if recovery:
                    summary.append(
                        "The original host must be offline before this identity starts."
                    )
                confirm = self.confirm_disk(summary, disk)
                plan = dict(
                    version=1,
                    disk=disk,
                    erase=confirm,
                    serial=dev["serial"],
                    hostname=name,
                    catchHostname=server,
                    tailnet=settings,
                    password=password,
                    network=network,
                    layout=layout,
                    ssh_public_keys=public_keys,
                    source_offline=bool(recovery),
                    recover_dataset=recovery[0] if recovery else None,
                    legacy=recovery[1].get("legacy") if recovery else None,
                )
                with locked(), contextlib.ExitStack() as inputs:
                    key_path = None
                    if auth_key:
                        key_file = inputs.enter_context(
                            tempfile.NamedTemporaryFile(dir="/run", mode="w")
                        )
                        key_file.write(auth_key)
                        key_file.flush()
                        key_path = Path(key_file.name)
                    result = install(plan, key_path, self.event, guided=guided)
                login = "After boot, sign in as yeet at the console."
                if public_keys:
                    login = f"On your LAN, run ssh yeet@{name}.local\n"
                    if settings:
                        login += f"With tailnet access to port 22, run ssh yeet@{name}\n"
                self.finish_install("Yeet OS is installed", login + f"\nYeet server: {result}")
                return
            except Cancelled:
                continue
            except (SetupError, OSError, ValueError, KeyError) as exc:
                self.page(
                    "SETUP", "Setup needs attention", str(exc), "Enter  Return to setup"
                )
                self.s.getch()


@contextlib.contextmanager
def seed_file(path):
    if path:
        yield Path(path).resolve()
        return
    with tempfile.TemporaryDirectory(prefix="yeet-seed-") as mnt:
        run("mount", "-o", "ro,nosuid,nodev,noexec", "/dev/disk/by-label/YEETSEED", mnt)
        try:
            yield Path(mnt, "install.json")
        finally:
            run("umount", mnt)


def unattended(path):
    with seed_file(path) as seed:
        config = json.loads(seed.read_text())
        key = None
        if config.get("oauth_secret_file") and config.get("auth_key_file"):
            raise SetupError("Choose either OAuth setup or a Yeet-server-only auth key.")
        if config.get("oauth_secret_file"):
            config.setdefault("tailnet", dict(osTag="tag:yeet-host", serviceTag="tag:app", autoServices=True))
        file = config.get("oauth_secret_file") or config.get("auth_key_file")
        if file:
            key = (seed.parent / file).resolve()
            if not key.is_relative_to(seed.parent) or not key.is_file() or not key.read_text().strip():
                raise SetupError("Supply a nonempty enrollment credential alongside the install plan.")
        elif not config.get("recover_dataset"):
            raise SetupError("Supply an oauth_secret_file or auth_key_file alongside the install plan.")
        action = config.get("on_success", "reboot")
        if action not in ("reboot", "poweroff", "stay"):
            raise SetupError("Unknown on_success action.")
        config["unattended"] = True

        def progress(event, detail):
            if event == "progress":
                print(detail, flush=True)

        name = install(config, key, progress)
        print(
            f"Yeet OS installed. On your workstation run: yeet config --host={name}",
            flush=True,
        )
    if action != "stay":
        run("systemctl", action)


def main():
    args = argparse.ArgumentParser()
    args.add_argument(
        "--auto", action="store_true", help="install from YEETSEED/install.json"
    )
    args.add_argument("--config", help="explicit unattended JSON plan")
    args.add_argument("--select-uplink", action="store_true", help=argparse.SUPPRESS)
    args.add_argument("--show-login", action="store_true", help=argparse.SUPPRESS)
    options = args.parse_args()
    if os.geteuid() != 0:
        raise SetupError("Run yeet-setup as root.")
    original = os.environ.get("SSH_ORIGINAL_COMMAND", "")
    if original.startswith("yeet-zfs-key"):
        args = original.split()
        if len(args) != 2 or args[0] != "yeet-zfs-key" or os.isatty(0) or "YEET_OS_SOURCE" not in os.environ:
            raise SetupError("Use ssh -T root@INSTALLER yeet-zfs-key POOL/ROOT < KEYFILE on the installer SSH port.")
        from zfs_keys import upload

        upload(args[1], sys.stdin.buffer)
        print(f"Verified the key and unlocked {args[1]}. Return to setup to continue.")
        return
    if options.select_uplink:
        machine_profile()
        return
    if options.auto or options.config:
        if "YEET_OS_SOURCE" not in os.environ:
            raise SetupError("Boot the installer media for a disk install.")
        with locked():
            unattended(options.config)
    else:
        tty = os.ttyname(0) if os.isatty(0) else ""
        if re.fullmatch(r"/dev/tty[0-9]+", tty):
            size = os.get_terminal_size()
            if size.columns >= 150 and size.lines >= 46:
                subprocess.run(["setfont", "-C", tty, "-d"], capture_output=True)
        if os.environ.get("TERM") in ("", "dumb", None) and os.isatty(0):
            os.environ["TERM"] = "xterm"

        def interactive(screen):
            ui = Console(screen)
            if (
                options.show_login
                and "YEET_OS_SOURCE" in os.environ
                and re.fullmatch(r"/dev/tty(?:S)?[0-9]+", tty)
            ):
                ui.show_login()
            ui.wizard()

        curses.wrapper(interactive)


if __name__ == "__main__":
    try:
        main()
    except (SetupError, OSError, ValueError, KeyError) as exc:
        sys.exit(str(exc))
    except (Cancelled, KeyboardInterrupt):
        sys.exit(130)
