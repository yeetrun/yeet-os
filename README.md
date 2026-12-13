# Yeet OS

Yeet lets you run apps on your own server from your laptop. Give `yeet run` a Compose file, a container image, or a script. Yeet starts it on the server, where it keeps running after you close your laptop.

**Yeet OS** is the supported host operating system. Install it on a dedicated homelab server or in a VM. It comes with NixOS, Yeet, and the tools to run your apps and look after the machine. You can install it over SSH and deploy your first app without writing any Nix.

## Install Yeet OS

Follow the install from a USB stick to a movie playing in Jellyfin. In 3 minutes 58 seconds, you’ll see how to choose the ZFS disks over SSH, deploy Jellyfin with `yeet run`, and stream it over HTTPS on your tailnet.

https://github.com/user-attachments/assets/4c243643-40e7-44d4-a1ee-d51298ffb3b0

[Download the walkthrough (MP4)](https://github.com/yeetrun/yeet-os/releases/download/v0.12.14/yeet-os-v0.12.14-jellyfin-walkthrough.mp4)

### Download the installer

[Download the latest installer ISO (x86-64)](https://github.com/yeetrun/yeet-os/releases/latest/download/yeet-os-installer.iso) · [SHA-256 checksum](https://github.com/yeetrun/yeet-os/releases/latest/download/SHA256SUMS)

Download the ISO and its checksum into the same directory on your laptop.
The server needs internet access during installation to download the locked system packages from the Nix binary cache.

```sh
curl -fL --retry 3 -o yeet-os-installer.iso https://github.com/yeetrun/yeet-os/releases/latest/download/yeet-os-installer.iso
curl -fL --retry 3 -o SHA256SUMS https://github.com/yeetrun/yeet-os/releases/latest/download/SHA256SUMS
```

Verify the download with `sha256sum -c SHA256SUMS` on Linux or `shasum -a 256 -c SHA256SUMS` on macOS. Continue when it prints `yeet-os-installer.iso: OK`.

### Headless installation

You can install a server from your laptop over a wired LAN. Download `headless-usb` from the same release as the ISO. On macOS or Linux, verify the ISO checksum first, then pair it with an SSH public key you already use. Install Python 3, OpenSSH, xorriso, mtools and gptfdisk first. On macOS, `brew install xorriso mtools gptfdisk` supplies the image tools.

```sh
curl -fL --retry 3 -o headless-usb https://github.com/yeetrun/yeet-os/releases/latest/download/headless-usb
python3 headless-usb yeet-os-installer.iso --public-key ~/.ssh/id_ed25519.pub
```

Write **`yeet-usb/yeet-os-usb.img`** to the stick using the instructions below. For a VM with a virtual DVD drive, attach `yeet-usb/yeet-os-headless.iso`. Boot the server from it, then open the installer from your laptop:

```sh
cd yeet-usb
ssh -F ssh_config -t yeet-os.local
```

SSH checks the installer’s host key against the pin saved in this folder. The setup menu lets you pick disks, recover data, and choose who can log in after installation. [USB writing instructions and pairing additional keys](docs/install.md#make-a-headless-installer-usb)

### Make the installer USB

Use a USB stick of at least 4 GB. Writing the image erases the entire stick. For a VM, verify the checksum and attach the ISO as a virtual DVD. You can skip the USB steps.

For a UEFI server, use the USB disk image. It has a FAT32 EFI System Partition that firmware can find in its boot menu. If you paired a key above, use the image in `yeet-usb/`. For a console installation, verify the ISO first and make the USB image from it:

```sh
curl -fL --retry 3 -o headless-usb https://github.com/yeetrun/yeet-os/releases/latest/download/headless-usb
python3 headless-usb yeet-os-installer.iso --usb-image yeet-os-usb.img
```

**Linux**

```sh
lsblk -o NAME,PATH,SIZE,MODEL,TRAN,MOUNTPOINTS
```

Identify the stick by model and size. If you’re unsure, unplug it, run `lsblk` again, then plug it back in and compare. Unmount each mounted partition on the stick (for example, `sudo umount /dev/sdX1`). Replace `/dev/sdX` below with the **whole USB device** you identified.

```sh
sudo dd if=yeet-os-usb.img of=/dev/sdX bs=4M status=progress conv=fsync
sudo sgdisk -e /dev/sdX
```

For a paired image, use `if=yeet-usb/yeet-os-usb.img` from the download directory. The second command moves the backup partition table to the end of the stick.

**macOS**

```sh
diskutil list external physical
```

Find the USB by size and confirm its model with `diskutil info /dev/diskN`. Use its whole-disk identifier in the command below. The helper confirms the disk before writing and ejects it when it finishes. Choose an unused output filename.

```sh
python3 headless-usb yeet-os-installer.iso --usb-image installer-for-stick.img --device /dev/diskN
```

For a paired installation, substitute `yeet-usb/yeet-os-headless.iso` for the input ISO. You can also give the pairing command `--device /dev/diskN` to pair and flash in one step. For a legacy BIOS machine, write the hybrid ISO directly.

### Install on the server

You’ll need a spare disk of at least 10 GiB that you can erase, a wired network connection, and either a paired installer USB or access to the machine’s console. For SSH access after installation, have your GitHub username or an SSH public key handy. Yeet uses Tailscale to connect your laptop to the installed host. For automatic setup, create a Tailscale OAuth client with **Auth Keys write** and permission to assign your machine, Yeet server, and service tags. [Tailscale setup](yeet/website/docs/concepts/tailscale.mdx)

1. **Boot the installer.** Boot from the USB stick you prepared, or attach the ISO to a VM as a virtual DVD. The installer gets an IP address with DHCP. Press **N** at the console if you need to set an address yourself.
2. **Open the installer on your laptop.** For a paired USB, use the SSH command under [Headless installation](#headless-installation). For an ordinary USB, the console shows an SSH command like `ssh -p 2222 -t root@192.168.1.42` and a password for this boot. From the same LAN, run the command shown on **your** screen. Match the SSH fingerprint to the one on the console, then enter the password. The setup menu opens right in your terminal. You can also press **Enter** at the console to use the same menu there.
3. **Choose where your apps will live.** For a new machine, select **Install a fresh host** and pick the OS disk to erase. If you’re replacing the boot disk of an existing Yeet host, choose **Recover an existing host** and follow the [disk recovery instructions](docs/install.md#move-an-existing-yeet-host-to-a-new-ssd). For a single-disk machine, choose **Keep everything on the OS disk**. Choose **Set up blank disks for apps and media (guided)** to put apps on a separate disk and add a mirrored or RAIDZ1 media pool. [Guided disk setup](docs/install.md#install-on-separate-boot-app-and-media-disks)
4. **Set up access and install.** Choose a hostname and network settings, then choose **Import keys from GitHub** and enter your username. Review the fingerprint of each key and choose the ones you use. You can also paste a public key. Set a password for the local console. Choose **Connect the machine, Yeet server and services**, review the suggested names and tags, then paste your OAuth client secret. For a machine named `minilab`, setup suggests `yeet-minilab` for the Yeet server. Review the disks by model, size and serial before you confirm the install.
5. **Boot from disk.** On the final screen, press **Enter** to power off. Once the machine is off, pull the USB stick or eject the ISO from the VM’s virtual CD/DVD drive. Turn it back on.

## Deploy your first app

On a Mac or Linux laptop connected to the same Tailscale network, install the CLI and point it at the host address from the installer. This example uses `yeet-minilab`.

```sh
curl -fsSL https://github.com/yeetrun/yeet-os/releases/latest/download/install.sh | sh
yeet config --host=yeet-minilab
mkdir -p ~/yeet-apps/web && cd ~/yeet-apps/web
yeet run web nginx:alpine
yeet service set web -p 80:80
curl http://web/
```

Yeet enrolls `web` on your tailnet when you deploy it. The second Yeet command publishes nginx’s HTTP port. With MagicDNS enabled and a tailnet grant for port 80, you should see the nginx welcome page. Use `ssh yeet@minilab` if your workstation has access to port 22 on the machine tag.

Use `yeet skill show` for the workload guide and `yeet-os skill show` for the
host administration guide. Run `codex` on a Yeet OS host and sign in to use
the built-in `yeet` and `yeet-os` skills. Both are available to `root` and `yeet`.
On a workstation, install the [Yeet skill](https://github.com/yeetrun/skills)
for automatic discovery by supported agents.

## Already using Yeet?

On a Mac or Linux workstation with an existing Yeet installation, run this once to replace the executable your shell uses. Your host and workspace settings carry over.

```sh
curl -fsSL https://github.com/yeetrun/yeet-os/releases/latest/download/install.sh | sh -s -- --dir "$(dirname "$(command -v yeet)")"
```

From then on, run `yeet upgrade` on your workstation. On a Yeet OS host, run `sudo yeet-os upgrade` to update the host, including its CLI and Catch. To move an existing host to Yeet OS, use the [data disk recovery guide](https://github.com/yeetrun/yeet-os/blob/main/docs/install.md#move-an-existing-yeet-host-to-a-new-ssd).

## What you can do with Yeet OS

- **Run the things you already have.** Deploy Docker Compose stacks, Dockerfiles, container images, Linux binaries, and scripts. Schedule a backup script as a cron job, or run a Linux microVM on a host with KVM support. Each app can be deployed independently of OS updates. [Workload guide](yeet/website/docs/payloads/index.mdx)
- **Manage apps over SSH.** Run `yeet ssh` from your laptop, or use `ssh yeet@yeet-home.local` on your LAN. Once you’re in, `yeet status`, `yeet logs web`, and `yeet restart web` work directly on the host. The `yeet` account has a `~/yeet-services` workspace for local deployments. Its README has examples for images, Compose files, scripts and VMs. Bash completes service names with Tab. Tools like `btop`, `duf`, `lnav`, and `tcpdump` are already installed.
- **Replace a boot disk and keep your apps.** If your Yeet host data and workloads live on ZFS data disks, boot the ISO with the replacement disk attached and choose **Recover an existing host**. Import your pools, then select **Restore Yeet from my data disks** to see what the installer found. For encrypted datasets, you can supply your backed-up key over SSH so the host unlocks them on reboot. [Recovery guide](docs/install.md#move-an-existing-yeet-host-to-a-new-ssd)
- **Customize your machine.** Put host-wide settings such as extra packages or network mounts in `/etc/nixos/local/default.nix`. Use Home Manager for your own shell and tools. Both carry forward when you upgrade. [Host settings](docs/host.md#change-settings-on-one-machine)

## Update the host

From the console or a regular SSH session (such as `ssh yeet@yeet-home.local`), check for a release and install it with these commands.

```sh
yeet-os check
sudo yeet-os upgrade
```

New packages are available in the same shell. The updater restarts affected services and tells you if a change needs a reboot, such as a new kernel. You choose when to reboot. If you need to go back, you can select the previous system at boot. [Upgrade over `yeet ssh`, defer an update, or roll back](docs/host.md#update-an-installed-host)

Existing Linux systems running standalone Catch have a [best-effort upgrade path](yeet/website/docs/getting-started/host-setup.mdx#standalone-linux). Stable releases include matching Catch and dashboard binaries for AMD64 and ARM64. New host installations use Yeet OS.
