# Tasks

## 1. Embed runner schemas

- [x] 1.1 Extract six formatted schemas, compare the compact output to the previous strings and add unit tests for shared properties and variant differences.
- [x] 1.2 Run strict OpenSpec validation, gofmt -l ., golangci-lint run ./..., go vet ./..., go test -race ./..., TestSourceComments and CGO_ENABLED=0 go build ./....
