yeet:
yeet.overrideAttrs (old: {
    name = "catch-test";
    postConfigure = "";
    buildPhase = ''
      go test -mod=vendor -c -ldflags="${builtins.concatStringsSep " " old.ldflags}" -o catch-test ./pkg/catch
    '';
    installPhase = "install -Dm755 catch-test $out/bin/catch-test";
    postInstall = "";
    doCheck = false;
  })
