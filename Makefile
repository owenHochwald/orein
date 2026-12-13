.PHONY: check typecheck lint unit acceptance gherkin mutation
check: lint typecheck unit acceptance gherkin mutation

lint:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	go vet ./...

typecheck:
	go build ./...
	go test -run '^$$' ./...

unit:
	go test -race ./cmd/... ./internal/...

acceptance:
	go test -count=1 ./test/acceptance/...

gherkin:
	go test -count=1 ./test/bdd/...

mutation:
	go run ./tools/mutation
