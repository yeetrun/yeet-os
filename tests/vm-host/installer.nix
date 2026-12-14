{ pkgs, hostModule, yeet }:
let
  test = import ./catch-test.nix yeet;
  # A tiny real UEFI installer. GRUB waits for the browser's Enter key.
  # Linux writes a bootable FAT image to the disposable virtio disk.
  fixture = pkgs.runCommand "graphical-installer" {
    nativeBuildInputs = with pkgs; [ cpio dosfstools mtools libisoburn esbuild gzip gptfdisk ];
  } ''
    mkdir -p $out iso root/{bin,proc,dev,sys}
    cp ${pkgs.pkgsStatic.busybox}/bin/busybox root/bin
    ln -s busybox root/bin/sh
    pack() {
      chmod +x root/init
      (cd root && find . -print0 | sort -z | cpio --null --reproducible -o -H newc) | gzip -1 > "$1"
    }
    cat > root/init <<'EOF'
    #!/bin/sh
    echo booted-from-installed-disk
    /bin/busybox sleep 180
    EOF
    pack installed.cpio.gz
    cat > disk.cfg <<'EOF'
    linux (memdisk)/kernel console=ttyS0 quiet
    initrd (memdisk)/initrd
    boot
    EOF
    ${pkgs.grub2_efi}/bin/grub-mkstandalone -O x86_64-efi -o installed.efi \
      boot/grub/grub.cfg=disk.cfg kernel=${pkgs.linux}/bzImage initrd=installed.cpio.gz
    truncate -s 2G disk
    sgdisk -n 1:2048:+64M -t 1:ef00 disk
    mkfs.vfat -F32 -C esp 65536
    mmd -i esp ::/EFI ::/EFI/BOOT
    mcopy -i esp installed.efi ::/EFI/BOOT/BOOTX64.EFI
    dd if=esp of=disk bs=1M seek=1 conv=notrunc
    dd if=disk of=root/disk.img bs=1M count=65
    dd if=disk of=root/backup.img bs=1M skip=2047
    cat > root/init <<'EOF'
    #!/bin/sh
    set -eu
    export PATH=/bin
    /bin/busybox --install -s /bin
    mount -t devtmpfs devtmpfs /dev
    mount -t proc proc /proc
    mount -t sysfs sysfs /sys
    . /drivers
    until test -b /dev/vda; do sleep 0.1; done
    dd if=/disk.img of=/dev/vda bs=1M conv=fsync
    dd if=/backup.img of=/dev/vda bs=1M seek=2047 conv=fsync
    echo installation-complete
    poweroff -f
    EOF
    cd root
    cpio -id --no-absolute-filenames 'drivers' '*.ko' < ${import ./guest.nix { inherit pkgs; }}/pci.cpio
    cd ..
    pack iso/initrd
    cp ${pkgs.linux}/bzImage iso/vmlinuz
    cat > grub.cfg <<'EOF'
    echo Press Enter to install Linux
    read answer
    search --file --set=root /vmlinuz
    linux /vmlinuz console=ttyS0 quiet
    initrd /initrd
    boot
    EOF
    ${pkgs.grub2_efi}/bin/grub-mkstandalone -O x86_64-efi -o BOOTX64.EFI boot/grub/grub.cfg=grub.cfg
    mkfs.vfat -C iso/efi.img 24576
    mmd -i iso/efi.img ::/EFI ::/EFI/BOOT
    mcopy -i iso/efi.img BOOTX64.EFI ::/EFI/BOOT/
    xorriso -as mkisofs -o "$out/installer.iso" -e efi.img -no-emul-boot iso
    esbuild ${pkgs.novnc.src}/core/rfb.js --bundle --format=esm --outfile=$out/novnc.js
    cp ${./browser.html} $out/index.html
  '';
in pkgs.testers.runNixOSTest {
  name = "yeet-installer-display";
  node.pkgsReadOnly = false;
  nodes.machine = {
    imports = [ hostModule ];
    services.yeet-host = { enable = true; lanBridge = "brtest"; };
    networking.bridges.brtest.interfaces = [];
    users.users.viewer.isNormalUser = true;
    virtualisation.memorySize = 4608;
    virtualisation.diskSize = 16384;
    virtualisation.cores = 4;
    virtualisation.qemu.options = [ "-cpu host" ];
    system.stateVersion = "26.11";
  };
  testScript = ''
    machine.wait_for_unit("multi-user.target")
    machine.succeed("touch /run/yeet-disposable; ip link set brtest up")
    machine.succeed("YEET_TEST_INSTALLER=${fixture} ${test}/bin/catch-test -test.v -test.run '^TestPrivateInstallerDisplay$' >/tmp/test 2>&1 </dev/null &")
    try:
        machine.wait_for_file("/tmp/dashboard-test")
        machine.succeed("read url pin </tmp/dashboard-test; runuser -u viewer -- ${pkgs.chromium}/bin/chromium --headless --disable-gpu --disable-dev-shm-usage --no-first-run --ignore-certificate-errors-spki-list=$pin $url >/tmp/browser 2>&1 </dev/null &")
        machine.wait_until_succeeds("grep -E '^--- (FAIL|PASS)' /tmp/test", timeout=175)
        machine.succeed("grep '^--- PASS' /tmp/test")
        machine.wait_until_succeeds("journalctl -u yeet-vm-desktop | grep booted-from-installed-disk", timeout=60)
    finally:
        print(machine.execute("cat /tmp/test; tail -15 /tmp/browser; journalctl --no-pager -u yeet-vm-desktop -n 40")[1])
  '';
}
