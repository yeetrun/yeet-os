{ lib, ... }:
let
  # The store path is independent of the containing flake, so a temporary
  # host-local import and the bundled module can safely overlap.
  patch = builtins.path { path = ./switch-user-logout.patch; };
in {
  nixpkgs.overlays = [
    (_: previous: {
      switch-to-configuration-ng = previous.switch-to-configuration-ng.overrideAttrs (old: {
        patches = lib.unique ((old.patches or []) ++ [ patch ]);
      });
    })
  ];
}
