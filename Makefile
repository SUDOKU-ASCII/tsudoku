BIN       := tsudoku
IMAGE     ?= tsudoku
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64 \
             openbsd/amd64 openbsd/arm64 android/arm64
BUILD     := CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"

.PHONY: build test release docker clean

build:
	$(BUILD) -o $(BIN) ./cmd/tsudoku

test:
	go vet ./...
	go test ./...

# dist/tsudoku-OS-ARCH, .exe on Windows
release:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; out=dist/$(BIN)-$$os-$$arch; \
		[ $$os = windows ] && out=$$out.exe; \
		echo $$out; \
		GOOS=$$os GOARCH=$$arch $(BUILD) -o $$out ./cmd/tsudoku || exit 1; \
	done

docker:
	docker build -t $(IMAGE) .

clean:
	rm -rf $(BIN) dist
