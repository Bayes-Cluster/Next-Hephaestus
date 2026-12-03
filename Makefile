.PHONY: build build-server build-web build-heph test vet verify-cpu fmt clean

BIN_DIR := bin
VERSION ?=
VERSION_LDFLAGS = $(if $(VERSION),-X github.com/Bayes-Cluster/Next-Hephaestus/internal/buildinfo.Version=$(VERSION))

build: build-server build-heph

build-web:
	npm --prefix web ci
	npm --prefix web run build

build-server: build-web
	mkdir -p $(BIN_DIR)
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BIN_DIR)/hephaestus-server ./cmd/server

build-heph:
	mkdir -p $(BIN_DIR)
	go build -ldflags "$(VERSION_LDFLAGS)" -o $(BIN_DIR)/heph ./cmd/heph

test:
	go test -race ./...

vet:
	go vet ./...

verify-cpu: build-heph
	./scripts/verify-prod-gpu.sh --cpu-only --heph ./$(BIN_DIR)/heph $(VERIFY_ARGS)

fmt:
	gofmt -w ./cmd ./internal ./pkg

clean:
	rm -rf $(BIN_DIR)
