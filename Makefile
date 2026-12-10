# Acceptance tests run against a local Mengi Cloud stack: scripts/acc-stack.sh
# up writes .acc/env, which testacc reads. TF_ACC_TERRAFORM_PATH picks the CLI
# (Terraform or OpenTofu); for OpenTofu also set
# TF_ACC_PROVIDER_HOST=registry.opentofu.org (testacc-tofu does both).
ACC_ENV ?= .acc/env
TOFU ?= tofu

.PHONY: build test generate docs testacc testacc-tofu

build:
	go build -ldflags "-X main.version=$${VERSION:-dev}" -o terraform-provider-mengi .

test:
	go test ./...

generate:
	go generate ./...

docs:
	go generate .

testacc:
	set -a && . ./$(ACC_ENV) && set +a && TF_ACC=1 go test ./provider -run '^TestAcc' -count=1 -v -timeout 30m $(TESTARGS)

testacc-tofu:
	@tofu=$$(command -v $(TOFU)) || { echo "$(TOFU): not found; set TOFU to the OpenTofu binary" >&2; exit 1; }; \
	$(MAKE) testacc TF_ACC_TERRAFORM_PATH=$$tofu TF_ACC_PROVIDER_HOST=registry.opentofu.org
