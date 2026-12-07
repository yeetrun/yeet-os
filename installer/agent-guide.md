# Yeet OS host administration

Yeet OS is a NixOS system that runs Catch and the Yeet CLI. For applications,
services, and guests managed by Catch, run `yeet skill show` and follow the
workload guide printed by the installed CLI.

## Orient to the host

- Confirm the machine and account with `hostname` and `id`. Run
  `yeet-os status` to see the running release, the release selected for the
  next boot, and any pending reboot. If Yeet OS is absent, identify the
  platform before choosing an administration or update procedure.
- Sign in as `yeet` over ordinary SSH or at the console. Use `sudo` for
  host administration. A `yeet ssh` host shell also runs as `yeet` but depends
  on Catch. Prefer ordinary SSH or the console before changing Catch, the
  network, or the OS generation.
- For apps deployed from this host, use `~/yeet-services` in the `yeet` user's
  home. It is normally `/home/yeet/yeet-services`. Read its README and
  `yeet.toml` before deploying. Work as `yeet` so files and project settings
  stay with that account. From a root shell, use `sudo -iu yeet` before opening
  the workspace. Keep app sources and deploy configuration there. Installed
  workload state lives on the configured service storage.
- The `yeet` user can inspect and manage this host's workloads without sudo.
  Use `yeet --host=localhost status` to explicitly select the local Catch
  socket. A project or client default can point to a different host.

## Inspect first

```sh
yeet-os status
systemctl --failed
systemctl is-active catch docker containerd
sudo journalctl -u catch -b -n 80 --no-pager
yeet --host=localhost status
```

Use the checks that match the task. For connectivity, check the affected
link, address, and route with `ip -br address` and `ip route`. Use
`tailscale status` for the machine's Tailscale connection and Yeet status for
Catch. For storage, use `lsblk -f`, `findmnt`, and `df -h` to identify
devices, filesystems, and actual mountpoints. On a ZFS host, use
`sudo zpool status -x` and targeted `sudo zfs list` output.

Read logs for the failing unit in the relevant boot before changing it.
Catch-managed service units and their boot links live under
`/var/lib/yeet-systemd`. Use Yeet to change those workloads and systemd
to inspect their units. Use `sudo catch host-check` when investigating the
container runtime or workload sandbox.

## Configure one machine

- Edit `/etc/nixos/local/default.nix` for persistent host-wide settings such
  as packages, mounts, and NixOS services. It can import other modules from
  the same directory. Inspect `host.json`, `machine.json`, `layout.json`, and
  `firmware.json` under `/etc/nixos` as relevant and cross-check against the
  live system. Keep routine overrides in the local module. The running
  generation's Yeet OS modules are under `/run/current-system/yeet-os-source`.
- For a host-wide flake dependency, add `/etc/nixos/local/flake.nix` beside
  `default.nix` and export `nixosModules.default`. Run
  `sudo nix flake lock path:/etc/nixos/local` and keep the resulting lock with
  the local configuration. To update one input, run
  `sudo nix flake update NAME --flake path:/etc/nixos/local` before rebuilding.
- Apply changes with `sudo yeet-os rebuild` using the selected release's
  pinned nixpkgs. Use `sudo yeet-os rebuild --boot-only` to stage a generation
  for a maintenance window. Verify the intended settings and affected units
  after activation.
- Change personal tools and shell settings using
  `~/.config/home-manager/home.nix` and `home-manager switch` as `yeet`.
  Use the system module for packages or settings that every user or a service
  needs.
- Keep credentials out of Nix expressions and the Nix store. Verify console
  or separate management access before applying network, SSH, firewall, or
  boot changes that could disconnect the current session.

## Upgrade or roll back

1. Run `yeet-os check` and record the running release, next-boot release, and
   current health of the affected system and workloads.
2. Run `sudo yeet-os upgrade` from ordinary SSH or the console. If the
   connection uses `yeet ssh`, use a detached systemd job so the upgrade
   survives a Catch restart. Use `sudo yeet-os upgrade --boot-only` when
   activation should wait. For a staged rollout from local release assets,
   use `yeet-os check --manifest <path>` and the same manifest for `upgrade`.
3. Run `yeet-os status` again. An upgrade can activate immediately, take
   effect only on the next boot, or require a reboot for new boot components.
   Reboot if needed and within the user's maintenance scope. Reconnect and
   check the running release, failed units, key mounts, and workload health.
4. To revert the OS generation, use `sudo yeet-os rollback` and reboot into
   the selected prior generation. If remote access is down, use the boot menu
   from the console. Review the local Nix module before another rebuild.
   Use Yeet's service rollback or snapshot workflows for application changes.

From a Catch-mediated shell, start the update as an independent unit:

```sh
sudo systemd-run --unit=yeet-os-upgrade --collect \
  --setenv=PATH=/run/current-system/sw/bin \
  /run/current-system/sw/bin/yeet-os upgrade
```

After reconnecting, read `sudo journalctl -u yeet-os-upgrade` and check
`yeet-os status`. If the connection dropped midway, inspect the job and the
selected generation before starting another update.

## Preserve data and access

Identify the OS disk, workload storage, and any dependent mounts from the
live system before planning a storage change. Use the Yeet OS recovery
workflow for a replacement boot disk. Confirm the exact disk and recovery
source before any write. Preserve the `yeet` account's workspace and home
configuration as well as local Nix modules, Catch state, workload data, and
external volumes or datasets needed by the apps.

For enrollment and access, use the setup wizard and the host's configured SSH
keys and Tailscale grants. Keep secret contents out of diagnostics and rely
on reported state and fingerprints when verifying credentials.

- [Host configuration, upgrades, and Home Manager](https://github.com/yeetrun/yeet-os/blob/main/docs/host.md)
- [Installer and disk recovery](https://github.com/yeetrun/yeet-os/blob/main/docs/install.md)
- [Yeet workload documentation](https://yeetrun.com/docs/cli/yeet-cli)
