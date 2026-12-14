{ lib, pkgs, modulesPath, releaseSources, machine ? null, ... }:
let
  setup = pkgs.callPackage ./setup-tool.nix {
    osSource = releaseSources.source;
    nixpkgsSource = releaseSources.nixpkgs;
    extraInputs = with pkgs; [
      parted dosfstools e2fsprogs gptfdisk nixos-install-tools nix grub2
      shadow openssl iproute2 tailscale
    ];
  };
in {
  system.build.yeetSetup = setup;
  imports = [
    ./live-access.nix
    ./switch-user-logout.nix
    (modulesPath + "/installer/cd-dvd/installation-cd-minimal.nix")
  ];
  # The ISO's writable store normally stops at half of RAM. Compressed swap
  # lets small machines fetch the install closure before partitioning.
  zramSwap.enable = true;
  system.activationScripts.yeetLiveStore.text = ''
    if [ "$(${pkgs.util-linux}/bin/findmnt -n -o FSTYPE -M /nix/.rw-store)" = tmpfs ]; then
      ${pkgs.util-linux}/bin/mount -o remount,size=90% /nix/.rw-store
    fi
  '';
  system.nixos.distroName = "Yeet OS";
  system.nixos.label = lib.removeSuffix "\n" (builtins.readFile ../VERSION);
  image.baseName = lib.mkForce "yeet-os-installer";
  isoImage.volumeID = "YEET_INSTALL";
  isoImage.squashfsCompression = "zstd -Xcompression-level 3";
  # Seed custom builds so installation never has to compile QEMU.
  isoImage.storeContents = [
    releaseSources.agentNixpkgs pkgs.switch-to-configuration-ng pkgs.yeet-vm-runtime
  ];
  nix.settings.experimental-features = [ "nix-command" "flakes" ];
  boot.kernelParams = [ "console=ttyS0,115200" "console=tty0" ];
  networking.hostName = lib.mkIf (machine == null) (lib.mkForce "yeet-os");
  services.avahi = lib.mkIf (machine == null) {
    enable = true;
    openFirewall = true;
    settings.wide-area.enable-wide-area = false;
    settings.publish = { disable-publishing = false; publish-addresses = true; };
  };
  isoImage.contents = lib.optional (machine == null) {
    source = pkgs.writeText "yeet-headless-format" "1\n";
    target = "/yeet-headless-format";
  };
  services.openssh = { enable = true; } // lib.optionalAttrs (machine == null) {
    ports = [ 2222 ];
    openFirewall = true;
    startWhenNeeded = false;
    hostKeys = [ { type = "ed25519"; path = "/etc/ssh/ssh_host_ed25519_key"; } ];
    generateHostKeys = false;
    authorizedKeysFiles = lib.mkForce [ "/run/yeet-installer-login/authorized_keys" ];
    extraConfig = "Include /run/yeet-installer-login/*.conf";
    settings = {
      AllowUsers = [ "root" ];
      PermitRootLogin = "yes";
      PasswordAuthentication = true;
      KbdInteractiveAuthentication = false;
      PermitEmptyPasswords = false;
      DisableForwarding = true;
      ForceCommand = "${setup}/bin/yeet-setup";
    };
  };
  systemd.services.sshd = lib.mkIf (machine == null) {
    requires = [ "yeet-installer-login.service" ];
    after = [ "yeet-installer-login.service" ];
    unitConfig = {
      ConditionPathExists = "!/dev/disk/by-label/YEETSEED";
      ConditionKernelCommandLine = "!yeet.install=auto";
    };
  };
  systemd.services.yeet-installer-login = lib.mkIf (machine == null) {
    after = [ "systemd-udev-settle.service" ];
    wants = [ "systemd-udev-settle.service" ];
    serviceConfig = {
      Type = "oneshot";
      RemainAfterExit = true;
      RuntimeDirectory = "yeet-installer-login";
      RuntimeDirectoryMode = "0700";
      UMask = "0077";
    };
    script = ''
      set -eu
      directory=/run/yeet-installer-login
      media=/iso/yeet-headless
      hostkey=/etc/ssh/ssh_host_ed25519_key
      mkdir -p /etc/ssh
      if test -e "$media"; then
        install -m 0600 "$media/host_key" "$hostkey"
        ${pkgs.openssh}/bin/ssh-keygen -y -P "" -f "$hostkey" > "$hostkey.pub"
        grep -q '^ssh-ed25519 ' "$hostkey.pub"
        install -m 0600 "$media/authorized_keys" "$directory/authorized_keys"
        ${pkgs.openssh}/bin/ssh-keygen -lf "$directory/authorized_keys" >/dev/null
        echo 'AuthenticationMethods publickey' > "$directory/auth.conf"
      else
        if ! test -s "$hostkey"; then
          ${pkgs.openssh}/bin/ssh-keygen -q -t ed25519 -N "" -f "$hostkey"
        fi
        password=$(${pkgs.openssl}/bin/openssl rand -hex 10)
        printf 'root:%s\n' "$password" | ${pkgs.shadow}/bin/chpasswd
        printf '%s\n' "$password" > "$directory/password.tmp"
        mv "$directory/password.tmp" "$directory/password"
        echo 'AuthenticationMethods password' > "$directory/auth.conf"
      fi
    '';
  };
  services.qemuGuest.enable = true;
  environment.systemPackages = [ setup ];
  systemd.services.yeet-autoinstall = {
    description = "Install Yeet OS from an explicitly enabled seed";
    wantedBy = [ "multi-user.target" ];
    after = [ "systemd-udev-settle.service" "network-online.target" ];
    wants = [ "systemd-udev-settle.service" "network-online.target" ];
    serviceConfig.Type = "oneshot";
    script = ''
      if test -e /dev/disk/by-label/YEETSEED || grep -qw 'yeet.install=auto' /proc/cmdline; then
        exec ${setup}/bin/yeet-setup --auto
      fi
    '';
  };
  services.getty.helpLine = lib.mkForce "Yeet OS live installer";
  services.getty.autologinUser = lib.mkForce "root";
  programs.bash.interactiveShellInit = lib.mkAfter ''
    if [[ $(id -u) = 0 && -t 0 && -z ''${YEET_INSTALL_SHELL:-} ]]; then
      export YEET_INSTALL_SHELL=1
      if test -e /dev/disk/by-label/YEETSEED || grep -qw 'yeet.install=auto' /proc/cmdline; then
        echo "Unattended install progress: journalctl -fu yeet-autoinstall"
      else
        ${setup}/bin/yeet-setup ${lib.optionalString (machine == null) "--show-login"}
      fi
    fi
  '';
}
