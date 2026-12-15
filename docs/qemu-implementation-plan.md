# First-class QEMU and Firecracker on Yeet OS

Design record · December 13, 2026 · Yeet OS 0.12.31 baseline

This records the original goals and baseline. Use the [host guide](host.md#create-a-full-vm)
for shipped commands and [release guide](release.md#convert-a-db-15-host-with-vms)
for migration. The [v3 guest catalog](https://github.com/yeetrun/yeet-vm-images/blob/5b3a287/v3/catalog.json)
now includes the QEMU Ubuntu disk. The recovery implementation copies from
read-only ZFS clones with a protected pre-restore point and a durable boot
fence. It preserves the live ZVOL identities. QEMU recovery requires a stopped
machine. Online snapshots and identity-changing QEMU clones remain out of scope.

## Outcome

An operator can create an Ubuntu microVM, import a conventional two-disk CI runner, and install a Linux server from an ISO on one Yeet OS host. All three appear as VMs in the CLI and dashboard, survive a host upgrade, and can be recovered on a replacement host. A separate Docker-only Catch host continues to work without any virtualization software.

**Keep one service type, one owner for each machine, and two boot paths.** Yeet OS supplies the virtualization software. Catch owns the machines. The image repository supplies the guest bits. An operator can add, start and change a VM without rebuilding NixOS.

Start with a real migration target. A headless Linux runner that boots through BIOS, uses two virtio disks, a seed CD, bridged networking and nested KVM exercises more of the design than a demo that boots a kernel. Prove that shape on disposable hardware before touching a live runner. Ship UEFI, graphical install and recovery as part of the first general release.

## Decisions and costs

| Decision | Consequence |
| --- | --- |
| Support VM hosting on x86-64 Yeet OS with working KVM and TUN. | A generic Catch install continues to run non-VM workloads. No new distro probes, package installers or bridge wizards. Yeet OS itself can run inside a VM if it has the required devices. |
| Launch QEMU directly under the existing systemd VM lifecycle. Use QMP for control. | No libvirt daemon, domain database, default NAT network or second autostart policy. We own a small, tested set of machine profiles, process isolation and orderly shutdown. Revisit libvirt if broad device management becomes the product. |
| Nix pins both VMMs, the matching Firecracker jailer, firmware and host tools. | Drop per-VM host runtime downloads, trials, promotion policies and rollback commands. Engine updates go through a tested OS generation. Emergency runtime fixes require an OS release. |
| Keep guest releases independent of host releases. | Firecracker keeps direct kernel boot and guest kernel sync. QEMU boots a whole disk and the guest updates its own bootloader and kernel. |
| Use a typed, persisted machine description. | Never execute user-supplied QEMU arguments or import libvirt XML as configuration. Engine is immutable after creation. An engine change creates a different machine. |
| Keep raw files and ZVOLs as storage backends. | QCOW2 is an import format. ZFS owns snapshots. Raw-file hosts have VM lifecycle support without Yeet snapshot support. |
| Accept a planned schema break and offline conversion. | Convert known legacy state once, preserve existing storage and identity, remove compatibility code from normal startup. Maintain an explicit way back through the cutover. |

Defer PCI/GPU and USB passthrough, Secure Boot, virtual TPM, Windows support, live migration, memory snapshots, hotplug, arbitrary network topologies and automated Proxmox/libvirt adoption. Do not advertise an appliance until its boot, networking and recovery have been exercised. Hardware passthrough will need its own device ownership and recovery design.

## Product contract

These are proposed commands. Keep the existing service workspace, `vm://` payload and `yeet vm` command group.

```sh
yeet run dev vm://ubuntu/26.04
yeet run builder vm://ubuntu/26.04 --nested-kvm --vcpus=4 --memory=6g
yeet run server vm://ubuntu/26.04 --engine=qemu --net=svc,lan

yeet vm images import lab/appliance ./appliance.qcow2 --firmware=uefi
yeet run appliance vm://lab/appliance --net=lan
yeet run lab --iso=./installer.iso --disk=48g --net=lan
yeet vm display lab
yeet vm media eject lab

yeet info builder
yeet vm console builder
yeet stop builder
yeet vm set builder --memory=8g
yeet start builder
```

1. A host capability request returns available engines, profiles, guest features, network modes and reasons for unavailable choices. Distinguish unsupported host, missing KVM, missing bridge, incompatible firmware and insufficient capacity. A missing VM capability never delays Docker startup.
2. Resolve an image family to variants supported by the requested features. Existing Ubuntu and NixOS defaults remain Firecracker. An ISO, bootable disk, graphical display or nested KVM selects QEMU. An explicit incompatible engine fails with a proposed correction. Never silently change networks, fall back to software emulation or change engines because a dependency is broken.
3. Show the resolved engine, image revision, firmware, disks, RAM commitment and network before allocation. For opaque imports and installers require a network choice if guest configuration cannot be inferred. `--iso` is optical media. `--net=iso` retains its isolated networking meaning.
4. The CLI and web run editor use the same validated plan. The dashboard operates existing machines. Creation goes through the Codex composer or CLI. Catch rechecks against live host state under lock. Return the committed spec after create or set. Persist portable intent in `yeet.toml`, including engine, profile, image reference, disk roles and network choices. Keep observed addresses, host paths, credentials and generated IDs on the host. If workspace writing fails, offer to re-export the existing machine without recreating it.
5. Expose power state, guest readiness and access separately. A booting installer can be running with a working display, no address and no SSH. Enable SSH, copy and terminal only with a configured access path. Never report missing guest integration as a VMM failure. Existing `yeet status`, logs, start, stop, restart, info, snapshot and removal flows remain shared.

| Capability at general release | Firecracker | QEMU managed Ubuntu | QEMU imported disk or ISO |
| --- | --- | --- | --- |
| Boot and guest setup | Direct kernel, existing metadata and vsock | UEFI, distro kernel, NoCloud seed | BIOS or UEFI, preserve disk, no injection by default |
| Networking | Existing svc, lan, dual and iso | Same after network tests | LAN via guest DHCP, other modes only with verified guest configuration |
| Console | Serial | Serial and optional display | Display and optional serial output |
| Memory | Existing balloon policy | Reserve maximum plus overhead | Reserve maximum plus overhead |
| Disk growth | Current supported root filesystem path | Grow virtual capacity, guest grows partitions | Grow virtual capacity only, warn about guest work |
| Recovery on ZFS | Preserve existing disk points and paused snapshots | Stopped machine, all writable state | Stopped machine, all writable state |

## What the image repository already ships

Checked [yeetrun/yeet-vm-images at ee4d6d8](https://github.com/yeetrun/yeet-vm-images/tree/ee4d6d8ebe32501088a03f8b8f1a39221cc5e93d). Recheck these selectors at implementation time.

- [v2/catalog.json](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/v2/catalog.json) identifies the two families. [v2/guest-catalog.json](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/v2/guest-catalog.json) selects Ubuntu 26.04 amd64 v4 and NixOS 26.11 amd64 v2. [kernel-catalog.json](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/kernel-catalog.json) selects Linux 7.3.8 Yeet v1 on stable. Existing guests keep their selected kernels.
- The [Ubuntu builder](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/scripts/build-ubuntu-26.04.sh) removes distro kernels, bootloaders and cloud-init. Converting its ext4 filesystem to QCOW2 cannot supply a firmware boot path. Keep that lean image for Firecracker.
- [runtime-catalog.json](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/runtime-catalog.json) points both channels at 1.16.1. [Firecracker 1.18.0 Yeet v1](https://github.com/yeetrun/yeet-vm-images/releases/tag/firecracker-v1.18.0-yeet-v1) is published separately. Release presence alone does not prove promotion or compatibility. [Automatic integration on release](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/runtime-integration.json) is disabled. Require explicit KVM results for the proposed OS pin.
- The [Ubuntu](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/.github/workflows/build-ubuntu-26.04.yml) and [NixOS](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/.github/workflows/build-nixos-26.11.yml) builders read guest tools from `yeetrun/yeet`. The [runtime test](https://github.com/yeetrun/yeet-vm-images/blob/ee4d6d8/.github/workflows/test-firecracker-runtime-kvm.yml) already pins `yeetrun/yeet-os` and uses its `yeet/` subtree. Align the builders to a tested OS commit and record the source SHA when next publishing. Check the guest binary build paths before changing checkout roots.

## Implementation sequence

Land the steps as reviewable changes on a development branch. Keep the schema change and all its readers together for release. No partially migrated build should ship through the ordinary OS updater.

| Delivery order | Dependency and scope |
| --- | --- |
| Prototype | Step 1 and a throwaway two-disk boot. Establish a working process boundary before expanding the CLI. |
| Common contract | Step 2, including the offline converter below, an exportable workspace and the v3 image contract fixtures. |
| Engine implementations | Steps 3 and 4 can proceed independently against that contract. Keep the old release available for migration rehearsal. |
| Product integration | Start the image build in step 5 as soon as fixtures exist. Implement each command and UI action in step 6 with its engine operation. Start step 7 when disk layout and identity are stable. |
| Cutover | Gate the release on all seven steps. Rehearse the two maintenance windows independently. |

### 1. Prove the Nix runtime and process boundary

**Owners** · [nix/host.nix](../nix/host.nix), new `nix/vm-host.nix`, [flake.nix](../flake.nix), [nix/appliance.nix](../nix/appliance.nix), [installer/update.py](../installer/update.py)

- [ ] Package the exact Firecracker and jailer pair from an immutable release with fixed hashes. Start with 1.18.0 Yeet v1 pending validation. Pin QEMU system x86, qemu-img, SeaBIOS, OVMF code and matching variable templates, and a seed ISO builder in the Nix closure. Check actual firmware paths, QEMU machine types, VNC support and dependencies against the locked nixpkgs. Measure closure and installation media growth.
- [ ] Generate a versioned root-owned `/etc/yeet-os/vm-host.json` with canonical store paths, digests, versions, compatible machine types and firmware identities. Both Catch and the unit launcher read this one contract. Validate it before use. Preserve the Firecracker trusted-path checks in [vm_jailer.go](../yeet/pkg/catch/vm_jailer.go), including the handling of symlinks and executable basenames. Test the actual packaged pair in the jail.
- [ ] Build a disposable boot test first. Launch a QEMU guest via the intended unprivileged unit, inherited TAP and writable disk, reach QMP, read serial output, power off and boot again. Also start a jailed Firecracker guest on that same machine. Prove both can restart offline.
- [ ] Pin the resolved closure for a running VM with a GC root acquired before launch. Track running versus next-start versions. Reconcile orphaned roots only after proving the unit and its processes are gone. Do not restart healthy guests on Catch restart, rebuild or OS switch. Block an incompatible generation before activation if it drops an in-use machine type or firmware profile. Keep compatible firmware code available for existing variable stores.

**Gate** · With both running, switch generation, restart Catch and exercise GC in the test environment. Verify unchanged guest boot IDs and working consoles. Cold-start each against the new generation and rehearse a compatible rollback. Also boot a host without KVM and deploy a container.

### 2. Introduce one machine model and host planner

**Owners** · [db.go](../yeet/pkg/db/db.go), [migrate.go](../yeet/pkg/db/migrate.go), [catchrpc/types.go](../yeet/pkg/catchrpc/types.go), [vm_provision.go](../yeet/pkg/catch/vm_provision.go), [vm_host.go](../yeet/pkg/catch/vm_host.go)

- [ ] Keep `ServiceTypeVM`. Replace the loose runtime string and single disk with a versioned VM spec and one engine-specific record. Regenerate DB clone/view code. Preserve service roots, storage identity, MACs, allocations, snapshot policy and setup state. Validate every loaded record and error on unknown engines.
- [ ] Separate the reusable request, resolved machine and observed state. The database is authoritative for desired state. Unit files and launch inputs can be regenerated. Observed state can be rebuilt from systemd, the control socket and guest probes.

| Record | Required information |
| --- | --- |
| Shared machine | Stable UUID, engine, architecture, image and digest, CPU, RAM, disk list, NICs, startup policy, access and readiness strategy |
| Disk or medium | Stable ID and role, source digest, backend, capacity, bus and slot, read-only flag, lifecycle ownership and recovery membership |
| Firecracker | Guest base provenance, kernel identity and path, boot metadata driver, vsock CID and balloon settings |
| QEMU | Versioned machine type, firmware family and revision, NVRAM reference, CPU policy, nested flag, controller and PCI layout, boot order, display and seed identity |
| Observed | Unit state, process start identity, running generation, guest readiness, address source, control health, exit reason and pending restart |

- [ ] Add a pure planner that takes the request, host capabilities, image variant and existing state. Return either a resolved plan or field-specific errors. Use a closed engine switch for validation, launch, graceful shutdown and inspection. Keep disk allocation, networking, locking, lifecycle and accounting above it. Avoid a generic plug-in API.
- [ ] Serialize conflicting operations per VM. Reserve host capacity and scarce identities atomically across VMs, including simultaneous starts and boot. QEMU always counts full RAM plus a measured allowance even under balanced or aggressive policies. Exclude QEMU from Firecracker balloon polling. Test concurrent admission and release of failed reservations.
- [ ] Journal resource acquisition and publication. Stage disks and media, network leases, config and unit before exposing a startable service. On failure remove only resources owned by that transaction. After publication retain the machine for diagnosis on boot or readiness failure. Reconcile interrupted work before autostart. Make retries idempotent.
- [ ] Add protocol negotiation to prevent older clients silently discarding QEMU options. Preserve Docker RPCs, workspace reads and mixed-host operation. A VM request on standalone Catch fails before downloading artifacts or probing host tools.

**Gate** · Round-trip both engines through workspace, RPC and DB fixtures. Reject an incompatible request with zero side effects. Exercise failure on each side of the durable commit and concurrent mixed-engine starts.

### 3. Move Firecracker onto the OS contract and remove the old updater

**Owners** · [cmd/catch](../yeet/cmd/catch/catch.go), [catch.go](../yeet/pkg/catch/catch.go), [vm_systemd.go](../yeet/pkg/catch/vm_systemd.go), [vm_runner.go](../yeet/pkg/catch/vm_runner.go), [init.go](../yeet/pkg/yeet/init.go)

- [ ] Keep `yeet-vm-<service>.service`, systemd accounting, log collection and startup links. Reduce the unit invocation to trusted service identity and host configuration. Use a shared preparation step that validates the committed machine, mounts, devices, network and admission before guest execution. Ensure a cold boot works without an RPC back into a still-starting Catch.
- [ ] Preserve the jailer, guest kernel sync, guest agent, serial proxy, readiness, reboot semantics, ballooning, snapshots and isolated-network reconciliation. Replace the descriptor/trial path with a verified launch from the active Nix manifest. Keep the Firecracker runtime account stable and separate from QEMU.
- [ ] Remove the old VM runtime adoption, artifact download, per-VM staging, journal, trial watcher, recovery barrier, prune and upgrade policy paths once the offline conversion passes. Extract reusable locking, crash recovery and guest shutdown logic first. Remove Firecracker-specific cleanup and jailer checks from generic service paths. Replace `yeet vm runtime` mutation commands with OS update guidance. Expose running and next-start versions through `yeet info` and host status.
- [ ] Remove generic VM tool installation and LAN bridge prompts from `yeet init`, Catch install and upgrade. Keep container networking and installation independent. Detect existing VM rows on unmanaged hosts before an incompatible upgrade and stop with export guidance. Never erase them.
- [ ] Move the relevant checks from [the runtime integration harness](../yeet/scripts/test-firecracker-runtime-integration.sh) to OS-generation tests before deleting commands it calls. Leave historical releases and catalogs accessible to older consumers.

**Gate** · Boot migrated and fresh Firecracker machines with outbound catalog access blocked after provisioning. Confirm existing SSH fingerprints, networking, ballooning, snapshots, guest-initiated reboot, host reboot and kernel selection. A QEMU row must never enter Firecracker adoption, polling or jail cleanup.

### 4. Boot a full VM from an imported disk

**Owners** · [vm_storage.go](../yeet/pkg/catch/vm_storage.go), [vm_resize.go](../yeet/pkg/catch/vm_resize.go), [vm_network.go](../yeet/pkg/catch/vm_network.go), [vm_network_reconcile.go](../yeet/pkg/catch/vm_network_reconcile.go), new QEMU launcher and narrow QMP client under `yeet/pkg/catch`

- [ ] Accept raw and standalone QCOW2 with explicit format, source size, expanded-size limits and SHA-256. Stream uploads to bounded staging space. Inspect and convert offline as an isolated unprivileged process with only the input and new output available, no network or host storage tree. Reject external data, backing chains, encryption, unresolved snapshots and unsupported features. Never mount an arbitrary guest disk on the host or run the Firecracker ext4 resize path against a partitioned disk.
- [ ] Materialize each disk into a Yeet-owned ZVOL or sparse raw file. Preserve order, serials, target buses and boot priority. Keep seed and install media immutable and access-controlled. For multi-disk migration accept a reviewed local import description with one entry per disk, firmware, machine, UUID, NIC MAC and seed. Copy all inputs. Do not attach live libvirt files or depend on their paths after import.
- [ ] Implement a versioned Q35 profile, virtio disks and NICs, SATA CD, serial socket, explicit display choice and KVM acceleration. Support BIOS for imports and UEFI for new managed guests. Use immutable OVMF code and a private writable variable store per VM. Pin the concrete machine version on creation. Preserve it across OS upgrades. Reject unsupported virtual hardware before import.
- [ ] Mask nested virtualization by default. For explicit nested KVM require host CPU support, an enabled KVM module and a compatible CPU mode. Validate with an actual inner KVM boot. Keep Firecracker's existing mask. See the [Linux nesting guide](https://docs.kernel.org/virt/kvm/x86/running-nested-guests.html).
- [ ] Reuse the Yeet network planner, MAC/IP allocator, VLANs, LAN bridge selection and cleanup. Pass [opened TAP descriptors](https://www.qemu.org/docs/master/system/invocation.html) to QEMU. Disable automatic networking and helper scripts. LAN comes first. For managed guests render svc routes, DNS and dual-network priority by MAC. Before enabling iso prove its firewall, source validation, DNS and IPv6 restrictions hold through restarts and partial setup. Fail closed on missing isolation.
- [ ] Separate privileged preparation from execution. Launch QEMU in the foreground under a unique unprivileged per-machine identity with no capabilities, a restricted filesystem and device policy, only its own disk descriptors, TAPs, KVM, firmware and private runtime directory. Restrict socket families and apply sandboxing compatible with the packaged build. Prove another VM cannot open those disks, monitors or consoles. Follow [QEMU's isolation guidance](https://www.qemu.org/docs/master/system/security.html).
- [ ] Start [paused](https://www.qemu.org/docs/master/system/managed-startup.html), negotiate QMP capabilities, validate the machine, then continue and wait for running status. Implement request IDs, deadlines, event handling, reconnect and bounded messages. Restrict QMP to a private local socket. Expose typed actions only. See the [QMP reference](https://www.qemu.org/docs/master/interop/qemu-qmp-ref.html).
- [ ] Move shutdown orchestration out of the client's SSH-only path in [svc_cmd.go](../yeet/pkg/yeet/svc_cmd.go). Use QMP powerdown and wait for process exit for QEMU. Preserve a tested graceful path for Firecracker. A timeout returns a clear force option. Define a separate bounded host shutdown policy. Distinguish guest poweroff, reboot, crash, monitor loss and operator stop. Never launch a second process on monitor loss. Bound crash restarts.

**Gate** · Exercise a disposable BIOS runner with two virtio disks, seed, bridge and nested KVM. Verify disk markers after power cycle, guest reboot, graceful stop, forced stop, Catch restart and inner VM boot. Exercise negative cases for an external backing file, another VM's socket, missing bridge and missing KVM.

### 5. Publish managed images for both engines

**Owners** · `yeetrun/yeet-vm-images` schemas, scripts, workflows and catalogs, [vm_image_catalog.go](../yeet/pkg/catch/vm_image_catalog.go), [vm_component_catalog.go](../yeet/pkg/catch/vm_component_catalog.go), [vm_images_local.go](../yeet/pkg/catch/vm_images_local.go)

- [ ] Define the v3 catalog and fixtures in both repos before publishing. Each family has an explicit default engine and variants keyed by architecture and engine. Each variant references an immutable manifest by release ID and digest. Validate URLs, schema, architecture, compressed and expanded sizes, hashes, boot and metadata capabilities. No executable host runtime in v3.
- [ ] Change the two guest build jobs to check out the pinned OS repository under `yeet-src`, run the guest build tasks in `yeet-src/yeet`, and update both output paths for [yeet-init](../yeet/guest/yeet-init) and [yeet-agent](../yeet/guest/yeet-agent). Compare the embedded guest binaries with build outputs before publication. Keep kernel package selection independent.
- [ ] Generate Firecracker variants from existing guest and kernel records without repackaging existing guests. Keep stable and candidate selectors explicit. Use distinct IDs and cache keys for full disks. Keep the v2 and unversioned documents available for rollback. Do not publish a v3 variant until both producer and Catch accept the same fixture.
- [ ] Build the first managed QEMU Ubuntu disk from a verified distro cloud image with partitions, EFI bootloader, kernel, initramfs, virtio drivers, serial console, cloud-init and root growth. Publish a compressed whole disk and checksums. Generate a unique NoCloud seed per instance with hostname, SSH public keys and MAC-matched network configuration. Do not reuse SSH host keys, machine IDs or cloud-init state across creates. Reboots retain instance identity.
- [ ] Treat managed readiness as an explicit probe, such as SSH with verified host identity and completion of guest setup. Define a host-key enrollment path before enabling automated SSH. Leave arbitrary appliances agentless. Add a dedicated NixOS QEMU disk later after its first-boot and rebuild path passes, keeping the existing NixOS Firecracker variant available throughout.
- [ ] Publish a candidate, create through Catch on a pinned Yeet OS generation, validate networking, root growth, update and reboot, then promote by reviewed digest. Verify a catalog update affects new creates only. Keep the Firecracker build and attestation pipeline usable for reviewed Nix pin changes. Retire redundant channel automation only after OS CI replaces its checks.

**Gate** · From one catalog, boot Ubuntu on both engines and NixOS on Firecracker. Verify offline restart, fresh identities and unchanged existing disks after catalog promotion. Reject cross-engine manifest substitution and corrupt downloads.

### 6. Complete CLI, dashboard and installer media

**Owners** · [CLI registry](../yeet/pkg/cli/cli.go), [run drafts](../yeet/pkg/yeet/run_draft.go), [project config](../yeet/pkg/yeet/project_config.go), [service info](../yeet/pkg/catch/service_info.go), [dashboard](../yeet/cmd/yeet-dashboard), [terminal pairing](../yeet/pkg/catch/dashboard_vm_terminal.go)

- [ ] Add the flags, completion, typed workspace fields, draft validation, client and server handlers alongside the corresponding features in steps 2–5. Extend the existing VM image import and local-media transfer commands. Make CLI and browser report identical conflicts. Keep unrelated workspace entries intact.
- [ ] Present one VM list with inline power controls. Use the same Yeet run path for catalog, import and installer sources from the CLI or Codex composer. Show automatic selection and why, with an advanced engine choice. Expose hardware, version drift, storage, networking, power, readiness, logs, recovery and only the actions that work for that machine. Keep serial output separate from QEMU diagnostics.
- [ ] Bind VNC to a private Unix socket. Ship a pinned browser client with its license and bridge binary frames through authenticated Catch WebSockets. Authorize the host, VM and display operation at connect time, bind short-lived single-use tickets to the caller and VM instance, check Origin, cap buffers and expire sessions on stop or access loss. Never expose VNC, QMP or a host TCP port to the LAN. Keep the display path independent of guest SSH and client terminal pairing.
- [ ] Support a blank disk with read-only install media, one-time optical boot, return to disk boot, eject and reattach. Persist boot intent across Catch restarts. A failed installation can resume without recreating the disk. Prevent pruning mounted media. Include keyboard controls for firmware and recovery.

**Gate** · From a remote browser install a Linux ISO over UEFI, eject, reboot to the installed disk, reconnect the display and recover through firmware. Reject a reused, expired or wrong-service ticket. Verify normal SSH and serial access for Firecracker.

### 7. Recover the entire machine

**Owners** · [vm_snapshot.go](../yeet/pkg/catch/vm_snapshot.go), [recovery_points.go](../yeet/pkg/catch/recovery_points.go), [recovery_vm.go](../yeet/pkg/catch/recovery_vm.go), [installer/legacy.py](../installer/legacy.py), [installer/legacy_units.py](../installer/legacy_units.py)

- [ ] Replace the single `VM.Disk` assumption with a recovery set. Store a versioned manifest with machine identity and layout, storage GUIDs, firmware and NVRAM, required media digests, network identity and all writable disks. Keep private seed material in protected storage. Exclude live sockets, PIDs and host executables.
- [ ] On ZFS use one per-machine parent dataset for new machines and child ZVOLs. Snapshot the stopped QEMU machine as a recursive set with one name. Publish a point only after validating every member. Pin required media or include it in the set. Retention, replication, restore and removal operate on the whole set. Keep existing Firecracker disk-only points readable with their original semantics.
- [ ] For running QEMU report that a stop is required. Never silently power off for a scheduled snapshot. Reject incompatible mandatory policies up front. Defer online QEMU points until all block devices can be drained consistently and failures reliably resume the guest.
- [ ] Restore stopped machines into staged volumes, verify every member and machine compatibility, create a pre-restore point, journal the switch and keep the old set until validation succeeds. Recover interrupted switches before starting any unit. Prevent duplicate UUID, MAC and IP use on clones. Preserve restore identity for in-place recovery.
- [ ] Update installer inventory, missing-resource diagnostics, volume enumeration, recovery unit generation and activation ordering. Replace assumptions about Firecracker descriptors and `run/firecracker.json` with engine-aware validation. Make a replacement host boot both machines offline from restored data and the packaged generation.

**Gate** · Restore a two-disk UEFI VM with changed disk contents and a persistent firmware variable. Verify all three revert together. Remove one member and ensure restore refuses before mutation. Rehearse an interrupted restore and encrypted pool recovery on a fresh installation.

## Release and migration

### Offline conversion once

1. Build a one-release offline converter and a read-only preflight for DB v15 to the next free version (currently v16). Decode the old wire format explicitly before any new typed load. Include the old unit directory, wants links, service root overrides, workspace records, runtime descriptors and pending recovery journals. Reject unknown schemas, missing disks, unresolved trials or a mismatched engine. A host without VM rows can follow the ordinary DB upgrade path.
2. Make [the DB reader](../yeet/pkg/db/db.go) reject future versions before loading and saving. The current migration loop only advances lower versions. Old installed binaries cannot inherit this guard retroactively. Fence automatic startup and socket activation during conversion and rollback. Make the OS updater and installer check the compatibility marker before switching. Keep a rescue path independent of Catch.
3. Dry-run against a sanitized copy with multiple service roots, historical guest revisions, current guest bases, different kernels and network modes. Output a per-machine diff and a list of files to preserve. Rehearse conversion, interruption, retry and full restoration in a disposable environment. Never upgrade guest kernels, replace disks or regenerate network identities in this step.
4. In a scheduled window freeze mutations, drain workloads, stop guests cleanly and quiesce all DB writers. Save an independently restorable copy of the DB, configuration, unit files and enablement, guest artifacts, disks, workspace and old OS generation. Stage and verify new records and units. Publish under a durable migration journal with a final commit marker. Withhold autostart until validation succeeds. Start one low-impact guest first and inspect it before bringing up the rest.
5. Verify service discovery, isolation, LAN leases, SSH identity, memory admission, snapshots, autostart, containers and a cold reboot. Preserve the old generation and backups through the rollback window. If validation fails, fence the new services, restore matching DB, units, links, workspace and guest state with the old generation before starting it. A Nix generation rollback alone cannot reverse a data migration. Avoid rolling back unrelated application writes.
6. Migrate the external runner in a separate window after the OS cutover is stable. Drain jobs, capture inactive domain configuration, shut down, disable old autostart and copy the complete disk/media set into Yeet. Start only one owner. Verify networking, disk identity, nested builds, recovery and reboot. Retain the original domain and files offline until accepted. Remove local libvirt configuration only after confirming no remaining consumers. Keep deployment names, private paths and credentials outside the source tree.

### Test and release gates

| Milestone | Evidence required to proceed |
| --- | --- |
| Host prototype | Real x86 KVM, both processes isolated, working network and offline start, closure and GC checks. No changes to the production runner. |
| Firecracker cutover candidate | Sanitized migration and reversal, mixed image versions, no runtime catalog dependency, fresh Ubuntu and NixOS boots, existing snapshot and network regressions green. |
| Headless QEMU candidate | Dual-disk BIOS runner, real inner KVM workload, simultaneous Firecracker guest and container, resource pressure, clean shutdown and host reboot. |
| General release | Firmware install through the dashboard, managed Ubuntu on both engines, storage restore and installer recovery, mixed-host client, negative authorization and isolation cases. |
| Deployment accepted | Separate host and runner cutovers, successful production-like CI job, reboot, restore rehearsal and off-host backup verification. Remove obsolete machinery and retain the versioned migration tool with release artifacts. |

Add focused Go tests at the planner, DB, QMP and recovery boundaries. Run the affected packages via `mise exec -- go test` from `yeet/`. Add a NixOS integration check beside [tests/lan-container.nix](../tests/lan-container.nix) and exercise the actual release closure on a disposable KVM-capable x86 host. Test both an installed ZFS host and file-backed storage. A skipped nested test does not satisfy the runner gate. Keep an independent build and rescue path while changing the machine that executes CI.

Update [the host guide](host.md), [recovery guide](install.md), [release checklist](release.md), [VM manual](../yeet/website/docs/payloads/vms.mdx), CLI help, onboarded workspace examples and agent instructions in the same release. Document breaking changes, supported profiles, data migration, stop requirements for recovery, and the host versus guest update boundary.

The Nix [VM host checks](../tests/vm-host) exercise the runtime, managed boot, published catalog, graphical installer and recovery paths.
