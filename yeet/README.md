# yeet

Deploy containers, VMs, binaries, scripts, and cron jobs from your workstation to a Yeet OS host.

The normal way to run a little infrastructure is to accidentally build a platform. You start with SSH, add some shell scripts, decide you need a deploy box, invent a secrets story, bolt on a dashboard, and eventually discover that the dashboard is mostly a slower way to run SSH.

We built `yeet` because we didn't want any of that.

You run `yeet` on your workstation. Yeet OS runs the server daemon, `catch`. Your workstation sends commands to it over Tailscale. Catch turns those commands into boring Linux things you can still inspect when something goes wrong: systemd units, Docker Compose projects, containers, cron jobs, files, and VMs.

There isn't a control plane hiding behind the curtain. There are just fewer places for state to hide.

<p>
  <a href="https://yeetrun.com"><strong>yeetrun.com</strong></a>
  · <a href="https://yeetrun.com/docs/getting-started/quick-start">Quick Start</a>
  · <a href="https://yeetrun.com/docs/getting-started/host-setup">Host Setup</a>
  · <a href="https://yeetrun.com/docs">Docs</a>
</p>

## What yeet is for

We use yeet for the awkward middle ground between "we can SSH in and run this" and "apparently we operate a miniature cloud provider now." If you have one or more Linux hosts and want to run real services on them, that's the territory.

Yeet can deploy:

- Docker Compose stacks
- Container images
- Local Dockerfiles
- Linux binaries
- Shell scripts
- Cron jobs
- Linux VMs on KVM-capable hosts

Yeet fits single-operator homelabs and small private infrastructure, and it expects Linux hosts with systemd. Native binaries, scripts, and cron jobs run as the unprivileged `yeet-svc` account by default. Docker and VM identities stay in their own runtimes, where they belong.

This is for hosts you control. It is not a multi-tenant platform, and we don't want the convenience of the tool to suggest otherwise.

## The model

Yeet is deliberately two pieces:

- `yeet`: the CLI on your workstation.
- `catch`: the daemon on each Linux host you manage.

Yeet OS starts Catch when the host boots. Use the machine hostname for SSH and its Yeet server name for deployments.

## Quick start

