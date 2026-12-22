# Tasks

## 1. Configuration persistence

- [x] 1.1 Share private atomic writes with the store, separate replacement from first-run creation and add regression tests for failure, permissions and competing setup sessions.
- [x] 1.2 After 1.1, run `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `go build ./...` and `go test -run '^TestSourceComments' .`.
