# Pinned versions of the Go-based tools. Included by this Makefile and by Corbie Cloud's root
# Makefile, which mirrors this repository as core/, so both install and run the same versions. Renovate reads each `# renovate:` line.
# renovate: datasource=go depName=github.com/golangci/golangci-lint/v2
GOLANGCI_LINT_VERSION ?= v2.15.0
# renovate: datasource=go depName=github.com/bufbuild/buf
BUF_VERSION ?= v1.68.3
# renovate: datasource=go depName=github.com/ogen-go/ogen
OGEN_VERSION ?= v1.26.0
# renovate: datasource=go depName=github.com/vektra/mockery/v2
MOCKERY_VERSION ?= v2.53.8
# renovate: datasource=go depName=sigs.k8s.io/kustomize/kustomize/v5
KUSTOMIZE_VERSION ?= v5.8.3
# renovate: datasource=go depName=github.com/yannh/kubeconform
KUBECONFORM_VERSION ?= v0.8.0
# renovate: datasource=go depName=helm.sh/helm/v4
HELM_VERSION ?= v4.3.2
# renovate: datasource=go depName=github.com/google/addlicense
ADDLICENSE_VERSION ?= v1.2.0
# renovate: datasource=go depName=github.com/mikefarah/yq/v4
YQ_VERSION ?= v4.53.3
