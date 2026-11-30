// Copyright 2026 colonel-byte
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package release renders the artifacts a release publishes: the component manifest clusterctl
// installs and - later targets - the Zarf package. The shape mirrors cluster-api-provider-
// cargoship's `make release-manifests`, with mage in place of make and `go tool kustomize` in
// place of a downloaded binary.
package release

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/colonel-byte/cluster-api-addon-provider-zarf/magefiles/pkg/gen/ociartifact"
)

// Dir is where release artifacts land. Gitignored build output, recreated on every render.
const Dir = "out"

// ControllerImage is the controller image reference the release pipeline publishes, without a
// tag. The manifests and the Zarf package both pin their tag onto it.
const ControllerImage = "ghcr.io/colonel-byte/cluster-api-addon-provider-zarf-controller"

// DeployJobImage is the default deploy-Job image reference the release pipeline publishes,
// without a tag.
const DeployJobImage = "ghcr.io/colonel-byte/cluster-api-addon-provider-zarf-deployjob"

// ImageRef returns the controller image reference at the given tag.
func ImageRef(tag string) string {
	return ControllerImage + ":" + tag
}

// DeployJobImageRef returns the deploy-Job image reference at the given tag.
func DeployJobImageRef(tag string) string {
	return DeployJobImage + ":" + tag
}

// BuildImage compiles the manager for linux on the host architecture and builds ref with the
// release Dockerfile, from a context shaped like goreleaser's (${TARGETPLATFORM}/<binary>) so a
// locally built image and the released image stay the same recipe. The binary and context land
// under contextDir.
func BuildImage(ref, contextDir string) error {
	return buildImageFrom(filepath.Join("containers", "manager", "Dockerfile"), ref, contextDir)
}

// BuildDeployJobImage builds the deploy-Job image at ref with containers/deployjob/Dockerfile
// using the same goreleaser-shaped context layout as BuildImage.
func BuildDeployJobImage(ref, contextDir string) error {
	return buildImageFrom(filepath.Join("containers", "deployjob", "Dockerfile"), ref, contextDir)
}

func buildImageFrom(dockerfile, ref, contextDir string) error {
	platform := "linux/" + runtime.GOARCH
	binDir := filepath.Join(contextDir, "linux", runtime.GOARCH)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return err
	}
	build := exec.Command("go", "build", "-o",
		filepath.Join(binDir, "cluster-api-addon-provider-zarf"), "./cmd/cluster-api-addon-provider-zarf")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("building the manager: %w", err)
	}
	docker := exec.Command("docker", "build",
		"-f", dockerfile,
		"--build-arg", "TARGETPLATFORM="+platform,
		"-t", ref, contextDir)
	docker.Stdout, docker.Stderr = os.Stdout, os.Stderr
	return docker.Run()
}

// Image builds the controller image at the release reference for the given tag, locally and for
// the host architecture only - the smoke-test and dev counterpart of goreleaser's multi-arch
// dockers_v2 build, which stays the one that publishes.
func Image(tag string) error {
	if tag == "" {
		return fmt.Errorf("a tag is required: release:image <tag>")
	}
	return BuildImage(ImageRef(tag), filepath.Join(Dir, "image"))
}

// Manifests renders out/addon-components.yaml - the component manifest clusterctl installs,
// with the controller image pinned at tag - and stages out/metadata.yaml beside it. The deploy
// manifests and the Zarf package deploy this same artifact, never a second kustomize assembly,
// so what an operator installs by hand and what the package installs cannot drift.
func Manifests(tag string) error {
	if tag == "" {
		return fmt.Errorf("a tag is required: release:manifests <tag>")
	}
	if err := os.RemoveAll(Dir); err != nil {
		return err
	}
	if err := os.MkdirAll(Dir, 0o755); err != nil {
		return err
	}

	// `kustomize edit` rewrites config/manager/kustomization.yaml in place, the same working-
	// tree mutation cargoship's make target performs; a local run leaves the pinned tag behind
	// for git to show.
	edit := exec.Command("go", "tool", "kustomize", "edit", "set", "image", "controller="+ImageRef(tag))
	edit.Dir = filepath.Join("config", "manager")
	edit.Stdout, edit.Stderr = os.Stdout, os.Stderr
	if err := edit.Run(); err != nil {
		return fmt.Errorf("pinning the controller image: %w", err)
	}

	build := exec.Command("go", "tool", "kustomize", "build", filepath.Join("config", "default"),
		"-o", filepath.Join(Dir, "addon-components.yaml"))
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("rendering the component manifest: %w", err)
	}

	metadata, err := os.ReadFile("metadata.yaml")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(Dir, "metadata.yaml"), metadata, 0o644) //nolint:gosec // manifest
}

