{
  description = "Yeet OS and the Yeet CLI";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";
  inputs.agentNixpkgs = {
    url = "github:NixOS/nixpkgs/nixos-unstable";
    flake = false;
  };
  outputs = { self, nixpkgs, agentNixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      each = nixpkgs.lib.genAttrs systems;
      yeetOverlay = final: prev: (import ./yeet/overlay.nix final prev) // {
        yeet-vm-runtime = import ./nix/vm-runtime.nix { pkgs = final; };
      };
      packagesModule.nixpkgs.overlays = [ yeetOverlay ];
      osSource = nixpkgs.lib.fileset.toSource {
        root = ./.;
        fileset = nixpkgs.lib.fileset.unions [
          ./VERSION ./yeet/VERSION ./flake.nix ./flake.lock ./.tack/pins.toml ./.tack/pins.lock.json
          ./nix ./installer ./tools/convert-vm-host ./tests/lan-container.nix ./tests/live-user-activation.nix ./tests/vm-host ./yeet/cmd ./yeet/pkg
          ./yeet/flake.nix ./yeet/flake.lock ./yeet/overlay.nix ./yeet/package.nix
          ./yeet/tools/connect-client ./yeet/go.mod ./yeet/go.sum ./yeet/README.md ./yeet/website/docs
        ];
      };
      appliance = {
        imports = [ ./nix/appliance.nix ];
        _module.args.releaseSources = self.lib.updateSources;
      };
      host = system: nixpkgs.lib.nixosSystem {
        inherit system;
        modules = [ self.nixosModules.default ./nix/image.nix appliance ];
      };
      installed = machine: firmware: nixpkgs.lib.nixosSystem {
        system = "x86_64-linux";
        specialArgs = { inherit firmware machine; };
        modules = [ self.nixosModules.default ./nix/installed.nix appliance ] ++ nixpkgs.lib.optional (machine != null) ./nix/machine.nix;
      };
      installer = machine: nixpkgs.lib.nixosSystem {
        system = "x86_64-linux";
        specialArgs = {
          inherit machine;
          releaseSources = self.lib.updateSources;
        };
        modules = [ packagesModule ./nix/installer.nix ] ++ nixpkgs.lib.optional (machine != null) ./nix/machine.nix;
      };
    in {
      lib = {
        inherit installed;
        updateSources = {
          source = toString osSource;
          nixpkgs = nixpkgs.outPath;
          agentNixpkgs = agentNixpkgs.outPath;
        };
        updateRuntime = each (system:
          let pkgs = (host system).pkgs;
          in pkgs.linkFarm "yeet-os-update-runtime" ([
            { name = "yeet"; path = pkgs.yeet; }
            { name = "switch-to-configuration"; path = pkgs.switch-to-configuration-ng; }
          ] ++ pkgs.lib.optional pkgs.stdenv.hostPlatform.isx86_64 {
            name = "vm-host"; path = pkgs.yeet-vm-runtime;
          }));
        installedSite = { machine, firmware, layout, host }:
          (installed machine firmware).extendModules {
            specialArgs = { inherit layout host; };
            modules = [ ./nix/discovery.nix ] ++ nixpkgs.lib.optional (layout != null) ./nix/layout.nix;
          };
        installerISO = machine: (installer machine).config.system.build.isoImage;
      };
      apps = nixpkgs.lib.genAttrs (systems ++ [ "aarch64-darwin" "x86_64-darwin" ]) (system: let
        pkgs = nixpkgs.legacyPackages.${system};
        prepare = pkgs.writeShellScriptBin "yeet-os-prepare" ''
          export PATH=${nixpkgs.lib.makeBinPath [ pkgs.xorriso pkgs.openssh ]}:$PATH
          exec ${pkgs.python3}/bin/python3 -B ${./installer}/prepare.py --source "path:${self.outPath}" "$@"
        '';
      in { prepare = { type = "app"; program = "${prepare}/bin/yeet-os-prepare"; }; });
      checks.x86_64-linux.catch-editor =
        let
          inherit (host "x86_64-linux") config pkgs;
          test = import ./tests/vm-host/catch-test.nix pkgs.yeet;
        in pkgs.runCommand "yeet-catch-editor" {
          YEET_TEST_CATCH_PATH = config.systemd.services.catch.environment.PATH;
        } ''
          ${test}/bin/catch-test -test.run '^TestYeetOSEditors$' -test.v
          touch "$out"
        '';
      checks.x86_64-linux.lan-container = import ./tests/lan-container.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };
      checks.x86_64-linux.vm-host = import ./tests/vm-host {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        hostModule = self.nixosModules.default;
      };
      checks.x86_64-linux.vm-installer = import ./tests/vm-host/installer.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        hostModule = self.nixosModules.default;
        yeet = self.packages.x86_64-linux.yeet;
      };
      checks.x86_64-linux.vm-catalog = import ./tests/vm-host/catalog.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        hostModule = self.nixosModules.default;
        yeet = self.packages.x86_64-linux.yeet;
      };
      checks.x86_64-linux.vm-recovery = import ./tests/vm-host/recovery.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        yeet = self.packages.x86_64-linux.yeet;
      };
      checks.x86_64-linux.vm-managed = import ./tests/vm-host/managed.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
        hostModule = self.nixosModules.default;
        yeet = self.packages.x86_64-linux.yeet;
      };
      checks.x86_64-linux.live-user-activation = import ./tests/live-user-activation.nix {
        pkgs = nixpkgs.legacyPackages.x86_64-linux;
      };
      checks.x86_64-linux.encrypted-layout = (self.lib.installedSite {
        machine = null;
        firmware = "uefi";
        host = { hostname = "storage-test"; interfaces = []; };
        layout = {
          hostId = "1234abcd";
          encryptionRoots = [ "tank/yeet" ];
          data = { path = "/srv/data"; dataset = "tank/yeet/data"; };
          services = { path = "/srv/services"; dataset = "tank/yeet/services"; };
        };
      }).config.system.build.toplevel;
      nixosModules.default.imports = [ packagesModule ./nix/host.nix ];
      nixosConfigurations = each host // { yeet-uefi = installed null "uefi"; yeet-bios = installed null "bios"; };
      packages = each (system: {
        yeet = (nixpkgs.legacyPackages.${system}.extend yeetOverlay).yeet;
        yeet-nix = self.packages.${system}.yeet;
        yeet-os = nixpkgs.legacyPackages.${system}.callPackage ./nix/update-tool.nix {};
        default = self.packages.${system}.yeet;
        image = (host system).config.system.build.image;
      } // nixpkgs.lib.optionalAttrs (system == "x86_64-linux") {
        installer = (installer null).config.system.build.isoImage;
      });
    };
}
