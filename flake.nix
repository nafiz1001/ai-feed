{
  description = "ai-feed: static Go binary and dev shell";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs, ... }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (
        pkgs:
        let
          version = self.shortRev or self.dirtyShortRev or "dev";
        in
        {
          default = pkgs.buildGoModule {
            pname = "ai-feed";
            inherit version;
            src = self;
            # Update this hash when go.mod or go.sum changes.
            vendorHash = "sha256-4thgytWNbs1PnhFhkxiNOkShigE1N5231bbuLQjBrZs=";
            # The binary must be static, so it has no runtime OS dependencies.
            env.CGO_ENABLED = "0";
            ldflags = [ "-X main.version=${version}" ];
            meta.mainProgram = "ai-feed";
          };
        }
      );

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = [
            pkgs.go
            pkgs.gopls
            pkgs.gotools
            pkgs.delve
          ];
          # Every build in the shell must be static, so the binary has no runtime OS dependencies.
          env.CGO_ENABLED = "0";
        };
      });
    };
}
