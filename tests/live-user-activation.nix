{ pkgs }:
pkgs.testers.runNixOSTest {
  name = "yeet-live-user-activation";
  node.pkgsReadOnly = false;
  nodes.machine = { pkgs, ... }: {
    system.stateVersion = "26.05";
    users.users.alice = { isNormalUser = true; uid = 1000; };
    specialisation.fixed.configuration.imports = [ ../nix/switch-user-logout.nix ];
    system.userActivationScripts.waitForLogout.text = ''
      if [ -e /run/user/1000/wait-for-logout ]; then
        touch /tmp/activating-alice
        ${pkgs.coreutils}/bin/sleep 60
      fi
    '';
  };

  testScript = ''
    import shlex

    machine.wait_for_unit("multi-user.target")
    user_manager = "systemctl --user --machine=alice@.host"
    fixed = "/run/booted-system/specialisation/fixed"

    def login():
        machine.succeed(
            "systemd-run --quiet --collect --unit=test-login --uid=alice "
            "--property=PAMName=login sleep infinity"
        )
        machine.wait_until_succeeds(f"{user_manager} is-active nixos-activation.service")

    def start_switch(generation):
        machine.succeed("rm -f /tmp/activating-alice /tmp/switch-status")
        script = f"{generation}/bin/switch-to-configuration test >/tmp/switch.log 2>&1; echo $? >/tmp/switch-status"
        machine.succeed(f"systemd-run --quiet --collect --unit=test-switch bash -c {shlex.quote(script)}")

    def result(code):
        machine.wait_for_file("/tmp/switch-status")
        machine.succeed("cat /tmp/switch.log")
        assert machine.succeed("cat /tmp/switch-status").strip() == str(code)
        machine.wait_until_fails("systemctl is-active --quiet test-switch.service")

    def logout_during_switch(generation):
        login()
        machine.succeed("touch /run/user/1000/wait-for-logout")
        start_switch(generation)
        machine.wait_for_file("/tmp/activating-alice")
        # The child lives in the switch unit. Pause it until logind closes the bus.
        pid = machine.succeed("pgrep -u alice -f 'switch-to-configuration'").strip()
        machine.succeed(f"kill -STOP {pid}", "systemctl stop test-login.service")
        machine.wait_until_fails("systemctl is-active --quiet user@1000.service")
        machine.succeed(f"kill -CONT {pid}")

    with subtest("Stock NixOS fails when the user bus closes"):
        logout_during_switch("/run/booted-system")
        result(4)
        machine.succeed("grep -F 'warning: user activation for alice failed' /tmp/switch.log")

    with subtest("The patched helper completes the switch after logout"):
        logout_during_switch(fixed)
        result(0)
        machine.succeed(
            "grep -F 'User alice logged out during activation' /tmp/switch.log",
            f"test \"$(readlink -f /run/current-system)\" = \"$(readlink -f {fixed})\"",
        )

    with subtest("A broken bus for a logged-in user still fails the switch"):
        login()
        machine.succeed(f"{user_manager} stop --no-block dbus.socket")
        machine.wait_until_fails("busctl --address=unix:path=/run/user/1000/bus list")
        machine.succeed("systemctl is-active test-login.service")
        start_switch(fixed)
        result(4)
        machine.succeed("grep -F 'warning: user activation for alice failed' /tmp/switch.log")
  '';
}
