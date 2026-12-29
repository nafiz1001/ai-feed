{
  pkgs ? import ./locked-nixpkgs.nix { },
}:
pkgs.mkShell {
  packages = [
    pkgs.go
    pkgs.gopls
    pkgs.gotools
    pkgs.delve
  ];
  # Every build in the shell must be static, so the binary has no runtime OS dependencies.
  env.CGO_ENABLED = "0";
}
