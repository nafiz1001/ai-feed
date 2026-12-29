{
  lib,
  buildGoModule,
  version ? "dev",
}:
buildGoModule {
  pname = "ai-feed";
  inherit version;
  # An explicit list keeps ignored files, such as secrets.env, out of the world-readable Nix store.
  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [
      (lib.fileset.fileFilter (file: file.hasExt "go") ./.)
      ./go.mod
      ./go.sum
      ./testdata
      ./contrib/config.example.json
    ];
  };
  # Update this hash when go.mod or go.sum changes.
  vendorHash = "sha256-4thgytWNbs1PnhFhkxiNOkShigE1N5231bbuLQjBrZs=";
  # The binary must be static, so it has no runtime OS dependencies.
  env.CGO_ENABLED = "0";
  ldflags = [ "-X main.version=${version}" ];
  meta.mainProgram = "ai-feed";
}
