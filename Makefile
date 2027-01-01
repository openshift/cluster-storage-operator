all: build
.PHONY: all

# Include the library makefile
include $(addprefix ./vendor/github.com/openshift/build-machinery-go/make/, \
	golang.mk \
	targets/openshift/deps-gomod.mk \
	targets/openshift/images.mk \
	targets/openshift/operator/profile-manifests.mk \
)

# Run core verification and all self contained tests.
#
# Example:
#   make check
check: | verify test-unit
.PHONY: check

verify: verify-prometheus-rules

verify-prometheus-rules: ensure-yq
	GOBIN="$(CURDIR)/_output/tools/bin" go install -mod=mod github.com/prometheus/prometheus/cmd/promtool@v0.316.0
	YQ="$(YQ)" PROMTOOL="$(CURDIR)/_output/tools/bin/promtool" ./hack/test-prometheus-rules.sh
.PHONY: verify-prometheus-rules

IMAGE_REGISTRY?=registry.svc.ci.openshift.org

# This will call a macro called "build-image" which will generate image specific targets based on the parameters:
# $0 - macro name
# $1 - target name
# $2 - image ref
# $3 - Dockerfile path
# $4 - context directory for image build
# It will generate target "image-$(1)" for building the image and binding it as a prerequisite to target "images".
$(call build-image,cluster-storage-operator,$(IMAGE_REGISTRY)/ocp/4.6:cluster-storage-operator,./Dockerfile.rhel7,.)

# add targets to manage profile patches
# $0 - macro name
# $1 - target name
# $2 - patches directory
# $3 - manifests directory
$(call add-profile-manifests,manifests,./profile-patches,./manifests)

update: generate-kustomize-manifests update-generated

generate-kustomize-manifests:
	./hack/generate-manifests.sh

clean:
	$(RM) cluster-storage-operator
.PHONY: clean

# test/e2e is compiled into the external test binary (cmd/cluster-storage-operator-tests-ext)
# and its Ginkgo specs need a live cluster. Only the cluster-independent helpers in that
# single package are unit tested here; do not broaden this to ./test/..., and do not add a
# Ginkgo RunSpecs bootstrap to test/e2e, or `make test-unit` would try to run the e2e suite.
GO_TEST_PACKAGES :=./pkg/... ./cmd/... ./test/e2e
