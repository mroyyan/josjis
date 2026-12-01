.PHONY: build ui test vuln fuzz fmt

# Regenerates the embedded web UI from design/source (needs Node 20+, network for fonts).
ui:
	node tools/uibuild.mjs
	node tools/fonts.mjs design/build
	node tools/livepages.mjs

build:
	go build -trimpath -o josjis ./cmd/josjis

test:
	go vet ./...
	go test -race -count=1 ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

fuzz:
	go test ./internal/validate -run '^$$' -fuzz '^FuzzDomain$$' -fuzztime 20s
	go test ./internal/validate -run '^$$' -fuzz '^FuzzRelPath$$' -fuzztime 20s
	go test ./internal/validate -run '^$$' -fuzz '^FuzzRepoURL$$' -fuzztime 20s
	go test ./internal/actions -run '^$$' -fuzz '^FuzzActionParams$$' -fuzztime 20s
	go test ./internal/actions -run '^$$' -fuzz '^FuzzDecode$$' -fuzztime 20s
	go test ./internal/notify -run '^$$' -fuzz '^FuzzValidateURL$$' -fuzztime 20s

fmt:
	gofmt -w cmd internal
