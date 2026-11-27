package contract

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPublishesImmutableAttestedReleaseManifest(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "cd.yml"))

	for _, required := range []string{
		"attestations: write",
		"id-token: write",
		"id: build",
		"provenance: mode=max",
		"sbom: true",
		"uses: actions/attest@1e69f48acb82d1966a394da916b4c1698aa569d6 # v4",
		"subject-digest: ${{ steps.build.outputs.digest }}",
		"printf '%s@%s\\n'",
		"Assemble Immutable Release Manifest",
		"sha256sum release/livento-images.txt",
		"Scan immutable image for fixable high and critical vulnerabilities",
		"Validate registry-native provenance and SBOM attestations",
		"docker buildx imagetools inspect --raw",
		`== "attestation-manifest"`,
		"github.event.repository.visibility == 'public'",
		"aquasec/trivy:0.74.0@sha256:62b1e65e8869bc4b4c6aa4fa2b21595256c7c2f6018a9d9ad61caf87187c1969",
		"for platform in linux/amd64 linux/arm64",
		"--ignore-unfixed",
		"$RUNNER_TEMP/trivy-cache:/root/.cache/trivy",
	} {
		if !strings.Contains(workflow, required) {
			t.Errorf("CD supply-chain gate is missing %q", required)
		}
	}
	if strings.Contains(workflow, "password: ${{ secrets.AWS_") {
		t.Error("CD must not introduce long-lived AWS credentials")
	}
	if strings.Contains(workflow, "trivy-db:2@sha256:") {
		t.Error("CD must fetch a fresh vulnerability database instead of freezing advisories to a stale digest")
	}
}

func TestCIFailsOnUnreviewedHighRiskIaCMisconfigurations(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	workflow := readContractFile(t, filepath.Join(repositoryRoot, ".github", "workflows", "ci.yml"))
	ignorePolicy := readContractFile(t, filepath.Join(repositoryRoot, ".trivyignore.yaml"))

	for _, required := range []string{
		"IaC Security Policy",
		"aquasec/trivy:0.74.0@sha256:62b1e65e8869bc4b4c6aa4fa2b21595256c7c2f6018a9d9ad61caf87187c1969",
		"aquasec/trivy-checks:2@sha256:1583562f8b90ed2a071b99f0e5ffff6b57e4ceb6ca3e4796577b4e6a339eb74c",
		"--exit-code 1",
		"--severity HIGH,CRITICAL",
		"--ignorefile /workspace/.trivyignore.yaml",
	} {
		if !strings.Contains(workflow, required) {
			t.Errorf("CI IaC security gate is missing %q", required)
		}
	}

	for _, required := range []string{
		"expired_at: 2026-11-24",
		"modules/aws-mvp-foundation/edge.tf",
		"modules/aws-mvp-foundation/network.tf",
	} {
		if !strings.Contains(ignorePolicy, required) {
			t.Errorf("Trivy exception register is missing %q", required)
		}
	}
	if strings.Contains(ignorePolicy, "modules/aws-mvp-foundation/storage.tf") {
		t.Error("storage.tf must remain scanned for every resource")
	}
}

func TestProductionDockerfilesPinSupportedBaseImagesByDigest(t *testing.T) {
	repositoryRoot := filepath.Join("..", "..")
	serviceDockerfile := readContractFile(t, filepath.Join(repositoryRoot, "Dockerfile"))
	gatewayDockerfile := readContractFile(t, filepath.Join(repositoryRoot, "deployments", "nginx", "Dockerfile"))

	for _, required := range []string{
		"docker/dockerfile:1.7@sha256:a57df69d0ea827fb7266491f2813635de6f17269be881f696fbfdf2d83dda33e",
		"golang:1.26.11-alpine3.24@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab",
		"alpine:3.24.2@sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6",
	} {
		if !strings.Contains(serviceDockerfile, required) {
			t.Errorf("service Dockerfile is missing pinned supported base %q", required)
		}
	}

	if !strings.Contains(gatewayDockerfile, "nginx:1.30.4-alpine3.24@sha256:97d490c12ba55b4946b01546d1c3ed324e8d41ab1c9fcb2a616aa470620e5b46") {
		t.Error("gateway Dockerfile must use the same pinned stable Nginx base as the frontend")
	}
}
