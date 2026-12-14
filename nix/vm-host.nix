{ config, lib, pkgs, ... }:
let
  runtime = pkgs.yeet-vm-runtime;
  # The helper and the VMM are a single generation, even during early
  # boot or a switch between network preparation and guest execution.
  launch = pkgs.linkFarm "yeet-vm-launch" [
    { name = "manifest.json"; path = "${runtime}/manifest.json"; }
    { name = "catch"; path = "${pkgs.yeet}/bin/catch"; }
  ];
  roots = "/nix/var/nix/gcroots/yeet-vms";
in {
  config = lib.mkIf (config.services.yeet-host.enable && pkgs.stdenv.hostPlatform.isx86_64) {
    environment.etc."yeet-os/vm-host.json".source = "${runtime}/manifest.json";
    environment.etc."yeet-os/vm-data-dir".text = config.services.yeet-host.dataDir + "
";
    system.preSwitchChecks.yeet-vms = ''
      ${pkgs.yeet}/bin/catch --data-dir=${config.services.yeet-host.dataDir} vm-check-generation ${runtime}/manifest.json
    '';
    systemd.services.yeet-resume-vms = {
      description = "Mount VM datasets and finish interrupted recovery before host services start";
      wantedBy = [ "multi-user.target" ];
      before = [ "catch.service" "yeet-dns.service" ];
      after = [ "local-fs.target" "zfs-mount.service" ];
      unitConfig.RequiresMountsFor = [ config.services.yeet-host.dataDir config.services.yeet-host.servicesRoot ];
      path = [ pkgs.coreutils pkgs.zfs pkgs.systemd pkgs.util-linux ];
      serviceConfig = {
        Type = "oneshot";
        RemainAfterExit = true;
        TimeoutStartSec = "infinity";
        ExecStart = "${pkgs.yeet}/bin/catch --data-dir=${config.services.yeet-host.dataDir} --services-root=${config.services.yeet-host.servicesRoot} vm-resume-restore";
      };
    };
    users.groups.yeet-vm = {};
    users.users.yeet-vm = {
      isSystemUser = true;
      group = "yeet-vm";
      home = "/nonexistent";
      shell = "/usr/sbin/nologin";
    };

    # systemd applies this prefix drop-in to every yeet-vm-<name>.service.
    # A guest may outlive the OS generation that provided its VMM and firmware.
    systemd.tmpfiles.rules = [
      "d ${roots} 0755 root root -"
      "r! ${roots}/* - - - -"
    ];
    systemd.units."yeet-vm-.service" = {
      overrideStrategy = "asDropin";
      text = ''
        [Unit]
        Wants=yeet-resume-vms.service
        After=yeet-resume-vms.service tailscaled.service docker.service
        [Service]
        Type=notify
        X-RestartIfChanged=false
        ExecStartPre=+${pkgs.coreutils}/bin/ln -sfnT ${launch} ${roots}/%n
        ExecStopPost=+${pkgs.coreutils}/bin/rm -f ${roots}/%n
      '';
    };
  };
}
