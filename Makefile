BINARY := silt
PKG := ./...

# macOS desktop .app bundle (dev). `make app` assembles silt.app with a bundled engine
# binary next to the desktop binary, so a Dock-launched app needs neither `go` nor a
# terminal PATH. Launch with `open apps/desktop/silt.app` (or from the Dock) — because
# `open` hands off to launchd, the app runs outside any terminal manager, so OAuth
# consent opens in the real default browser.
DESKTOP := apps/desktop
APP := $(DESKTOP)/silt.app

.PHONY: build run test lint tidy fmt vet clean app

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

# Rebuild the .app after a change: build both binaries, drop them in the bundle. Fast
# (incremental). Then: open $(APP)  (first launch: right-click → Open to clear Gatekeeper).
app:
	mkdir -p $(APP)/Contents/MacOS $(APP)/Contents/Resources
	go build -o $(APP)/Contents/MacOS/silt-engine ./cmd/$(BINARY)
	cargo build --manifest-path $(DESKTOP)/Cargo.toml
	cp $(DESKTOP)/macos/Info.plist $(APP)/Contents/Info.plist
	cp $(DESKTOP)/macos/icon.icns $(APP)/Contents/Resources/icon.icns
	cp $(DESKTOP)/target/debug/silt-desktop $(APP)/Contents/MacOS/silt-desktop
	@echo "built $(APP) — launch: open $(APP)"