// zarfVersionPattern extracts the version zarf.yaml pins. The package's version is also the tag
// of the image it carries, so ZarfPackage reads it back out rather than taking a tag - a tag
// passed in would produce a package whose manifest names one version and whose image carries
// another, failing at deploy time against the in-cluster registry rather than at build time.
var zarfVersionPattern = regexp.MustCompile(`(?m)^  version: (\S+)`)

// ZarfVersion returns the version pinned in zarf.yaml.
func ZarfVersion() (string, error) {
	data, err := os.ReadFile("zarf.yaml")
	if err != nil {
		return "", err
	}
	match := zarfVersionPattern.FindSubmatch(data)
	if match == nil {
		return "", fmt.Errorf("zarf.yaml pins no version")
	}
	return string(match[1]), nil
}

// ZarfPackage builds the air-gapped Zarf package into out/, at the version zarf.yaml pins. It
// needs the release's images to be published and the zarf CLI on PATH. Two environment
// variables mirror cargoship's make target: ZARF_ARCH builds for another architecture, and a
// COSIGN_KEY (with COSIGN_PASS) signs the package.
func ZarfPackage() error {
	version, err := ZarfVersion()
	if err != nil {
		return err
	}
	if err := Manifests(version); err != nil {
		return err
	}

	// The files the rancher-turtle-artifacts component's ConfigMap embeds, staged beside the
	// kustomization that names them. Copied here rather than written by Manifests, which runs
	// at whatever tag its caller passes and would leave a ConfigMap named for one version
	// holding components built for another. Only this target pins the version, so only this
	// target stages them.
	for _, name := range []string{"addon-components.yaml", "metadata.yaml"} {
		data, err := os.ReadFile(filepath.Join(Dir, name))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join("manifest", "turtle", "addon", name), data, 0o644); err != nil { //nolint:gosec // manifest
			return err
		}
	}

	args := []string{"package", "create", ".", "--confirm", "--output", Dir}
	if arch := os.Getenv("ZARF_ARCH"); arch != "" {
		args = append(args, "--architecture", arch)
	}
	if os.Getenv("COSIGN_KEY") != "" {
		args = append(args, "--signing-key", "env://COSIGN_KEY", "--signing-key-pass", os.Getenv("COSIGN_PASS"))
	}
	create := exec.Command("zarf", args...)
	create.Stdout, create.Stderr = os.Stdout, os.Stderr
	return create.Run()
}

// OCIArtifact renders the manifests at tag and packs them into an OCI image layout under
// out/oci, then tars it for travel. A layout rather than a push: the registry this is destined
// for is usually on the other side of an air gap, so filling it is `oras cp --from-oci-layout`
// on the inside. Tarred from inside the layout, because `--from-oci-layout` on a tar looks for
// oci-layout and index.json at the archive root.
func OCIArtifact(tag string) error {
	if err := Manifests(tag); err != nil {
		return err
	}
	if err := ociartifact.Generate(Dir, tag); err != nil {
		return err
	}
	tarPath := fmt.Sprintf("addon-zarf-capi-provider-%s.oci.tar", tag)
	pack := exec.Command("tar", "-C", filepath.Join(Dir, "oci"), "-cf", filepath.Join(Dir, tarPath), ".")
	pack.Stdout, pack.Stderr = os.Stdout, os.Stderr
	return pack.Run()
}
