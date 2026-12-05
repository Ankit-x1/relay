# Contributing

## Before submitting

- Check existing issues and discussions before starting substantial work.
- Keep changes focused on the Go gateway, its docs, tests, or the static project site.
- Preserve request cancellation, bounded admission, streaming behavior, and credential privacy.
- Never include real API keys, local configuration, model weights, private prompts, or generated binaries.
- Update documentation when changing user-visible behavior or configuration.

## Local checks

From the repository root, run:

```text
gofmt -w cmd internal tests
go vet ./...
go test ./... -count=1 -timeout=120s
```

Where a supported CGO environment is available, also run:

```text
go test -race ./... -count=1 -timeout=180s
```

Describe the behavior changed and list the checks actually run. Do not report real Ollama, Windows/Linux runtime, or performance validation unless it was performed and its scope is clear.

## Pull requests

Use a focused branch and pull request. Include the motivation, observable behavior, test results, and any limitations. Keep unrelated formatting or generated-file changes out of the diff. Maintainers handle merge, release, and publication decisions.
