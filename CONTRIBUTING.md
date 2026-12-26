# Contributing to offl1ne

Contributions, bug reports, and ideas for supporting additional cloud exports or NAS setups are welcome!

## Principles
- **Zero-dependency Go core**: Keep `go.mod` free of external dependencies so `offl1ne` always compiles completely offline and produces small static binaries for macOS and Linux/ARM NAS devices.
- **Plain files, zero lock-in**: Users must always be able to browse their backed-up data in Finder/Explorer even without Docker running.
- **Non-destructive by default**: Never delete cloud or local user files unless explicitly requested via a dedicated flag (e.g., `--delete-archives`).

## Local Development
```bash
go test -v -race ./...
go vet ./...
make build
```

## Releases & Homebrew Tap
Tagging a semantic version (e.g. `git tag v0.1.0 && git push --tags`) triggers `.github/workflows/release.yml`, which runs GoReleaser to publish multi-arch release tarballs and update `aterreno/homebrew-tap`.
