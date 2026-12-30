# GoImplens

Go language server providing CodeLens for the [GoImplens Zed extension](https://github.com/nefelibetas/zed-goimplens).

A fork of [vectier/golens](https://github.com/vectier/golens) focused on interface implementation relationships in Go.

## Features

- **Interface implementation count** — non-empty interface declarations get `N implementations`.
- **Navigate to implementations** — clicking the lens lists the concrete types in the current module that implement the interface.
- **Method implementation markers** — methods declared on concrete types get `implements pkg.Interface` (or a comma-separated list when a method satisfies several interfaces) and jump to the interface method declaration on click. Both interfaces declared in the current module and imported/standard-library interfaces such as `io.Writer` are supported; imported interface method locations are resolved from source on demand.
- **Incremental analysis** — saves that only change function bodies, comments, or other non-structural code skip the full module reload.

## CodeLens output

| Location | Title | Click |
|---|---|---|
| Non-empty interface declaration | `N implementations` (with up to 2 concrete type names) | Show concrete implementing types (name + position) |
| Method declared on a concrete type | `implements pkg.Interface` (or list) | Jump to the interface method declaration(s) |

Only methods declared directly on the type get lenses; promoted/embedded methods are attributed to their declaring type. Implementation counts cover concrete types declared in the current module; `_test.go` implementations are excluded by default and can be included with the `includeTests` setting below. Only files matching the current build context (platform/tags) participate, like `go build`.

## How it works

- The module is loaded with `go/packages` without retaining ASTs or `TypesInfo`.
- Candidate interfaces for a concrete type are narrowed by method name before checking `types.Implements`.
- Each module file gets a declaration fingerprint (package clause, build constraints, imports, type declarations and method signatures) at load time, computed in parallel. On save, if the fingerprint is unchanged, the cached analysis remains valid; structural changes update only the changed file in the cached snapshot and schedule a debounced background reload followed by a `workspace/codeLens/refresh`. Large batches of watched-file events invalidate a module once instead of parsing every changed file.
- Module analysis snapshots are cached on disk (keyed by `go.mod`/`go.sum` hashes and all module file fingerprints, plus Go version and platform, and separately per `includeTests` mode) so editor restarts can skip the full `go/packages` load. Local `replace` targets are fingerprinted too, so edits in replaced modules invalidate the cache; module versions are covered by `go.mod`/`go.sum`. Set `GOIMPLENS_CACHE_DIR` to override the cache location.
- The first CodeLens request waits for the initial module load so every open editor gets correct lenses. Subsequent reloads never block requests and keep serving the previous snapshot until the new one is ready.
- Cached lens positions are shifted on in-buffer edits, including column shifts when characters are inserted or removed on the same line, so CodeLens stays aligned while typing and pressing Enter.
- Paths are normalized across platforms, including Windows drive letters (`file:///C:/...`), UNC shares, and case-insensitive path matching.

## Configuration

Options are passed through standard LSP configuration (`initializationOptions` or `workspace/didChangeConfiguration` settings), so no environment variables are needed:

- `includeTests` (boolean, default `false`) — analyze `_test.go` files too, so mock/fake types in tests appear as implementations and get method lenses. Both in-package (`package foo`) and external (`package foo_test`) test packages are included. When enabled, saving a test file participates in fingerprint checks and can trigger a reload; when disabled, test saves are ignored entirely.

Zed `settings.json` example:

```json
{
  "lsp": {
    "go-impl-lens": {
      "initialization_options": {
        "includeTests": true
      }
    }
  }
}
```

Conditional-compilation files (`GOOS`/`GOARCH`/build tags) are analyzed according to the current build context, matching `go build`. Non-test files excluded by the current context still participate in declaration fingerprints, so editing only a body in such a file skips reloads while changing its build tags or declarations triggers one.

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
