# Yeet

Use Yeet to deploy, inspect, and operate services on your own servers. Run
`yeet` from a workstation or on a Yeet OS host. Catch manages the workloads on
the host. Use `yeet-os` on the host for operating system updates and generations.

## Choose the target before acting

- Identify the service, Catch host, and working directory from the request and
  the files you are working with. A Catch address can differ from the machine's
  DNS name, SSH address, and the VM guest's address.
- Run `yeet config` to see client configuration. Check the applicable
  `yeet.toml` and service workspace before using commands that read or write
  project settings. On Yeet OS the `yeet` account has a `~/yeet-services`
  workspace for local deployments.
- Use an explicit target when there is more than one possible host. Put
  `--host=<catch-host>` before the command, or use `<svc>@<catch-host>` where a
  service argument supports it. Use a command flag for one-off targeting and
  `yeet config --host=<catch-host>` when the user wants to save a default.
- Use `yeet list-hosts` to discover tagged hosts from a workstation with a local
  Tailscale client. It is a discovery aid. Use `yeet --host=<catch-host> info`
  to inspect a specific Catch endpoint.
- If the request still matches multiple services or hosts after inspection,
  ask which target to change. Never infer the target from an unrelated shell
  session or from a similar name.

In examples below, replace `home-lab` and `web` with the confirmed host and
service. Run the examples that match the user's task.

## Inspect and diagnose

```sh
yeet --host=home-lab status web --format=json
yeet --host=home-lab info web --format=json
yeet --host=home-lab logs web
```

- Start with status, then use info for the installed settings, workload kind,
  and storage or network details. Use a command's documented JSON output when
  consuming fields programmatically. Report partial or failed host responses.
- Read logs before restarting a failed service. Use `logs -f` only for a live
  observation and stop the stream when you have the evidence you need.
- For a connection failure, check the selected Catch address, Tailscale
  connectivity, and the returned error. A missing Yeet permission calls for
  the appropriate access grant. Keep existing credentials and permissions out
  of output. Ask before changing the grant.
- For a running service that users cannot reach, check the service's network
  mode, its published ports, and the endpoint from the network where clients
  run. Verify service health separately from process state.
- Inspect results before retrying after a timeout. A command may have succeeded
  even if the client missed the response.

## Deploy and update

Work from the intended service workspace. Read the manifest, build context,
existing `yeet.toml`, and relevant environment file names before deploying.
Keep secret values out of chat, logs, and commands that persist in shell
history. Use the configuration paths and payload already present in the project.

| Payload | Example |
| --- | --- |
| Compose | `yeet --host=home-lab run web ./compose.yml` |
| Container image | `yeet --host=home-lab run web nginx:alpine` |
| Dockerfile | `yeet --host=home-lab run web ./Dockerfile` |
| Native binary or script | `yeet --host=home-lab run worker ./bin/worker -- --jobs=2` |
| Scheduled native job | `yeet --host=home-lab run report ./report --cron="0 9 * * *"` |
| Full VM with nested KVM | `yeet --host=home-lab run worker vm://ubuntu/26.04 --nested-kvm --memory=4g` |
| VM image | `yeet --host=home-lab run guest vm://ubuntu/26.04` |

- Pick the payload type that matches the project. Use an existing Compose
  project as Compose so its services, networks, and volume declarations travel
  together. Keep application arguments after `--`.
- Preserve the existing service's host, payload type, env, data mounts,
  published ports, native sandbox, and network settings unless a change is
  requested. New native services use the sandbox by default. Grant only the
  specific path access the workload needs and prefer read-only access when
  it suffices.
- LAN IPv6 defaults to off. Use `--ipv6=on` only with a LAN attachment when requested.
- Choose network exposure deliberately. Verify the mode and access needed
  before publishing ports, using the host network, or adding a Tailscale
  identity. Use `yeet vm set` for VM settings. Use `yeet service set` for
  supported settings on an existing non-VM service.
- VMs need x86-64 Yeet OS. Use Firecracker for managed Linux by default.
  Choose QEMU for a whole disk, display, installation media or nested KVM.
  Stop QEMU before a snapshot, restore or media change. Keep existing
  owners offline when importing a machine identity. Host VMM updates ship
  with the OS. Create VMs with the CLI. Dashboard shutdown and
  display require manage and SSH grants. A current Firecracker guest agent
  handles shutdown over vsock without a guest SSH key. CLI media changes
  require manage.
- Reuse the workspace's saved deployment to redeploy a service when it
  contains the payload and settings you intend to apply. For Compose image
  maintenance, `yeet docker outdated` checks images, `yeet docker pull` fetches
  images, and `yeet docker update` applies an update. Scope these commands to
  the service unless the user asks for a wider change.
- Use `yeet service sync web` when the goal is to import installed settings
  into the local workspace. Review the resulting `yeet.toml` diff before
  committing it.
- Check the service status and recent logs after a deploy. Verify the
  actual endpoint, job schedule, or guest boot as the task requires. Tell the
  user what you verified and which host you changed.

## Recover or remove

- Use `yeet service generations web` to inspect deploy history before choosing
  a `yeet service rollback`. Check `yeet service rollback --help` for the
  installed CLI's syntax.
- Use `yeet snapshots list web` and `yeet snapshots inspect --help` to identify
  a storage recovery point on a ZFS-backed service. Prefer inspecting a clone
  where appropriate. A live restore replaces storage state and can require
  stopping the service. Confirm the exact snapshot and service before a restore.
- `yeet rm` stops and removes a service. `--clean-config`, `--clean-data`,
  and `--clean` have additional effects. Verify the intended treatment of data
  and local config before adding cleanup flags. Keep interactive confirmation
  unless the user explicitly authorizes the operation and its scope is known.

## Install, connect, or update Yeet itself

- For a new host, use the Yeet OS installer. For a replacement boot disk,
  follow the documented recovery workflow and identify the OS disk and
  existing data storage before confirming any disk operation.
- For workstation setup, install the released CLI and use the Catch address
  shown by host enrollment. Use `yeet upgrade check` to inspect versions and
  `yeet upgrade` to update the workstation CLI.
- On a Yeet OS host, use `yeet-os status` to check the running and next-boot
  generations. Use `sudo yeet-os upgrade` to stage an OS release. Plan for a
  reboot when activating it, then verify the running generation and workloads.
- Use `yeet ssh` for a host shell and `yeet ssh <svc>` for a service or VM
  shell. Confirm where the shell runs before executing host-level commands.
  On Yeet OS the host shell opens as the `yeet` administrator.

## Find exact syntax

Use `yeet --help` to discover commands and `yeet <command> --help` or
`yeet <group> <command> --help` for installed syntax. Check the connected
host when a behavior depends on the Catch version or that host's capabilities.

- [Yeet OS installation and recovery](https://github.com/yeetrun/yeet-os/blob/main/docs/install.md)
- [Yeet OS host administration](https://github.com/yeetrun/yeet-os/blob/main/docs/host.md)
- [Yeet command reference](https://yeetrun.com/docs/cli/yeet-cli)
- [Tailscale access grants](https://yeetrun.com/docs/security/tailscale-access-grants)
