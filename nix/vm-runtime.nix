{ pkgs }:
let
  # Keep both binaries from the same immutable, tested release. The jailer
  # derives the jail directory from the executable's basename.
  release = "firecracker-v1.18.0-yeet-v1";
  asset = name: sha256: pkgs.fetchurl {
    url = "https://github.com/yeetrun/yeet-vm-images/releases/download/${release}/${name}";
    inherit sha256;
  };
  firecracker = pkgs.runCommand release {} ''
    install -Dm755 ${asset "firecracker" "b33f46cd6d88834cf6a4f8d184f08f219809c636236bffd286d233a60602a2ba"} $out/bin/firecracker
    install -Dm755 ${asset "jailer" "ddadbaa15b5c942271a83b7040ca7259c8ccf92a9e08d44cce0b86fa407ba460"} $out/bin/jailer
  '';
  # No desktop stack on the host. Keep VNC for the browser console.
  qemu = (pkgs.qemu.override {
    hostCpuOnly = true;
    minimal = true;
    enableBlobs = true;
    vncSupport = true;
    seccompSupport = true;
  }).overrideAttrs (old: {
    # The minimal derivation omits pixman, which silently disables VNC.
    buildInputs = old.buildInputs ++ [ pkgs.pixman ];
    configureFlags = old.configureFlags ++ [ "--enable-vnc" ];
  });
  manifest = pkgs.writeText "vm-host-input.json" (builtins.toJSON {
    schema = 1;
    architecture = "amd64";
    firecracker = {
      inherit release;
      binary = "${firecracker}/bin/firecracker";
      jailer = "${firecracker}/bin/jailer";
    };
    qemu = {
      inherit (qemu) version;
      binary = "${qemu}/bin/qemu-system-x86_64";
      image = "${pkgs.qemu-utils}/bin/qemu-img";
      bios = "${qemu}/share/qemu/bios-256k.bin";
      uefi = pkgs.OVMF.firmware;
      variables = pkgs.OVMF.variables;
      sandbox = "${pkgs.bubblewrap}/bin/bwrap";
      setpriv = "${pkgs.util-linux}/bin/setpriv";
      seed = "${pkgs.libisoburn}/bin/xorriso";
    };
  });
in pkgs.runCommand "yeet-vm-host" { nativeBuildInputs = [ pkgs.python3 ]; } ''
  mkdir "$out"
  python3 - ${manifest} "$out/manifest.json" <<'PY'
  import hashlib, json, pathlib, subprocess, sys

  host = json.loads(pathlib.Path(sys.argv[1]).read_text())
  host["digests"] = {}
  for engine in ("firecracker", "qemu"):
      for key, value in host[engine].items():
          if value.startswith("/"):
              path = pathlib.Path(value).resolve(strict=True)
              host[engine][key] = str(path)
              with path.open("rb") as f:
                  host["digests"][str(path)] = hashlib.file_digest(f, "sha256").hexdigest()

  machines = subprocess.check_output([host["qemu"]["binary"], "-machine", "help"], text=True)
  host["qemu"]["machines"] = [line.split()[0] for line in machines.splitlines() if line.startswith("pc-q35-")]
  host["qemu"]["machines"].sort(key=lambda name: tuple(map(int, name.removeprefix("pc-q35-").split("."))), reverse=True)
  if not host["qemu"]["machines"]:
      sys.exit("QEMU has no versioned Q35 machine types")
  pathlib.Path(sys.argv[2]).write_text(json.dumps(host, indent=2) + "\n")
  PY
''
