BINARY := silt
PKG := ./...

.PHONY: build run test lint tidy fmt vet clean

build:
	go build -o bin/$(BINARY) ./cmd/$(BINARY)

run:
	go run ./cmd/$(BINARY)

test:
	go test $(PKG)

vet:
	go vet $(PKG)

fmt:
	go fmt $(PKG)

tidy:
	go mod tidy

clean:
	rm -rf bin/
