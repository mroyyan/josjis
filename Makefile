.PHONY: build ui ui-check e2e test vuln fuzz fmt memcheck

# Regenerates the embedded web UI from design/source (needs Node 20+; network only
# the first time, for the fonts: `node tools/build.mjs --fonts` downloads them again).
ui:
	node tools/build.mjs

# Builds the UI twice and checks the output is byte-identical with no stray file.
ui-check:
	node --test tools/build.test.mjs tools/theme.test.mjs tools/siteops.test.mjs

# Opt-in browser tests against a running panel (see tools/e2e/README.md).
e2e:
	node tools/e2e/run.mjs

build:
	go build -trimpath -o josjis ./cmd/josjis

test:
	go vet ./...
	go test -race -count=1 ./...

# Builds the programs and checks what they hold at idle.
memcheck:
	JOSJIS_MEMCHECK=1 go test -count=1 ./cmd/josjis -run TestIdleMemoryBudget -v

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
