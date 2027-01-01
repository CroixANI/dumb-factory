## Summary

<!-- Short summary of what this PR changes and why. -->

<!-- A linked issue is optional. For bug fixes, include reproduction steps and expected behavior. -->

## Changes

-

## Security and cost impact

<!-- Mention changes to credentials, permissions, agent launches or external writes. -->
- [ ] I removed private data, secrets and raw agent transcripts.

## Verification

- [ ] `gofmt -l .` (empty output)
- [ ] `golangci-lint run ./...`
- [ ] `go vet ./...`
- [ ] `go test -short -race ./...`
- [ ] `go build ./...`
