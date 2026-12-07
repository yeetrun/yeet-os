"""Build the release with just the facts recorded by the disk wizard."""

import json
import shutil
import tempfile
from pathlib import Path

FACTS = ("host.json", "machine.json", "layout.json", "firmware.json")
NIX = ("nix", "--extra-experimental-features", "nix-command flakes")
SITE_FLAKE = """{
  inputs.os.url = "path:./os";
%s  outputs = { os, ... }@inputs: let
    read = file: builtins.fromJSON (builtins.readFile file);
    base = if builtins.pathExists ./firmware.json then os.lib.installedSite {
      host = read ./host.json;
      machine = read ./machine.json;
      layout = read ./layout.json;
      firmware = read ./firmware.json;
    } else os.nixosConfigurations.${read ./platform.json};
  in {
    nixosConfigurations.yeet-os = base.extendModules {
      modules =
        (if builtins.pathExists ./local/default.nix then [ ./local ] else [])
        ++ (if inputs ? site then [
          (inputs.site.nixosModules.default or
            (throw "/etc/nixos/local/flake.nix must export nixosModules.default"))
        ] else []);
    };
  };
}
"""


def build_system(
    run, source, nixpkgs, site, system="x86_64-linux", out_link=None, local=None
):
    flags = ["--out-link", str(out_link)] if out_link else ["--no-link"]
    with tempfile.TemporaryDirectory(prefix="yeet-build-") as tmp:
        stage = Path(tmp)
        if site is not None:
            for name in FACTS:
                shutil.copyfile(site / name, stage / name)
        site_input = ""
        if local is not None and local.exists():
            if not any((local / name).is_file() for name in ("default.nix", "flake.nix")):
                raise ValueError(f"Expected default.nix or flake.nix in {local}")
            staged_local = stage / "local"
            shutil.copytree(local, staged_local, symlinks=True)
            if (staged_local / "flake.nix").is_file():
                # The outer flake needs a transient lock for the OS release.
                # Check the user's lock separately so it can't be updated implicitly.
                run(*NIX, "flake", "metadata", "--no-update-lock-file", f"path:{staged_local}")
                site_input = '  inputs.site.url = "path:./local";\n'
        (stage / "platform.json").write_text(json.dumps(system))
        (stage / "flake.nix").write_text(SITE_FLAKE % site_input)
        target = f"path:{stage}#nixosConfigurations.yeet-os"
        overrides = [
            "--override-input",
            "os",
            f"path:{source}",
            "--override-input",
            "os/nixpkgs",
            f"path:{nixpkgs}",
        ]
        return run(
            *NIX,
            "build",
            target + ".config.system.build.toplevel",
            *overrides,
            "--no-write-lock-file",
            *flags,
            "--print-out-paths",
        )
