{ pkgs, yeet }:
let test = import ./catch-test.nix yeet; in
pkgs.testers.runNixOSTest {
 name="machine-recovery";
 nodes.machine = {
   networking.hostId = "644bdaba";
   boot.supportedFilesystems = [ "zfs" ];
   virtualisation.memorySize = 3072;
   virtualisation.diskSize = 4096;
   virtualisation.cores = 2;
   environment.systemPackages = [ pkgs.zfs ];
   system.stateVersion = "26.11";
 };
 testScript = ''
   machine.wait_for_unit("multi-user.target")
   machine.succeed("touch /run/yeet-disposable; truncate -s 768M /pool; head -c32 /dev/urandom >/secret; zpool create -O encryption=aes-256-gcm -O keyformat=raw -O keylocation=file:///secret disposable /pool")
   machine.succeed("zfs create -o mountpoint=/srv/guests/demo disposable/demo; zfs create -V16M disposable/demo/root; zfs create -V16M disposable/demo/data0; udevadm settle")
   try:
       print(machine.succeed("YEET_TEST_POOL=disposable ${test}/bin/catch-test -test.v -test.run ^TestMachineZFSRecovery$"))
       machine.succeed("zpool export disposable && zpool import -d / -N disposable && zfs load-key disposable && zfs mount -a && udevadm settle && test -s /srv/guests/demo/data/vars.fd && test -b /dev/zvol/disposable/demo/data0")
   finally:
       print(machine.execute("zfs list -t all; zpool status")[1])
 '';
}
