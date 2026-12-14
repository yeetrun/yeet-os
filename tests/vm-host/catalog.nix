{ pkgs, hostModule, yeet }:
let
  test = import ./catch-test.nix yeet;
  commit = "5b3a287e7e8a21c9161040b7ff31fd1aae9f06ef";
  raw = "https://raw.githubusercontent.com/yeetrun/yeet-vm-images";
  assets = "https://github.com/yeetrun/yeet-vm-images/releases/download";
  catalogs = {
    "v3/catalog.json" = "3ed1f33237cd57aa5b9729376589702d56d016d09e0811f4a3abca2940e62753";
    "v2/catalog.json" = "4c6e1df115401e9007aeb64cc4698a9b50f0c11c5bd7ae71250487b5429ef3af";
    "v2/guest-catalog.json" = "70d4b1075c414a62561950b61fb6d2b3beac077d37b0572d8a876b053cf00b23";
    "kernel-catalog.json" = "bc3e349a9a6585d7ac7b7bbda75761d3f8cbc63b465add4e334ca04505ced556";
  };
  images = {
    "guest-ubuntu-26.04-amd64-v4/guest-manifest.json" = "0dc138c40b89d89b7f3403c105e6c8f8a542d3bbdaac556b40681ee65a329fe4";
    "guest-ubuntu-26.04-amd64-v4/rootfs.ext4.zst" = "bffeb998f7300ba5ca9004592589c39fd4fb5ac6791c1bab47602b63b71bb23f";
    "guest-nixos-26.11-amd64-v2/guest-manifest.json" = "edf5a8407a835219f0abf58549e58db342ea42fe86d1a215af675bfa316cf971";
    "guest-nixos-26.11-amd64-v2/rootfs.ext4.zst" = "f3303f2f155d687c76014eee93bce83889c8f81ab50730b1d352e527cfdbbe0e";
    "kernel-linux-7.3.8-yeet-v1/kernel-manifest.json" = "2f32984ff0f5b5f822010dce11741cb91390398127016b4b5394581123904434";
    "kernel-linux-7.3.8-yeet-v1/vmlinux" = "902cd5af1c3b28fa9d475bb6d62e746a3235c53f8ceaa50557d87f08ff20c621";
    "kernel-linux-7.3.8-yeet-v1/kernel.config" = "860a7df516597e62f159d8281787891696d30b64f12ba18d073adc7e67796a70";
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
    finally:
        print(machine.execute("journalctl --no-pager -u 'yeet-vm-*' -n 80; ip -br a")[1])
  '';
}
