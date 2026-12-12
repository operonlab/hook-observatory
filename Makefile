.PHONY: build test vet fmt install clean bench

BIN := bin/hook-observatory
GIT_SHA := $(shell git rev-parse --short HEAD 2>/dev/null || echo "dev")
LDFLAGS := -s -w -X main.gitSHA=$(GIT_SHA)

build:
	@mkdir -p bin
	go build -ldflags="$(LDFLAGS)" -o $(BIN) ./cmd/hook-observatory

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -d .

bench:
	go test -bench=. -benchmem ./...

install: build
	@TARGET=$(HOME)/.claude/hooks/hook-observatory; \
	 STAGING=$$TARGET.new; \
	 cp $(BIN) $$STAGING && \
	 codesign --force --sign - $$STAGING 2>/dev/null && \
	 echo '{}' | $$STAGING __SmokeNoop__ >/dev/null 2>&1 \
	   && { mv $$STAGING $$TARGET && echo "Installed to $$TARGET (atomic swap, smoke OK)"; } \
	   || { echo "SMOKE FAILED — staged binary kept at $$STAGING for debug; live $$TARGET untouched"; exit 1; }

clean:
	rm -rf bin
