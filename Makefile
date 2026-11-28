.PHONY: build build-server build-web build-heph test vet fmt clean

BIN_DIR := bin

build: build-server build-heph

build-web:
	npm --prefix web ci
	npm --prefix web run build

build-server: build-web
	mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/hephaestus-server ./cmd/server

build-heph:
	mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/heph ./cmd/heph

test:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w ./cmd ./internal ./pkg

clean:
	rm -rf $(BIN_DIR)
