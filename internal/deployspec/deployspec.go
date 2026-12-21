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

// Package deployspec defines the rendered deploy spec - the deploy pod's entire input, written
// by the controller into a per-release Secret and mounted into the Job (§6 step 6: the pod is a
// pure operator, files in, termination message out). The deploy subcommand (M3) assembles
// packager options from this document alone; it holds no management-cluster reference, because
// the pod must need none.
package deployspec

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

// FileName is the Secret key and the mounted file the deploy subcommand reads.
const FileName = "deploy-spec.yaml"

// InitFileName is the Secret key an auto-init Job's spec sits under, beside FileName in the same
// deploy-spec Secret - the same document shape, naming the init package (§6 step 5).
const InitFileName = "init-spec.yaml"

// StageFileName is the Secret key a named stage's document sits under, beside FileName in the
// same Secret. The empty name is the single-package form's document, FileName itself, so the
// normalized one-stage case needs no special caller.
func StageFileName(stage string) string {
	if stage == "" {
		return FileName
	}
	return "stage-" + stage + ".yaml"
}

// DockerConfigFileName is the Secret key the registry credentials sit under, beside FileName.
// Literally config.json, because the mount directory becomes the pod's $DOCKER_CONFIG and that
// is the only name a Docker config directory holds its config under.
const DockerConfigFileName = "config.json"

// CAFileName is the Secret key the registry CA bundle sits under, beside FileName.
const CAFileName = "ca.crt"

// Version is this document's schema version, bumped on incompatible change - the controller
// and the deploy subcommand ship in one image, but a Job stamped before an upgrade can run
// after it. Under the project's one identity domain, same as the API group - this is a file
// format, not a Kubernetes API, but it gets no second namespace for being one.
const Version = "addons.colonel-byte.dev/deployspec/v1"

// Component selects one package component, optionally at a flavor.
type Component struct {
	Name   string `json:"name"`
	Flavor string `json:"flavor,omitempty"`
}

// Spec is the document. Package carries the digest-pinned reference - `repository@digest`,
// never a tag - which is the §6 enforcement point: what was verified at resolution and what
// the Job pulls are the same bytes by content addressing.
type Spec struct {
	Version    string `json:"version"`
	Package    string `json:"package"`
	PackageAPI string `json:"packageAPI,omitempty"`

	// Architecture is the package platform the proxy resolved and pinned - what the pod must
	// pull, since the digest is per-platform. Empty means amd64: the default, and every spec
	// written before the field existed.
	Architecture string            `json:"architecture,omitempty"`
	Components   []Component       `json:"components,omitempty"`
	Values       string            `json:"values,omitempty"`
	Set          map[string]string `json:"set,omitempty"`

	// PlainHTTP carries the manager's --registry-plain-http flag to the pod, so the Job pulls
	// over the same scheme the controller resolved and verified over. Test topologies only.
	PlainHTTP bool `json:"plainHTTP,omitempty"`

	// InsecureSkipTLSVerify carries the source's field of the same name. The credentials and
	// the CA travel as mounted files rather than fields - see DockerConfigFileName.
	InsecureSkipTLSVerify bool `json:"insecureSkipTLSVerify,omitempty"`

	// Deploy options mapped to packager.DeployOptions.
	TakeOwnership              bool             `json:"takeOwnership,omitempty"`
	ForceConflicts             bool             `json:"forceConflicts,omitempty"`
	Timeout                    *metav1.Duration `json:"timeout,omitempty"`
	Retries                    *int32           `json:"retries,omitempty"`
	NamespaceOverride          string           `json:"namespaceOverride,omitempty"`
	OCIConcurrency             *int32           `json:"ociConcurrency,omitempty"`
	OCIChunkSize               int64            `json:"ociChunkSize,omitempty"`
	SkipValuesSchemaValidation bool             `json:"skipValuesSchemaValidation,omitempty"`
	SkipArchitectureCheck      bool             `json:"skipArchitectureCheck,omitempty"`
	SkipVersionCheck           bool             `json:"skipVersionCheck,omitempty"`

	// RegistryMode, RegistryPort, InjectorImage, InjectorPort and AgentMutationPolicy shape the zarf-state this deploy creates.
	// The controller sets them only on documents whose package is a ZarfInitConfig; upstream
	// applies a mode only when it is non-empty, so re-deploys carrying these re-assert the
	// declared mode and an empty mode preserves whatever the cluster already has.
	RegistryMode  string `json:"registryMode,omitempty"`
	RegistryPort  int32  `json:"registryPort,omitempty"`
	InjectorImage string `json:"injectorImage,omitempty"`
	InjectorPort  int32  `json:"injectorPort,omitempty"`

	AgentMutationPolicy string `json:"agentMutationPolicy,omitempty"`
}

// Marshal renders the document as the YAML the Secret carries.
func (s Spec) Marshal() ([]byte, error) {
	if !strings.Contains(s.Package, "@sha256:") {
		// The one invariant worth a hard stop: a tag here would re-open the re-push window
		// verification closed.
		return nil, fmt.Errorf("deploy spec package %q is not digest-pinned", s.Package)
	}
	s.Version = Version
	return yaml.Marshal(s)
}

