# GoImplens

> Repository: https://github.com/nefelibetas/GoImplens

Go language server providing CodeLens for the [GoImplens Zed extension](https://github.com/nefelibetas/zed-goimplens).

Fork of [vectier/golens](https://github.com/vectier/golens) with:

- Windows URI/path support (`file:///C:/...`, UNC `file://host/share`, case-insensitive map keys).
- Removed interface *reference* counts (only implementation counts remain).
- New **method CodeLens**: concrete methods show `implements pkg.Interface` and jump to the interface method declarations.
- Lower load cost: type-check only via `go/packages` without retaining ASTs/TypesInfo; candidate interfaces found by method name instead of checking every interface × every type.
- Incremental saves: each file's type declarations and method signatures are fingerprinted on load. Saves that only change function bodies, comments or other non-structural code skip the full module reload entirely.
- Background cache invalidation on structural save/watch events with debounced reload and `workspace/codeLens/refresh`.

## CodeLens output

| Location | Title | Click |
|---|---|---|
| Non-empty interface declaration | `N implementations` (with up to 2 concrete type names) | Show concrete implementing types (name + position) |
| Method declared on a concrete type | `implements pkg.Interface` (or list) | Jump to the interface method declaration(s) |

Only methods declared directly on the type get lenses; promoted/embedded methods are attributed to their declaring type.

## Development

```sh
go test ./...
go vet ./...
go build -o goimplens .     # goimplens.exe on Windows
```

## Release

Run the **release** workflow manually with a semver version (e.g. `1.0.0`). It tags `v1.0.0` and uploads:

```
goimplens-linux-amd64.tar.gz   goimplens-darwin-amd64.tar.gz
goimplens-linux-arm64.tar.gz   goimplens-darwin-arm64.tar.gz
goimplens-windows-amd64.tar.gz goimplens-windows-arm64.tar.gz
```

The Zed extension downloads the asset matching the user's platform from the latest GitHub release.
