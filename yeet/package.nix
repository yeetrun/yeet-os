{ lib, buildGo127Module, buildPackages, fetchurl }:
let
  # Remove when the shared NixOS 26.11 pin includes Go 1.27.5.
  go = buildPackages.go_1_27;
  buildYeet = if lib.versionAtLeast go.version "1.27.5" then buildGo127Module
    else buildGo127Module.override {
      go = go.overrideAttrs {
        version = "1.27.5";
        src = fetchurl {
          url = "https://go.dev/dl/go1.27.5.src.tar.gz";
          hash = "sha256-cri6xmlmaxpycG8HA7q/iTbzFhg6/UzcR5rbKlmzR3k=";
        };
      };
    };
in
buildYeet (finalAttrs: {
  pname = "yeet";
  version = lib.trim (builtins.readFile ./VERSION);
  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [ ./cmd ./pkg ./tools/connect-client ./go.mod ./go.sum ./README.md ./website/docs ];
  };
  vendorHash = "sha256-pScVvKrHVijj3hbx6SxgdaBrRv4snMyVWsW1UNlNVx8=";
  subPackages = [ "cmd/catch" "cmd/yeet" "cmd/yeet-enroll" "cmd/yeet-dashboard" ];
  # Ship a matching workstation helper with the dashboard. The Mac builds the
  # small AppKit launcher locally and uses the operator's installed Yeet CLI.
  postConfigure = ''
    kit="$TMPDIR/yeet-connect-macos"
    mkdir -p "$kit/bin"
    cp tools/connect-client/macos/{install,Info.plist,main.swift} "$kit"
    for platform in arm64:arm64 amd64:x86_64; do
      CGO_ENABLED=0 GOOS=darwin GOARCH="''${platform%:*}" go build -mod=vendor -trimpath -ldflags="-s -w" \
        -o "$kit/bin/connect-client-''${platform#*:}" ./tools/connect-client
    done
    tar --sort=name --mtime=@1 --owner=0 --group=0 -czf cmd/yeet-dashboard/web/yeet-connect-macos.tar.gz -C "$TMPDIR" yeet-connect-macos
  '';
  postInstall = ''
    install -Dm644 cmd/yeet/yeet.bash "$out/share/bash-completion/completions/yeet"
  '';
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s" "-w"
    "-X github.com/yeetrun/yeet/pkg/buildinfo.BuildVersion=v${finalAttrs.version}"
    "-X github.com/yeetrun/yeet/pkg/svc.NixSandboxLauncher=/run/current-system/sw/bin/bwrap"
    "-X github.com/yeetrun/yeet/pkg/svc.SystemdUnitDirectory=/var/lib/yeet-systemd/etc/systemd/system"
    "-X github.com/yeetrun/yeet/pkg/catch.packagedRunner=/var/lib/yeet-host/run/catch"
    "-X github.com/yeetrun/yeet/pkg/catch.bubblewrapPath=/run/current-system/sw/bin/bwrap"
  ];
})
