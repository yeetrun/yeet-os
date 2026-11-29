{ config, lib, pkgs, releaseSources, ... }:
let
  stateDirectory = "yeet-claude-code";
  nixpkgs = toString releaseSources.nixpkgs;
  # Keep a store root per pin so switching back also selects the prior CLI.
  profile = "/var/lib/${stateDirectory}/${builtins.baseNameOf nixpkgs}";
  executable = lib.escapeShellArg "${profile}/bin/claude";
  claude = pkgs.writeShellScriptBin "claude" ''
    if [ -x ${executable} ]; then
      exec ${executable} "$@"
    fi
    printf '%s\n' 'Claude Code is unavailable until its first download completes.' \
      'Check: systemctl status yeet-claude-code.service' >&2
    exit 1
  '';
in {
  environment.systemPackages = [ pkgs.codex claude ];

  # Realise Anthropic's package on each host to keep its binary out of the
  # redistributed image and update closures.
  systemd.services.yeet-claude-code = {
    description = "Install Claude Code from its pinned upstream download";
    wantedBy = [ "multi-user.target" ];
    wants = [ "network-online.target" ];
    after = [ "network-online.target" ];
    serviceConfig = {
      Type = "exec";
      RemainAfterExit = true;
      Restart = "on-failure";
      RestartSec = "1min";
      StateDirectory = stateDirectory;
      StateDirectoryMode = "0755";
    };
    script = ''
      if [ ! -x ${executable} ]; then
        exec ${config.nix.package}/bin/nix-build ${lib.escapeShellArg nixpkgs} -A claude-code \
          --arg config '{ allowUnfreePredicate = pkg: (pkg.pname or "") == "claude-code"; }' \
          --out-link ${lib.escapeShellArg profile}
      fi
    '';
  };
}
