# ai-feed agent rules

## Build and test

- During development, use `go build` and `go test ./...`. Recommend these commands to the user too.
- Run `nix build` one time, at the end of the task, after `go test ./...` passes. Each `nix build` of changed source adds new paths to the Nix store, and they stay there until garbage collection.
- Exception: a change to `go.mod`, `go.sum` or a Nix file needs `nix build` to test it. Finish the Go work first.
- Run the Go commands in the dev shell (`nix develop`, or `nix-shell` without flakes). It sets `CGO_ENABLED=0`, which keeps the binary static.
- If the default Go build cache is read-only, set `GOCACHE` to a temporary folder.
