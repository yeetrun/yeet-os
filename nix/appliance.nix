{ config, lib, pkgs, releaseSources, ... }:
let
  agentPkgs = import releaseSources.agentNixpkgs { inherit (pkgs.stdenv.hostPlatform) system; };
  networkBackup = job: builtins.elem (job.connect.type or (job.serve.type or "")) [
    "ssh+stdinserver" "tcp" "tls"
  ];
  version = lib.trim (builtins.readFile ../VERSION);
  hostLogin = pkgs.writeShellScript "yeet-host-login" ''
    if [ "$#" -eq 0 ]; then
      exec ${pkgs.util-linux}/bin/runuser --login yeet
    fi
    # Start with the login profile and pass the command as literal argv.
    exec ${pkgs.util-linux}/bin/runuser --login --shell ${pkgs.bash}/bin/bash \
      --command 'exec "$@"' -- yeet yeet-ssh "$@"
  '';
  installLoginKey = pkgs.writeShellScript "install-login-key" ''
    set -eu
    umask 077
    cd "$HOME"
    mkdir -p .ssh
    tmp=$(mktemp .ssh/.authorized_keys.XXXXXXXX)
    trap 'rm -f "$tmp"' EXIT
    cat > "$tmp"
    mv -T "$1" "$tmp" .ssh/authorized_keys
  '';
  homeConfig = pkgs.writeText "home.nix" ''
    { pkgs, ... }: {
      home.username = builtins.getEnv "USER";
      home.homeDirectory = builtins.getEnv "HOME";
      home.stateVersion = "26.05";

      home.packages = [
        # pkgs.ripgrep
      ];
    }
  '';
