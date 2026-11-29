{ writeShellScriptBin, lib, kbd, python3, qrencode, util-linux, coreutils, openssh
, systemd, yeet, extraInputs ? [], osSource ? null, nixpkgsSource ? null }:
let
  path = lib.makeBinPath ([ yeet kbd qrencode util-linux coreutils openssh systemd ] ++ extraInputs);
in writeShellScriptBin "yeet-setup" ''
  export PATH=${path}:$PATH
  ${lib.optionalString (osSource != null) ''
    export YEET_OS_SOURCE=${osSource} YEET_NIXPKGS_SOURCE=${nixpkgsSource}
  ''}
  exec ${python3}/bin/python3 -B ${../installer}/setup.py "$@"
''
