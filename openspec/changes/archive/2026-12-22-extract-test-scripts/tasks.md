# Tasks

## 1. Replace shell fixtures

- [x] 1.1 Replace runner, CLI, delivery, factory, release, host command and Git test scripts with native helpers and remove shell-only skips.
- [x] 1.2 Verify no shell fixtures remain, compile tests for supported platforms and run strict OpenSpec validation, gofmt -l ., golangci-lint run ./..., go vet ./..., go test -race ./..., TestSourceComments and CGO_ENABLED=0 go build ./....
