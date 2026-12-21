# Contributing to dumb-factory

Start with a bug report or feature proposal. Include the expected behavior,
a minimal reproduction and the operating system. For security concerns use
[private reporting](SECURITY.md). Remove credentials, personal paths,
private URLs and agent transcripts before sharing examples.

## Send a change

1. Fork the project and create a topic branch from current `main`.
2. Read [AGENTS.md](AGENTS.md) and the [architecture](docs/architecture.md).
   Discuss larger changes first. Keep each PR focused and update the
   relevant English documentation and tests.
3. Use the Go standard library only. Keep the dashboard embedded and offline.
   Tests must use fake agents and disposable repositories. Never require paid
   calls, live credentials or a developer's personal configuration.
4. Run the checks below with Go 1.27 and golangci-lint 2.16.0.
5. Open a PR with the motivation, validation results and any remaining risk.
   Link an issue when applicable. Maintainers review and merge changes.

```sh
gofmt -l .  # expect no output
golangci-lint run ./...
go vet ./...
go test -race ./...
CGO_ENABLED=0 go build ./...
```

Check your Git author and committer settings before committing. Use your
[GitHub noreply address](https://docs.github.com/en/account-and-profile/how-tos/email-preferences/setting-your-commit-email-address)
if you want to keep your email private. Do not include secrets or local state.

Opening an issue does not authorize an agent run. Maintainers reserve
`agent:ready` for reviewed work. Follow the [code of conduct](CODE_OF_CONDUCT.md).
Contributions are covered by [Apache-2.0](LICENSE) unless explicitly identified
as third-party material with compatible terms.
