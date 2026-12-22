# Pinned build tools. The Makefile and the CI workflows take every version from here.
# Go itself is pinned by the go directive in go.mod; the Dockerfiles must match it (make check-versions).

# These two ship with libraries in go.mod, so they always match them.
TEMPL_VERSION         := $(shell awk '$$1 == "github.com/a-h/templ" {print $$2}' go.mod)
PROTOC_GEN_GO_VERSION := $(shell awk '$$1 == "google.golang.org/protobuf" {print $$2}' go.mod)

PROTOC_GEN_GO_GRPC_VERSION := v1.6.2
BUF_VERSION                := v1.76.0
GOLANGCI_LINT_VERSION      := v2.16.0
GOSEC_VERSION              := v2.31.0
GOVULNCHECK_VERSION        := v1.11.0
GITLEAKS_VERSION           := v8.30.1

# On an update copy the checksums from sha256sums.txt of the release.
TAILWINDCSS_VERSION            := v4.3.5
TAILWINDCSS_SHA256_linux-x64   := e47695cee3f0d90623a91f3939b08bdee610eb5ad99340adff9d4145b284d6cc
TAILWINDCSS_SHA256_linux-arm64 := ffcd0d21dbd7c605dc12743ff0c0b47debc963c86b399674084c1c8f2c96ecad
TAILWINDCSS_SHA256_macos-x64   := a63702686a3ed048b3135d84a73be49ea9d47f880c9b20e54b3ef60934ad8cdf
TAILWINDCSS_SHA256_macos-arm64 := f3f4f5d1727e2b693b8f1c9a1492b5dd87008c86ea286bee1589cb458e6235fc

# Each tool lives in a folder named after its version, so a changed pin installs the new one.
TOOLS_DIR          := $(CURDIR)/.tools
TEMPL              := $(TOOLS_DIR)/templ-$(TEMPL_VERSION)/templ
PROTOC_GEN_GO      := $(TOOLS_DIR)/protoc-gen-go-$(PROTOC_GEN_GO_VERSION)/protoc-gen-go
PROTOC_GEN_GO_GRPC := $(TOOLS_DIR)/protoc-gen-go-grpc-$(PROTOC_GEN_GO_GRPC_VERSION)/protoc-gen-go-grpc
BUF                := $(TOOLS_DIR)/buf-$(BUF_VERSION)/buf
GOLANGCI_LINT      := $(TOOLS_DIR)/golangci-lint-$(GOLANGCI_LINT_VERSION)/golangci-lint
GOSEC              := $(TOOLS_DIR)/gosec-$(GOSEC_VERSION)/gosec
GOVULNCHECK        := $(TOOLS_DIR)/govulncheck-$(GOVULNCHECK_VERSION)/govulncheck
GITLEAKS           := $(TOOLS_DIR)/gitleaks-$(GITLEAKS_VERSION)/gitleaks
TAILWINDCSS        := $(TOOLS_DIR)/tailwindcss-$(TAILWINDCSS_VERSION)/tailwindcss

GO_INSTALL = GOBIN=$(@D) $(GOCMD) install

$(TEMPL):
	$(GO_INSTALL) github.com/a-h/templ/cmd/templ@$(TEMPL_VERSION)

$(PROTOC_GEN_GO):
	$(GO_INSTALL) google.golang.org/protobuf/cmd/protoc-gen-go@$(PROTOC_GEN_GO_VERSION)

$(PROTOC_GEN_GO_GRPC):
	$(GO_INSTALL) google.golang.org/grpc/cmd/protoc-gen-go-grpc@$(PROTOC_GEN_GO_GRPC_VERSION)

$(BUF):
	$(GO_INSTALL) github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)

$(GOLANGCI_LINT):
	$(GO_INSTALL) github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

$(GOSEC):
	$(GO_INSTALL) github.com/securego/gosec/v2/cmd/gosec@$(GOSEC_VERSION)

$(GOVULNCHECK):
	$(GO_INSTALL) golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

$(GITLEAKS):
	$(GO_INSTALL) github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)

TAILWINDCSS_PLATFORM = $(subst Darwin,macos,$(subst Linux,linux,$(shell uname -s)))-$(subst x86_64,x64,$(subst aarch64,arm64,$(shell uname -m)))

$(TAILWINDCSS):
	@mkdir -p $(@D)
	curl -fsSL --retry 3 -o $@.tmp https://github.com/tailwindlabs/tailwindcss/releases/download/$(TAILWINDCSS_VERSION)/tailwindcss-$(TAILWINDCSS_PLATFORM)
	echo "$(TAILWINDCSS_SHA256_$(TAILWINDCSS_PLATFORM))  $@.tmp" | shasum -a 256 -c -
	chmod +x $@.tmp
	mv $@.tmp $@
