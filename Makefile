export GOCACHE := $(CURDIR)/build/go-cache
VERSION ?= dev
.PHONY: build test check bundle smoke release publish
build: bundle
	@mkdir -p dist
	go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o dist/cleanr .

bundle:
	./scripts/bundle.sh

test:
	go test -count=1 ./...

check: test
	go vet ./...
	@test -z "$$(gofmt -l *.go)"
	@for script in scripts/*.sh; do bash -n "$$script" || exit 1; done

smoke: build
	./scripts/smoke.sh

publish:
	./scripts/publish.sh

release:
	./scripts/release.sh "$(VERSION)"
