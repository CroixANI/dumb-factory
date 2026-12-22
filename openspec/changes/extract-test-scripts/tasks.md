# Tasks

## 1. Extract multi-step test commands

- [x] 1.1 Extract CLI, delivery, factory, release and runner scripts into testdata. Verify shell syntax, affected tests and exclusion from the production binary.
- [x] 1.2 Run strict OpenSpec validation, gofmt -l ., golangci-lint run ./..., go vet ./..., go test -race ./..., TestSourceComments and CGO_ENABLED=0 go build ./....