// ZarfConfigFileName is the Secret key a stage's rendered zarf-config.yaml sits under when the
// proxy's deployJob.zarf knob routes the deploy through the stock zarf CLI. The empty
// name is the single-package form's, matching StageFileName's convention.
func ZarfConfigFileName(stage string) string {
	if stage == "" {
		return "zarf-config.yaml"
	}
	return "zarf-config-" + stage + ".yaml"
}

// ValuesFileName is the Secret key a stage's rendered values document sits under in CLI mode,
// handed to `zarf package deploy --values`. Values do not ride the zarf-config.yaml because
// zarf's config file has no key for them - the flag is the only way in. The empty name is the
// single-package form's, matching StageFileName's convention.
func ValuesFileName(stage string) string {
	if stage == "" {
		return "values.yaml"
	}
	return "values-" + stage + ".yaml"
}

// ZarfConfig renders the document as the zarf-config.yaml the deployJob.zarf mode mounts
// and points ZARF_CONFIG at. The keys are zarf's viper keys; cachePath keeps the CLI's cache
// and temp writes on the cache volume, since the pod's root filesystem is read-only by default.
// Values travel separately (ValuesFileName); fields with no CLI equivalent at all - component
// flavors, the init-shaping knobs - refuse to render rather than being dropped.
func (s Spec) ZarfConfig(cachePath string) ([]byte, error) {
	if s.RegistryMode != "" || s.RegistryPort != 0 || s.InjectorImage != "" || s.InjectorPort != 0 || s.AgentMutationPolicy != "" {
		return nil, fmt.Errorf("init packages are not supported with deployJob.zarf - registry, injector, and agent settings are SDK-level settings")
	}
	if s.SkipVersionCheck {
		return nil, fmt.Errorf("options.skip.versionCheck is not supported with deployJob.zarf - the zarf CLI has no --skip-version-check flag")
	}
	names := make([]string, 0, len(s.Components))
	for _, component := range s.Components {
		if component.Flavor != "" {
			return nil, fmt.Errorf("component %q selects flavor %q, which deployJob.zarf cannot honor - flavors are a create-time concept in the zarf CLI", component.Name, component.Flavor)
		}
		names = append(names, component.Name)
	}

	cfg := map[string]any{
		"zarf_cache": cachePath,
		"tmp_dir":    cachePath + "/tmp",
	}
	if s.Architecture != "" {
		// The global --architecture flag's viper key; without it the CLI falls back to the
		// deploy pod's own arch, which is the management node's, not the target cluster's.
		cfg["architecture"] = s.Architecture
	}
	if s.PlainHTTP {
		cfg["plain_http"] = true
	}
	if s.InsecureSkipTLSVerify {
		cfg["insecure_skip_tls_verify"] = true
	}
	deploy := map[string]any{}
	if len(names) > 0 {
		deploy["components"] = strings.Join(names, ",")
	}
	if len(s.Set) > 0 {
		deploy["set"] = s.Set
	}
	if len(deploy) > 0 {
		cfg["package"] = map[string]any{"deploy": deploy}
	}
	return yaml.Marshal(cfg)
}

// Render substitutes `{{ .Cluster... }}` expressions in src against the target cluster's
// object content. missingkey errors rather than writing "<no value>" into a deploy: a typo in
// a template is a configuration error to surface, not a string to ship.
func Render(src string, cluster map[string]any) (string, error) {
	if !strings.Contains(src, "{{") {
		return src, nil
	}
	tmpl, err := template.New(FileName).Option("missingkey=error").Parse(src)
	if err != nil {
		return "", fmt.Errorf("parsing the value template: %w", err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, map[string]any{"Cluster": cluster}); err != nil {
		return "", fmt.Errorf("rendering the value template: %w", err)
	}
	return out.String(), nil
}

// MergeValues parses each YAML/JSON values document and deep-merges them in order, so later
// documents override earlier ones on conflicting keys while preserving disjoint nested keys.
func MergeValues(docs [][]byte) (string, error) {
	if len(docs) == 0 {
		return "", nil
	}
	merged := map[string]any{}
	for _, doc := range docs {
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		var next map[string]any
		if err := yaml.Unmarshal(doc, &next); err != nil {
			return "", fmt.Errorf("parsing values document: %w", err)
		}
		mergeMaps(merged, next)
	}
	if len(merged) == 0 {
		return "", nil
	}
	out, err := yaml.Marshal(merged)
	if err != nil {
		return "", fmt.Errorf("marshaling merged values: %w", err)
	}
	return string(out), nil
}

func mergeMaps(dst, src map[string]any) {
	for k, srcVal := range src {
		if srcMap, ok := srcVal.(map[string]any); ok {
			if dstMap, ok := dst[k].(map[string]any); ok {
				mergeMaps(dstMap, srcMap)
				continue
			}
		}
		dst[k] = srcVal
	}
}
