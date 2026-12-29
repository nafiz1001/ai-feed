{
  pkgs ? import ./locked-nixpkgs.nix { },
}:
pkgs.callPackage ./package.nix { }
