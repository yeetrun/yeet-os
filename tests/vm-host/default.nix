{ pkgs, hostModule }:
let
  guest = import ./guest.nix { inherit pkgs; };
  container = pkgs.dockerTools.buildLayeredImage {
    name = "vm-host-probe";
    tag = "test";
    contents = [ pkgs.busybox ];
  };
in pkgs.testers.runNixOSTest {
  name = "yeet-vm-host";
  node.pkgsReadOnly = false;
  nodes.plain = {
    imports = [ hostModule ];
    services.yeet-host.enable = true;
    virtualisation.memorySize = 1536;
    virtualisation.qemu.options = [ "-cpu host,-vmx,-svm" ];
    system.stateVersion = "26.11";
  };
  nodes.machine = { pkgs, lib, ... }: {
    imports = [ hostModule ];
    services.yeet-host.enable = true;
    virtualisation.memorySize = 4096;
    virtualisation.cores = 3;
    virtualisation.qemu.options = [ "-cpu host" ];
    virtualisation.writableStore = true;
    specialisation.next.configuration.nixpkgs.overlays = lib.mkAfter [
      (_: prev: {
        yeet-vm-runtime = prev.yeet-vm-runtime.overrideAttrs { name = "yeet-vm-host-next"; };
      })
    ];
    environment.systemPackages = [ pkgs.python3 ];
    system.stateVersion = "26.11";
  };
  testScript = ''
    from datetime import timedelta
    machine.wait_for_unit("multi-user.target")
    machine.succeed("test -c /dev/kvm")
    machine.wait_for_unit("docker.service")
    machine.succeed("docker load -i ${container}")
    for firmware in ("bios", "uefi"):
        with subtest(f"Concurrent microVM and Q35 ({firmware})"):
            print(machine.succeed(
                "systemd-run --quiet --collect --wait --pipe --unit=yeet-vm-probe "
                f"/run/current-system/sw/bin/python3 -u ${./probe.py} ${guest} {firmware}",
                timeout=timedelta(minutes=3),
            ))
            machine.succeed("test ! -L /nix/var/nix/gcroots/yeet-vms/yeet-vm-probe.service")
    machine.succeed("/run/booted-system/bin/switch-to-configuration test")
    machine.shutdown()

    with subtest("Docker works on a Yeet OS host without KVM"):
        plain.wait_for_unit("docker.service")
        plain.succeed("test ! -e /dev/kvm", "docker load -i ${container}")
        assert plain.succeed("docker run --rm --network none vm-host-probe:test /bin/echo alive").strip() == "alive"
  '';
}
