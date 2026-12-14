{ pkgs, hostModule, yeet }:
let
  release = "https://github.com/yeetrun/yeet-vm-images/releases/download/qemu-ubuntu-26.04-amd64-v1";
  artifact = pkgs.linkFarm "managed-ubuntu" (map (item: {
    inherit (item) name;
    path = pkgs.fetchurl { url = "${release}/${item.name}"; inherit (item) sha256; };
  }) [
    { name = "disk.qcow2"; sha256 = "28e6cfe70a195c262710462f8047639f7948b48adcb4a3f1417fe1a53850ab6d"; }
    { name = "disk-manifest.json"; sha256 = "4130304d62325b666c9e1e00c04ecc56ee8edb094cade94d861d5d52cec9a4e0"; }
  ]);
  test = import ./catch-test.nix yeet;
  guest = import ./guest.nix { inherit pkgs; };
  runtime = import ../../nix/vm-runtime.nix { inherit pkgs; };
  # Use the same QEMU closure to boot Linux under KVM inside Ubuntu.
  qemu = pkgs.runCommand "inner-kvm" { nativeBuildInputs = [ pkgs.jq pkgs.cpio ]; } ''
    mkdir -p $out root/{bin,dev,proc,sys}
    jq -r '.qemu.binary' ${runtime}/manifest.json > $out/qemu
    cd root
    cp ${pkgs.pkgsStatic.busybox}/bin/busybox bin/
    ln -s busybox bin/sh
    cat > init <<'EOF'
    #!/bin/sh
    /bin/busybox mount -t proc proc /proc
    echo inner-linux-$(/bin/busybox uname -m)
    /bin/busybox poweroff -f
    EOF
    chmod +x init
    find . -print0 | sort -z | cpio --null --reproducible -o -H newc > $out/initrd
    cp -L ${guest}/bzImage $out/kernel
  '';
  store = pkgs.closureInfo { rootPaths = [ qemu ]; };
in pkgs.testers.runNixOSTest {
 name="yeet-managed-boot";
 node.pkgsReadOnly=false;
 nodes.machine = {
   imports=[hostModule];
   services.yeet-host.enable=true;
   virtualisation.memorySize=5120;
   virtualisation.diskSize=16000;
   virtualisation.cores=4;
   virtualisation.qemu.options=[ "-cpu host" ];
   networking.hostId = "e6b78014";
   boot.supportedFilesystems = [ "zfs" ];
   environment.systemPackages=[ pkgs.openssh pkgs.zfs ];
   system.stateVersion="26.11";
 };
 testScript = ''
    from datetime import timedelta
    machine.wait_for_unit("multi-user.target")
    machine.succeed("install -Dm755 ${yeet}/bin/catch /var/lib/yeet-host/run/catch; touch /run/yeet-disposable; ssh-keygen -q -t ed25519 -N \"\" -f /tmp/guest")
    machine.succeed("truncate -s 16G /pool; zpool create -O compression=lz4 disposable /pool; zfs create -o mountpoint=/srv/guests disposable/guests")
    try:
        print(machine.succeed("YEET_TEST_DISK=${artifact} ${test}/bin/catch-test -test.v -test.run '^TestManagedQEMUBoot$'", timeout=timedelta(minutes=5)))
        machine.succeed("test -b /dev/zvol/disposable/guests/cloud/root && test $(systemctl show -p Type --value yeet-vm-cloud) = notify")
        remote = "ssh -i /tmp/guest -o StrictHostKeyChecking=accept-new -o ConnectTimeout=3 ubuntu@$(cat /tmp/address) "
        machine.wait_until_succeeds(remote + "true", timeout=160)
        machine.succeed(remote + "'sudo cloud-init status --wait && test -c /dev/kvm && test $(lsblk -nbdo SIZE /dev/vda) -eq 6442450944 && test $(lsblk -nbdo SIZE /dev/vda1) -gt 4294967296'")
        before = machine.succeed(remote + "cat /proc/sys/kernel/random/boot_id")
        machine.succeed("tar c -T ${store}/store-paths | " + remote + "'sudo tar -x -C /'", timeout=timedelta(minutes=3))
        inner = "sudo $(cat ${qemu}/qemu) -machine q35,accel=kvm -cpu host -m 256 -nodefaults -serial stdio -display none -no-reboot -kernel ${qemu}/kernel -initrd ${qemu}/initrd -append console=ttyS0"
        assert "inner-linux-x86_64" in machine.succeed(remote + "'" + inner + "'", timeout=timedelta(minutes=1))
        print("Nested Linux booted under KVM")
        with subtest("Custom VM roots survive pool import without global automount"):
            resume = "${yeet}/bin/catch --data-dir=/srv/cloud --services-root=/srv/cloud/services vm-resume-restore"
            machine.succeed("systemctl stop yeet-vm-cloud && zfs unmount disposable/guests/cloud && test ! -e /srv/guests/cloud/data/seed.iso")
            machine.succeed("mkdir -p /srv/guests/cloud && touch /srv/guests/cloud/sentinel")
            machine.fail(resume)
            machine.fail("systemctl start yeet-vm-cloud")
            machine.succeed("systemctl stop yeet-vm-cloud && test ! -e /srv/guests/cloud/run && rm /srv/guests/cloud/sentinel")
            machine.succeed(resume + " && findmnt -rn -S disposable/guests/cloud -M /srv/guests/cloud && systemctl start yeet-vm-cloud")
        machine.wait_until_succeeds(remote + "true", timeout=120)
        assert before != machine.succeed(remote + "cat /proc/sys/kernel/random/boot_id")
        with subtest("A launcher failure fails the start operation"):
            machine.succeed("systemctl stop yeet-vm-cloud && mv /srv/guests/cloud/data/seed.iso /tmp/offline.iso")
            machine.fail("systemctl start yeet-vm-cloud")
            machine.succeed("systemctl stop yeet-vm-cloud")
    finally:
        print(machine.execute("journalctl --no-pager -u yeet-vm-cloud -n 85; ip -br a; systemctl cat yeet-vm-cloud")[1])
 '';
}
