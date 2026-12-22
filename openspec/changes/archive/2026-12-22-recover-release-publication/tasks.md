# Tasks

## 1. Release recovery

- [x] 1.1 Serialize and resume verified publication in `release.yml`, cover conflicts and retries with offline Go tests, and run `gofmt -l .`, `golangci-lint run ./...`, `go vet ./...`, `go test -race ./...`, `TestSourceComments` and `CGO_ENABLED=0 go build ./...`.
