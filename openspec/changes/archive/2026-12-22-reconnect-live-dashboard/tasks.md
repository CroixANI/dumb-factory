## 1. Live dashboard

- [x] 1.1 Expose the server instance in JSON and HTML. Test stable IDs across publications and distinct IDs on restart at the same version.
- [x] 1.2 Refresh the entire snapshot and bound polling. Test repository changes, stalled responses, retry and offline rendering.

## 2. Verification

- [x] 2.1 Run `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go test -run '^TestSourceComments' .` and `CGO_ENABLED=0 go build ./...`.