in {
  imports = [ ./switch-user-logout.nix ];

  systemd.timers.yeet-os-gc = {
    wantedBy = [ "timers.target" ];
    timerConfig = {
      OnCalendar = "weekly";
      Persistent = true;
      RandomizedDelaySec = "6h";
    };
  };
  systemd.services.yeet-os-gc = {
    description = "Clean up old Yeet OS generations and unused Nix store paths";
    path = [ config.nix.package ];
    serviceConfig = {
      Type = "oneshot";
      ExecStart = "${pkgs.callPackage ./update-tool.nix {}}/bin/yeet-os gc";
      Nice = 19;
      IOSchedulingClass = "idle";
    };
  };

  users.users.yeet = {
    isNormalUser = true;
    description = "Yeet administrator";
    extraGroups = [ "wheel" "docker" ];
  };
  security.sudo.extraRules = [{
    users = [ "yeet" ];
    commands = [{ command = "ALL"; options = [ "NOPASSWD" ]; }];
  }];
  services.openssh.settings.PermitRootLogin = lib.mkDefault "no";
  systemd.services.catch.environment.YEET_HOST_LOGIN = toString hostLogin;
  systemd.services.catch.environment.YEET_DASHBOARD_SOCKET = "/run/yeet-dashboard/http.sock";
  systemd.services.yeet-dashboard = lib.mkIf config.services.yeet-host.enable {
    description = "Yeet host dashboard";
    wantedBy = [ "multi-user.target" ];
    after = [ "catch.service" "yeet-workspace.service" "yeet-agent-skill.service" ];
    wants = [ "catch.service" "yeet-workspace.service" "yeet-agent-skill.service" ];
    environment = {
      HOME = config.users.users.yeet.home;
      PATH = lib.mkForce "/run/wrappers/bin:/run/current-system/sw/bin";
    };
    serviceConfig = {
      User = "yeet";
      WorkingDirectory = "${config.users.users.yeet.home}/yeet-services";
      RuntimeDirectory = "yeet-dashboard";
      RuntimeDirectoryMode = "0700";
      StateDirectory = "yeet-dashboard";
      StateDirectoryMode = "0700";
      UMask = "0077";
      ExecStart = "${pkgs.yeet}/bin/yeet-dashboard";
      Restart = "on-failure";
      RestartSec = 3;
    };
  };
  systemd.sockets.catch.socketConfig = {
    DirectoryMode = "0711";
    SocketUser = "yeet";
  };

  systemd.services.yeet-workspace = {
    description = "Set up the Yeet user's local service workspace";
    wantedBy = [ "multi-user.target" ];
    before = [ "sshd.service" "sshd.socket" "catch.service" ];
    unitConfig.RequiresMountsFor = [ "/home/yeet" ];
    path = [ pkgs.yeet pkgs.coreutils pkgs.diffutils ];
    serviceConfig = {
      Type = "oneshot";
      User = "yeet";
      ExecStart = "${pkgs.bash}/bin/bash ${./workspace/seed.sh} ${./workspace}";
    };
  };

  environment.etc."yeet-os/AGENTS.md" = {
    source = ./agent-skill/AGENTS.md;
    mode = "0444";
  };
  # Codex follows skill directory links, but expects SKILL.md to be a regular file.
  environment.etc."yeet-os/agent-skills/yeet/SKILL.md" = {
    source = ./agent-skill/yeet/SKILL.md;
    mode = "0444";
  };
  environment.etc."yeet-os/agent-skills/yeet-os/SKILL.md" = {
    source = ./agent-skill/yeet-os/SKILL.md;
    mode = "0444";
  };
  systemd.services.yeet-agent-skill = {
    description = "Install Yeet OS agent instructions and skills for root and yeet";
    wantedBy = [ "multi-user.target" ];
    before = [ "sshd.service" "sshd.socket" ];
    unitConfig.RequiresMountsFor = [
      config.users.users.root.home
      config.users.users.yeet.home
    ];
    path = [ pkgs.coreutils pkgs.util-linux ];
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
    };
    script = ''
      seed=${pkgs.bash}/bin/bash
      skills=/etc/yeet-os/agent-skills
      instructions=/etc/yeet-os/AGENTS.md
      template=${./agent-skill/AGENTS.local.md}
      "$seed" ${./agent-skill/seed.sh} ${lib.escapeShellArg config.users.users.root.home} \
        "$skills" "$instructions" "$template"
      runuser -u yeet -- "$seed" ${./agent-skill/seed.sh} ${lib.escapeShellArg config.users.users.yeet.home} \
        "$skills" "$instructions" "$template"

      # Release the store links created by the v0.12.6 package installer.
      legacy=/var/lib/yeet-claude-code
      if [ -d "$legacy" ] && [ ! -L "$legacy" ]; then
        for profile in "$legacy"/*-source; do
          case "$(readlink -- "$profile" 2>/dev/null || true)" in
            /nix/store/*-claude-code-*) unlink -- "$profile" ;;
          esac
        done
        rmdir -- "$legacy" 2>/dev/null || true
      fi
    '';
  };

  # Install the wizard key, or import a legacy key file once before SSH starts.
  # A key removed from the new account must stay revoked across reboots.
  systemd.services.yeet-login-migration = {
    before = [ "sshd.service" "sshd.socket" ];
    requiredBy = [ "sshd.service" ];
    wantedBy = [ "multi-user.target" ];
    unitConfig.ConditionPathExists = "!/var/lib/yeet-os/login-migrated";
    serviceConfig = { Type = "oneshot"; StateDirectory = "yeet-os"; };
    script = ''
      key=/var/lib/yeet-os/installer-key
      if test -s "$key"; then
        ${pkgs.util-linux}/bin/runuser -u yeet -- ${installLoginKey} --force < "$key"
        rm "$key"
      elif test -s /root/.ssh/authorized_keys; then
        ${pkgs.util-linux}/bin/runuser -u yeet -- ${installLoginKey} --update=none < /root/.ssh/authorized_keys
      fi
      touch /var/lib/yeet-os/login-migrated
    '';
  };
  systemd.services.zrepl = lib.mkIf (config.services.zrepl.enable
    && lib.any networkBackup (config.services.zrepl.settings.jobs or [])) {
    wants = [ "network-online.target" ];
    after = [ "network-online.target" ];
  };
  environment.systemPackages = with pkgs; [
    (callPackage ./update-tool.nix {}) home-manager agentPkgs.codex
    # Processes, open files and performance
    htop btop sysstat iotop lsof strace
    # Network troubleshooting
    dnsutils ethtool iftop iperf3 mtr netcat-openbsd tcpdump traceroute
    # Hardware and storage
    duf ioping lm_sensors ncdu nvme-cli parted pciutils smartmontools usbutils zrepl
    # Interactive administration and file transfers
    file gitMinimal jq lnav python3 ripgrep rsync tmux tree unzip vim wget zip
  ];
  system.systemBuilderCommands = ''
    ln -s ${releaseSources.source} "$out/yeet-os-source"
    ln -s ${releaseSources.nixpkgs} "$out/yeet-os-nixpkgs"
    ln -s ${releaseSources.agentNixpkgs} "$out/yeet-os-agent-nixpkgs"
  '';
  environment.etc."yeet-os/version".text = version + "\n";
  system.nixos.label = "yeet-os-${version}";
  nix.nixPath = [ "nixpkgs=${releaseSources.nixpkgs}" "home-manager=${pkgs.home-manager.src}" ];
  # Seed the installer's login account once. Its edited config belongs to the user.
  systemd.tmpfiles.rules = [
    # Update the existing socket and directory during a live upgrade as well.
    "d /run/yeet-admin 0711 root root -"
    "z /run/yeet-admin/rpc.sock 0600 yeet root -"
    "C /etc/nixos/local/default.nix 0644 root root - ${./local-default.nix}"
    "d /home/yeet/.config 0700 yeet users -"
    "d /home/yeet/.config/home-manager 0700 yeet users -"
    "C /home/yeet/.config/home-manager/home.nix 0600 yeet users - ${homeConfig}"
  ];
  environment.etc."skel/.config/home-manager/home.nix" = { source = homeConfig; mode = "0644"; };
  environment.loginShellInit = ''
    for profile in "''${XDG_STATE_HOME:-$HOME/.local/state}/nix/profiles/profile" "$HOME/.nix-profile"; do
      if [ -r "$profile/etc/profile.d/hm-session-vars.sh" ]; then
        . "$profile/etc/profile.d/hm-session-vars.sh"
        break
      fi
    done
    unset profile
  '';
}