Install the host using the [Yeet OS installation guide](https://github.com/yeetrun/yeet-os#install-yeet-os). On your workstation, run:

```sh
curl -fsSL https://github.com/yeetrun/yeet-os/releases/latest/download/install.sh | sh
yeet config --host=yeet-minilab
```

Use the server name you chose in the installer.

### 4. Confirm the host works

```bash
yeet version
yeet status
```

If you have more than one Catch host:

```bash
yeet --host=<catch-host> status
```

Save a default:

```bash
yeet config --host=<catch-host>
```

### 5. Create a service workspace

Yeet writes `yeet.toml` after a successful deploy, so put services in a directory you mean to keep. Temporary directories always feel permanent right up until they make their point.

```bash
mkdir -p ~/yeet-services
cd ~/yeet-services
```

For multi-host status without a workspace, set `default_host` and an optional `hosts` array in the client config. Bare `yeet status` queries each distinct host.

After setup, yeet can remember this workspace in `$XDG_CONFIG_HOME/yeet/config.toml`, which lets commands from other directories find the right `yeet.toml`. If the current directory already has a `yeet.toml`, interactive commands such as `yeet status` can offer to adopt it as the saved workspace.

That file is the local bit of state that makes a command elsewhere behave as if you ran it from the workspace. Nothing more mysterious than that.

### 6. Run something disposable

```bash
yeet run -p 18080:80 hello nginx:alpine
yeet status hello
yeet logs hello
```

Make Catch prove it can reach the published port:

```bash
yeet ssh -- curl -fsS http://127.0.0.1:18080/ >/dev/null
```

Remove it:

```bash
yeet rm --clean hello
```

Read the prompt. `--clean` means what it says: it deletes service data, including VM disks and exclusively owned Docker volumes, and removes the local `yeet.toml` entry.

## Common deploys

Once Catch exists, most deploys collapse to one command. Run these from a service workspace so yeet has somewhere sensible to remember what you did.

### Guided deploy

```bash
yeet run --web
yeet run --web <svc>
yeet run --web <svc> ./compose.yml
```

### Compose

```bash
yeet run <svc> ./compose.yml
```

Set port mappings in the Compose file or pass `-p HOST:CONTAINER` for the
Compose service named `<svc>`. Saved `ports` in `yeet.toml` are reapplied on
redeploy. Use `--env-file=./app.env` to upload the environment before the
payload; the first payload can still choose its initial `--net` settings.

### Container image

```bash
yeet run -p 8080:80 <svc> nginx:alpine
```

### Dockerfile

```bash
yeet run <svc> ./Dockerfile
```

### Local image

```bash
yeet docker push <svc> <local-image>:<tag> --run
```

### Binary

```bash
GOOS=linux GOARCH=amd64 go build -o ./bin/<svc> ./cmd/<svc>
yeet run <svc> ./bin/<svc>
```

For an existing native service, that command replaces the executable and
keeps the active configuration, including after a rollback. It skips saved
environment files. Supply an env file explicitly to update it.

### Script

```bash
yeet run <svc> ./script.sh -- --app-flag value
```

### Native sandboxing

Native processes are where "just run this binary" quietly becomes "let this binary see the host." Native binaries, shebang scripts, and scheduled jobs therefore run through Bubblewrap by default. To choose direct execution for a service, or turn sandboxing back on:

```bash
yeet service set api --sandbox=on
yeet service set api --sandbox=off
```

`--sandbox=off` is the explicit escape hatch. That choice is independent of `--run-as=root` and the selected network mode because filesystem visibility, process identity, and networking are different boundaries.

The default sandbox mounts the service data directory read-write, then mounts the payload and required host runtime files read-only. `/tmp` and `/run` are private. `/root`, `/home`, `/var`, `/sys`, and other services simply are not there unless the fixed runtime policy or an explicit exposure requires them.

Use `--sandbox-ro` to expose another read-only file or directory, and `--sandbox-rw` for a writable directory. Both flags accept `SOURCE` or `SOURCE:DEST`, and both can be repeated:

```bash
yeet run api ./api --sandbox-ro=/etc/api --sandbox-rw=/srv/api-cache:/cache
```

For an existing service, a mentioned read-only or writable list is the complete desired list for that access class. Catch refuses to guess that an omitted entry should disappear. Preserve the current entries while adding another, or use the class-specific `reset` token when you really mean to replace the list:

```bash
yeet service set api --sandbox-ro=/etc/api --sandbox-ro=/etc/ssl
yeet service set api --sandbox-ro=reset --sandbox-ro=/etc/api
```

An exposure-only `service set` command changes an `off` service to `on`. To edit dormant exposures while keeping direct execution, repeat the state in the same command:

```bash
yeet service set api --sandbox=off --sandbox-ro=/etc/api
```

Sandboxed workloads get new user, PID, IPC, and UTS namespaces while inheriting the network mode and systemd cgroup Yeet already selected. That sharply limits filesystem and process visibility. It does not turn a process into a VM. A root workload still shares the host kernel, so an escape still has host-root consequences.

Yeet OS includes Bubblewrap. Catch probes the sandbox as a non-root user before activating a sandboxed native service.

A service with `--sandbox=off` does not require Bubblewrap. An exposure-only edit changes an `off` service to `on`, so it also runs the dependency readiness work; include `--sandbox=off` in that edit if you only want to prepare dormant exposures. The [native sandboxing guide](https://yeetrun.com/docs/concepts/native-sandboxing) has the complete policy and troubleshooting steps.

### Scheduled job

```bash
yeet run backup ./backup --cron="0 3 * * *" --run-as=backup --net=iso -- --full
```

Scheduling is the same native deployment model with a clock attached. It works for native binaries and shebang scripts, and scheduled runs deploy or redeploy the payload with native service options such as `--run-as`, `--net=iso`, environment files, custom service roots, ZFS, snapshots, and payload arguments after `--`.

If you rerun a scheduled service without `--cron`, yeet preserves the installed schedule. Passing a non-empty `--cron` value replaces it. A scheduled name does not silently become an ordinary service: remove it with `yeet rm`, then recreate it without `--cron`.

Change only the schedule of an installed scheduled native service without a
payload:

```bash
yeet service set backup --cron="30 2 * * *"
```

`service set --cron` works only for an already scheduled native binary or script. It does not convert an ordinary, container, or VM service into a scheduled service, cannot clear a schedule or combine with another service mutation, and leaves the server-side payload and other settings alone. After Catch updates the schedule, yeet updates a matching `yeet.toml`. If the local config is absent or cannot be saved, `yeet service sync <svc>` pulls reality back into the workspace.

Native binaries, scripts, and scheduled jobs run as the managed `yeet-svc` system account by default. If the workload genuinely needs an existing host identity, choose it with `--run-as=USER[:GROUP]`:

```bash
yeet run <svc> ./bin/<svc> --run-as=app:app
```

Docker execution identities stay in Compose (`user:`), while VM host execution uses the separate `yeet-vm` jailer account. Use `service set` to change a native service identity:

```bash
yeet service set <svc> --run-as=yeet-svc
yeet service set <svc> \
  --service-root=/var/lib/yeet/services/<svc> \
  --copy \
  --run-as=yeet-svc
```

This stops the native workload, verifies the service root, updates ownership and systemd definitions as one rollback-safe transaction, then restores the prior running state. ZFS-backed roots stay on their configured dataset. Non-root native workloads cannot request privileged host ports below 1024, so use a higher host port or keep that workload explicitly root-owned.

Custom service roots must live below host-controlled directories. Every parent must be owned by root and must not be group- or world-writable. `/srv/apps` and ZFS mountpoints are typical choices; a workload-owned home directory is rejected because the workload could replace paths while Catch is operating on them. For an operator-created account, systemd also applies that account's configured supplementary groups, so review memberships such as `docker` before selecting it. `yeet ssh <svc>` deliberately clears supplementary groups to give the service shell a narrower view.

### VM

```bash
yeet vm images catalog
yeet run <vm> vm://ubuntu/26.04
yeet ssh <vm>
```

Yeet OS runs Firecracker and QEMU side by side. Both appear in `yeet status`
and use the same service names, storage roots, networking and lifecycle commands.
Start with Firecracker for a small Linux service. Choose QEMU when you need
firmware, a graphical installer, an existing boot disk or nested virtualization.
Both require x86-64 Yeet OS with KVM and TAP support. Standalone Catch can
continue to serve container workloads.

## Create a full VM

```bash
yeet run worker vm://ubuntu/26.04 --engine=qemu --memory=4g --vcpus=2 --disk=32g
yeet run runner vm://ubuntu/26.04 --nested-kvm --memory=6g --vcpus=4 --disk=64g
```

Ubuntu offers both engines. NixOS currently offers Firecracker. The default
for both managed images is Firecracker. QEMU hardware options imply QEMU,
and conflicting choices fail before creation. A machine keeps its engine
and disk across restarts. To move between engines, create another service
and migrate the workload.

Managed QEMU Ubuntu boots via UEFI with a private variable store. Cloud-init
sets up networking and the SSH key on first boot. Use `--display` for graphical
access. QEMU reserves its full memory allocation. Omit `--memory-min` and
balloon settings. Enable nested KVM only for trusted guests and test
`/dev/kvm` inside the VM before starting a build.

## Boot your own disk or installer

```bash
yeet vm images import lab/server ./server.qcow2 --firmware=bios
yeet run server vm://lab/server --net=lan --disk=64g --display
yeet run desktop --iso=./linux.iso --net=lan --memory=4g --disk=40g
```

Use a self-contained raw or QCOW2 disk. Select firmware that matches
the installed boot loader. The target disk must fit the virtual size.
Imports and installers require an explicit LAN connection to a host
bridge. They supply their own users, networking and SSH configuration.
A successful launch alone does not establish that these guests are ready.

Ask the Codex composer to create a VM or use `yeet run`. Open an existing VM
in the host dashboard to use the power controls beside the tabs. Start and
Shut Down require the management and SSH grants. Restart requires the
management grant. Shut Down asks the guest to power off and waits for it
to stop. It never forces a shutdown.

Firecracker guests with a poweroff-capable `yeet-agent` use vsock for both
dashboard shutdown and `yeet stop`. No guest SSH key or network connection
is needed. On older guests the dashboard hides Shut Down and `yeet stop`
uses your SSH key. Upgrading Yeet OS alone leaves the guest agent unchanged.

For a graphical QEMU guest, use **Display** to finish installation. Each
connection requires management and SSH permissions and a fresh ticket.
The installer boots once. Shut down the guest, eject the ISO in **Display**,
then start the guest from disk.

```bash
yeet stop desktop
yeet vm eject desktop
yeet start desktop
```

For recovery, import a compatible ISO with `yeet vm images import lab/rescue ./rescue.iso`
and run `yeet vm attach desktop lab/rescue` while stopped. A graceful stop
requests guest shutdown. Use `yeet stop desktop --force` only if prepared
to lose unwritten data.

Create and restore a VM disk recovery point on a ZFS-backed VM:

```bash
yeet snapshots create <vm> --comment "before package upgrade"
yeet snapshots restore <vm> <snapshot> --stop --start --yes
```

Firecracker supports crash-consistent live disk snapshots. Stop QEMU before creating or restoring a recovery point. The point covers all disks and persistent firmware state. File-backed VMs have no ZFS recovery points.

Service names created by `yeet run` must use lowercase letters, numbers, and dashes, start with a letter, and end with a letter or number. Boring names survive shell scripts.

After a deploy succeeds, rerun the saved service with:

```bash
yeet run <svc>
```

## Operating services

Status:

```bash
yeet status
yeet status <svc>
yeet status <svc-a> <svc-b>
yeet info
yeet info <svc>
```

Logs:

```bash
yeet logs <svc>
yeet logs -f <svc>
```

Shells and commands:

```bash
yeet ssh
yeet ssh <svc>
yeet ssh -- uname -a
yeet ssh <svc> -- ls -la
```

After installation, host and regular service shells go through Catch over Tailscale. They do not need the original host SSH key or host password. VM services are different: they still connect to the guest operating system with SSH keys.

Lifecycle:

```bash
yeet restart <svc>
yeet stop <svc>
yeet start <svc>
yeet rm <svc>
```

`yeet rm <svc>` stops a running service before removing it, keeps service data by default, and prompts before removing the local config entry. If Docker shutdown fails or cannot be verified, the service configuration remains available for retrying removal. Add `--clean` only when you mean to remove the data too. For Docker services, `--clean-data` and `--clean` also delete project-owned named volumes and anonymous volumes attached to the removed containers. External volumes, volumes used by another container, and bind-mounted data outside the service root remain. Docker images stay cached.

If a native `--net=iso` service is quarantined, `start` and `restart` leave it stopped and preserve the recorded diagnostic. That is intentional: automatically retrying a workload after its isolation boundary failed would turn a loud failure into a quiet policy change. Correct the reported failure, then inspect the service before recovering the quarantined record manually on the Catch host:

```bash
yeet info <svc>
```

`yeet stop <svc>` does not clear quarantine. Recovery requires an operator to verify the isolation boundary and runtime before clearing the record by hand.

## Targeting hosts

Use Catch hostnames for normal commands:

```bash
CATCH_HOST=<catch-host> yeet status
yeet --host=<catch-host> status
yeet status@<catch-host>
yeet run <svc>@<catch-host> ./compose.yml
```

For a second Catch host, choose a distinct Catch hostname during setup:

```bash
yeet config --host=yeet-lab
```

Save the default:

```bash
yeet config --host=<catch-host>
```

## Networking

Networking gets confusing when a mode is described only by who can connect to it. DNS and outbound traffic move too, sometimes through a different gateway, so Yeet makes the whole choice explicit:

- `--net=svc`: private service network, yeet DNS, normal outbound internet through the catch host.
- `--net=svc,ts`: `svc` behavior plus a service-owned Tailscale identity. Use this for most Tailscale-exposed services.
- LAN IPv6 defaults to off. Add `--ipv6=on` to a mode including `lan` for dual-stack services, scheduled jobs, containers or VMs.
- `--net=lan`: LAN or VLAN address. Outbound internet comes from that network's DHCP gateway.
- `--net=ts`: tailnet-only unless you configure a Tailscale exit node.
- `--net=iso`: stable private address with public IPv4 egress, public-only DNS,
  and no workload-initiated access to catch, LAN, `svc`, Tailscale, or other
  isolated projects. Catch can still connect to the workload on any port.
- `--net=iso,ts`: `iso` behavior plus a service-owned Tailscale identity for
  supported container-backed payloads.

Choose network flags on `yeet run` when you first deploy a service. For an existing non-VM service, change the network through `service set`:

```bash
yeet service set <svc> --net=iso
yeet service set <svc> --net=ts --ts-tags=tag:app
yeet service set <svc> --net=host
yeet service set <svc> --ts-exit=
```

`--net` replaces the complete mode set. Other supplied network flags patch one setting, and an explicit empty value clears an optional setting. Any result that includes `ts` must keep at least one Tailscale tag. The mutation restarts the service immediately. If Catch changes the live service but the local config cannot be saved, `yeet service sync <svc>` makes the workspace agree with the host again.

To replace an image with a Compose file, use the same service name. For example, after deploying `yeet run web nginx:alpine`, run `yeet run web ./compose.yaml`. Yeet reads the network settings from the host and keeps the service’s Tailscale identity and addresses. Use `yeet service set` to change the network.

Stop a VM before changing its network with `yeet vm set`:

```bash
yeet stop <vm>
yeet vm set <vm> --net=lan
yeet vm set <vm> --net=svc,lan --macvlan-parent=vmbr0
yeet start <vm>
```

VM `--net=lan` attaches the guest TAP to a host bridge. Configure the bridge in the host networking settings.

The `iso` mode supports VMs, native binaries and scripts, timer-backed jobs, and supported container payloads. Native and timer workloads get the same isolated networking whether they run as root or another account. The mode does not change identity or privilege policy, and we do not claim that it contains a hostile host-root process. VMs use `iso` alone and can install Tailscale inside the guest when needed. Isolated networking also rejects published ports and unsafe Compose features.

Read the networking docs before combining modes on a real service. Future you is still the person who has to debug it.

## Storage

ZFS is optional. Really.

If you use a ZFS services root, yeet treats it as a dataset prefix. Services below it get child datasets, which is what makes snapshots and fast VM disk clones possible.

That is persistent storage, and persistent storage has an excellent memory for casual decisions. Read the ZFS docs first if the data matters.

## Upgrades

On a Mac or Linux workstation with an existing Yeet installation, run this once to replace the executable your shell uses. Your host and workspace settings carry over.

```sh
curl -fsSL https://github.com/yeetrun/yeet-os/releases/latest/download/install.sh | sh -s -- --dir "$(dirname "$(command -v yeet)")"
```

From then on, run `yeet upgrade` on your workstation. On a Yeet OS host, run `sudo yeet-os upgrade` to update the host, including its CLI and Catch. To move an existing host to Yeet OS, use the [data disk recovery guide](https://github.com/yeetrun/yeet-os/blob/main/docs/install.md#move-an-existing-yeet-host-to-a-new-ssd).

## Less common but useful

Copy files:

```bash
yeet copy ./local-file <svc>:/path/in/service-data
yeet copy <svc>:/path/in/service-data ./local-file
```

See events:

```bash
yeet events <svc>
```

Stage a payload before applying it:

```bash
yeet stage --help
```

Manage service settings:

```bash
yeet service --help
yeet env --help
yeet snapshots --help
yeet host --help
```

## Requirements

Workstation:

- `yeet`
- Tailscale access to the catch host

Catch host:

- Linux with systemd
- Tailscale
- Docker, if you run container payloads
- x86_64 Linux, `/dev/kvm`, TUN/TAP, and VM filesystem tools, if you run VMs
- ZFS, only if you want ZFS-backed service roots or VM clones

## Documentation

- [Quick Start](https://yeetrun.com/docs/getting-started/quick-start)
- [Host Setup](https://yeetrun.com/docs/getting-started/host-setup)
- [Service Workspace](https://yeetrun.com/docs/getting-started/service-workspace)
- [Payloads](https://yeetrun.com/docs/payloads)
- [Networking](https://yeetrun.com/docs/concepts/networking)
- [VMs](https://yeetrun.com/docs/payloads/vms)
- [ZFS](https://yeetrun.com/docs/concepts/zfs)
- [Workflows](https://yeetrun.com/docs/operations/workflows)
- [Command reference](https://yeetrun.com/docs/cli/yeet-cli)
- [Troubleshooting](https://yeetrun.com/docs/operations/troubleshooting)
- [FAQ](https://yeetrun.com/docs/faq)

## Develop from source

Use mise so the build uses the repo-managed toolchain:

```bash
mise install
```

Build:

```bash
mise exec -- go build ./cmd/yeet
mise exec -- go build ./cmd/catch
```

Test:

```bash
mise exec -- go test ./...
```

Install hooks:

```bash
mise run install-githooks
```

Run the normal quality gate:

```bash
mise run quality
```

## Security

We built Yeet for hosts you control.

It is not a multi-tenant service platform. The default `yeet-svc` account reduces native workload privilege, but native workloads share it; Catch and the host-management helpers remain root-owned. Tailscale app permissions scope access by operation, which helps, but none of this turns a homelab into a public cloud.

Use Yeet to make private infrastructure easier to operate. Do not use it to make an unsafe boundary feel safe because the boundary now has a name.

## License

BSD 3-Clause. See `LICENSE`.
