BINARY  := riffle
GO      := go
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -X github.com/allank/riffle/cmd.Version=$(VERSION)
GOFLAGS := -trimpath -ldflags "$(LDFLAGS)"
PREFIX  ?= $(shell $(GO) env GOPATH)/bin

.PHONY: build test fetch-model clean clean-bin build-release build-native tag install uninstall

build: fetch-model
	$(GO) build $(GOFLAGS) -o $(BINARY) .

test:
	$(GO) test ./...

# Downloads BAAI/bge-small-en-v1.5's ONNX export (fp32) + tokenizer from HuggingFace.
# Inference runs through ONNX Runtime (CGo; the shared library is loaded at run
# time — `brew install onnxruntime`, or set RIFFLE_ONNXRUNTIME_LIB). See ADR-0007.
# tokenizer.json is placed in both locations:
#   internal/embedder/model/  — required by the //go:embed directive in embedded.go
#   internal/tokenizer/data/  — required by the tokenizer package tests
fetch-model:
	@if [ ! -f internal/embedder/model/model.onnx ] || [ ! -f internal/embedder/model/tokenizer.json ]; then \
		echo "Downloading BGE-small-en-v1.5 ONNX model (~127MB)..."; \
		mkdir -p internal/embedder/model internal/tokenizer/data; \
		curl -fsSL "https://huggingface.co/BAAI/bge-small-en-v1.5/resolve/main/onnx/model.onnx" \
			-o internal/embedder/model/model.onnx; \
		curl -fsSL "https://huggingface.co/BAAI/bge-small-en-v1.5/resolve/main/tokenizer.json" \
			-o internal/embedder/model/tokenizer.json; \
		cp internal/embedder/model/tokenizer.json internal/tokenizer/data/tokenizer.json; \
	fi

clean:
	rm -f $(BINARY) $(BINARY)-*

clean-bin:
	rm -f $(BINARY)

build-release: fetch-model
	$(GO) build $(GOFLAGS) -tags embedmodel -o $(BINARY) .

# Builds a self-contained binary (model weights embedded, no
# RIFFLE_MODEL_PATH/RIFFLE_TOKENIZER_PATH needed at runtime) and copies
# it to PREFIX (default: $(go env GOPATH)/bin — override with
# `make install PREFIX=/usr/local/bin`).
install: build-release
	install -d $(PREFIX)
	install -m 755 $(BINARY) $(PREFIX)/$(BINARY)

uninstall:
	rm -f $(PREFIX)/$(BINARY)

# Release binaries need CGo and are built natively on each target
# (CGO_ENABLED=0 cross-compiles no longer work: ADR-0007). The ONNX Runtime
# library is not linked in; it is loaded at run time on the target machine.
build-native: build-release
	cp $(BINARY) $(BINARY)-$(shell $(GO) env GOOS)-$(shell $(GO) env GOARCH)

# Create an annotated git tag: make tag VERSION=v1.0.0
tag:
	git tag -a $(VERSION) -m "Release $(VERSION)"
