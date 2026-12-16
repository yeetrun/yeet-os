{ pkgs, hostModule, yeet }:
let
  test = import ./catch-test.nix yeet;
  commit = "0fca31f1816ce87e804bd78d55a5ac6a04869fe2";
  raw = "https://raw.githubusercontent.com/yeetrun/yeet-vm-images";
  assets = "https://github.com/yeetrun/yeet-vm-images/releases/download";
  catalogs = {
    "v3/catalog.json" = "d48ecefefbd575a86b2ac7a3f4c0690e6c7aac407d692e6ad8721f0fd53136c4";
    "v2/catalog.json" = "4c6e1df115401e9007aeb64cc4698a9b50f0c11c5bd7ae71250487b5429ef3af";
    "v2/guest-catalog.json" = "e3a4a928945ca545e2e5a1b1f5b2a5e277e93ca473f5a7b194af1a8f91b0e3bb";
    "kernel-catalog.json" = "0b92655722a391a8230eed34eeea709591870744197b177dd719eed56a2c848c";
  };
  images = {
    "guest-ubuntu-26.04-amd64-v5/guest-manifest.json" = "2981c4aa2843ae3e0763413b43ad9ec4f495b7a2e48791efdcf8000865134fb4";
    "guest-ubuntu-26.04-amd64-v5/rootfs.ext4.zst" = "7149cc43103b239759aa06f04b688edbd2a14d8a61cf689e8395f590f7140c5b";
    "guest-nixos-26.11-amd64-v3/guest-manifest.json" = "11c40123dffebe4e702af6ee1710b9e1f9ed61b53fea0666ae518805a59bada3";
    "guest-nixos-26.11-amd64-v3/rootfs.ext4.zst" = "84c60f4e7af0e705a50c6e9ac719ab7b04da2005918a422766f469484c96c429";
    "kernel-linux-7.3.9-yeet-v1/kernel-manifest.json" = "fe8b42cb975a2934194300de6771008b761e67973b8dc575e461e5698e399ab2";
    "kernel-linux-7.3.9-yeet-v1/vmlinux" = "522f01a77b9953d2cc51c63d863f3a2ef8dabf67ea32ff131097e591be771745";
    "kernel-linux-7.3.9-yeet-v1/kernel.config" = "6ba21122127556e07dacd0fc6ce111410304d37d7f5e280f416d1eb519fe6cd4";
    "qemu-ubuntu-26.04-amd64-v1/disk-manifest.json" = "4130304d62325b666c9e1e00c04ecc56ee8edb094cade94d861d5d52cec9a4e0";
    "qemu-ubuntu-26.04-amd64-v1/disk.qcow2" = "28e6cfe70a195c262710462f8047639f7948b48adcb4a3f1417fe1a53850ab6d";
  };
  # The compressed guest filesystem contains Nix store paths belonging to
  # the guest. Its contents are opaque to the host and pinned by digest.
  fetch = url: sha256: (pkgs.fetchurl { inherit url sha256; }).overrideAttrs (_: {
    unsafeDiscardReferences.out = pkgs.lib.hasSuffix "/rootfs.ext4.zst" url;
  });
  files = pkgs.linkFarm "managed-guest-fixtures" (
    (pkgs.lib.mapAttrsToList (name: hash: { inherit name; path = fetch "${raw}/${commit}/${name}" hash; }) catalogs)
    ++ (pkgs.lib.mapAttrsToList (name: hash: { inherit name; path = fetch "${assets}/${name}" hash; }) images)
  );
in pkgs.testers.runNixOSTest {
  name = "yeet-catalog";
  node.pkgsReadOnly = false;
  nodes.machine = {
    imports = [ hostModule ];
    services.yeet-host.enable = true;
    virtualisation.memorySize = 7168;
    virtualisation.diskSize = 36000;
    virtualisation.cores = 4;
    virtualisation.qemu.options = [ "-cpu host" ];
    environment.systemPackages = [ pkgs.openssh pkgs.zstd pkgs.e2fsprogs ];
    system.stateVersion = "26.11";
  };
  testScript = ''
    from datetime import timedelta
    machine.wait_for_unit("multi-user.target")
    machine.succeed("touch /run/yeet-disposable; ssh-keygen -q -t ed25519 -N \"\" -f /tmp/guest")
    try:
        print(machine.succeed("YEET_TEST_CATALOG=${files} ${test}/bin/catch-test -test.v -test.run '^TestPublishedMachineCatalog$'", timeout=timedelta(minutes=10)))
        for guest, user in (("micro","ubuntu"),("snow","nixos"),("full","ubuntu")):
            remote = f"ssh -i /tmp/guest -o StrictHostKeyChecking=accept-new -o ConnectTimeout=3 {user}@$(cat /tmp/{guest}) "
            machine.wait_until_succeeds(remote + "true", timeout=90)
            print(machine.succeed(remote + "uname -r"))
        with subtest("A Firecracker launcher waiting for network setup is not running"):
            machine.succeed("systemctl stop yeet-vm-micro")
            machine.succeed("""
                set -eu
                exec 9<>/srv/catalog/vm-operation.lock
                flock -x 9
                systemctl start --no-block yeet-vm-micro
                for i in $(seq 1 100); do
                    test "$(systemctl show -p MainPID --value yeet-vm-micro)" = 0 || break
                    sleep 0.1
                done
                test "$(systemctl show -p MainPID --value yeet-vm-micro)" -gt 0
                test "$(systemctl show -p ActiveState --value yeet-vm-micro)" = activating
                if systemctl is-active --quiet yeet-vm-micro; then exit 1; fi
                flock -u 9
                systemctl start yeet-vm-micro
                systemctl is-active --quiet yeet-vm-micro
            """)
            machine.wait_until_succeeds("ssh -i /tmp/guest -o StrictHostKeyChecking=yes -o ConnectTimeout=3 ubuntu@$(cat /tmp/micro) true", timeout=90)
        with subtest("The dashboard shuts down both Firecracker guests without SSH"):
            machine.succeed("rm /tmp/guest")
            for guest in ("micro", "snow"):
                machine.succeed(f"ip rule add priority 5 to $(cat /tmp/{guest}) unreachable")
                machine.fail(f"ip route get $(cat /tmp/{guest})")
                print(machine.succeed(f"YEET_TEST_POWER={guest} ${test}/bin/catch-test -test.v -test.run '^TestDashboardGuestPowerOff$'"))
                unit = f"yeet-vm-{guest}"
                machine.succeed(f"test $(systemctl show -p ActiveState --value {unit}) = inactive")
                machine.succeed(f"test $(systemctl show -p Result --value {unit}) = success")
                # NixOS console escapes make journalctl hide the final line as blob data.
                machine.wait_until_succeeds(f"journalctl --all -o cat --no-pager -u {unit} | grep -aEi 'reboot: (Power|System halted)'", timeout=10)
    finally:
        print(machine.execute("journalctl --no-pager -u 'yeet-vm-*' -n 80; ip -br a")[1])
  '';
}
