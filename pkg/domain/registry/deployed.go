package registry

import (
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// deployDir contains the release and value files of the deployments.
	deployDir = "deploy"
	// chartFile describes a chart in charts/<name>.
	chartFile = "Chart.yaml"
	// ociScheme prefixes the repositories of Helm charts in OCI registries.
	ociScheme = "oci://"
)

// deployed are the tags and digests of artifacts that the configuration
// repository refers to, which are in use and kept by cleanup policies.
type deployed struct {
	// artifacts maps the names of artifacts to their referenced tags and
	// digests.
	artifacts map[string]map[string]bool
	// tags are referenced without an artifact, such as the tag of an image
	// whose repository is set in another value file or by the chart. They
	// are kept for every artifact.
	tags map[string]bool
}

func newDeployed() *deployed {
	return &deployed{artifacts: make(map[string]map[string]bool), tags: make(map[string]bool)}
}

// add records a tag or digest of an artifact.
func (d *deployed) add(artifact, reference string) {
	if artifact == "" || reference == "" {
		return
	}

	if d.artifacts[artifact] == nil {
		d.artifacts[artifact] = make(map[string]bool)
	}

	d.artifacts[artifact][reference] = true
}

// inUse returns whether a version of an artifact is referenced by its digest
// or any of its tags.
func (d *deployed) inUse(artifact string) func(Version) bool {
	references := d.artifacts[artifact]

	return func(version Version) bool {
		if references[version.Name] {
			return true
		}

		for _, tag := range version.Metadata.Container.Tags {
			if references[tag] || d.tags[tag] {
				return true
			}
		}

		return false
	}
}

// deployedReferences finds the versions of the artifacts of owner that the
// YAML files of the configuration repository refer to:
//
//   - References such as ghcr.io/<owner>/<name>:<tag> or @<digest>.
//   - Maps in YAML files with a repository of the owner, such as
//     ghcr.io/<owner>/<name>, and a tag or digest, as in the image of values.
//   - Helm dependencies with a repository such as oci://ghcr.io/<owner>/charts,
//     a name and a version.
//   - The chart of release files, which is published to charts/<name>.
//   - The version of charts/<name>/Chart.yaml and its appVersion, which is the
//     default tag of images/<name>.
//   - Tags in deploy/ without a repository, which are kept for all artifacts,
//     as their repository may be set in another file.
//
// Detection errs on the side of keeping versions: files that cannot be
// parsed only contribute their inline references.
func deployedReferences(fsys fs.FS, owner string) (*deployed, error) {
	refs := newDeployed()
	prefix := Host + "/" + strings.ToLower(owner) + "/"
	inline := regexp.MustCompile(regexp.QuoteMeta(prefix) +
		`([a-z0-9][a-z0-9._/-]*[a-z0-9])(?::([\w][\w.-]{0,127}))?(?:@(sha256:[0-9a-f]{64}))?`)

	err := fs.WalkDir(fsys, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		// Only configuration deploys versions. Docs and code merely mention
		// them, such as in examples and test fixtures.
		if ext := path.Ext(file); ext != ".yaml" && ext != ".yml" {
			return nil
		}

		info, err := entry.Info()
		if err != nil || info.Size() > maxScanSize {
			return err //nolint:wrapcheck // Wrapped once below.
		}

		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return err //nolint:wrapcheck // Wrapped once below.
		}

		for _, match := range inline.FindAllSubmatch(data, -1) {
			refs.add(string(match[1]), string(match[2]))
			refs.add(string(match[1]), string(match[3]))
		}

		scanYAML(refs, file, data, prefix)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to find deployed versions: %w", err)
	}

	return refs, nil
}

// scanYAML records the references in the documents of a YAML file. Files
// that are not valid YAML, such as templates, are skipped.
func scanYAML(refs *deployed, file string, data []byte, prefix string) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))

	for {
		var document yaml.Node

		// Stops at the end of the file or at the first invalid document.
		err := decoder.Decode(&document)
		if err != nil {
			return
		}

		scan := yamlScan{refs: refs, prefix: prefix, deploy: strings.HasPrefix(file, deployDir+"/")}
		scan.node(&document, "")

		if path.Base(file) == chartFile && strings.HasPrefix(file, chartsDir+"/") {
			scan.chart(&document)
		}
	}
}

// yamlScan records the references in a YAML document.
type yamlScan struct {
	refs   *deployed
	prefix string
	// deploy is set for the files in deploy/, whose tags without a
	// repository are kept for all artifacts.
	deploy bool
}

// node scans a node and its children. key is the key of the node in its
// parent map.
func (s yamlScan) node(node *yaml.Node, key string) {
	switch node.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, child := range node.Content {
			s.node(child, key)
		}
	case yaml.MappingNode:
		s.mapping(node, key)

		for i := 1; i < len(node.Content); i += 2 {
			s.node(node.Content[i], node.Content[i-1].Value)
		}
	case yaml.ScalarNode, yaml.AliasNode:
	}
}

// mapping records the references of a map, such as the image of a values file
// or the chart of a release file.
func (s yamlScan) mapping(node *yaml.Node, key string) {
	repository, isRepository := scalar(node, "repository")
	tag, _ := scalar(node, "tag")
	digest, _ := scalar(node, "digest")
	name, _ := scalar(node, "name")
	version, _ := scalar(node, "version")

	artifact, owned := strings.CutPrefix(strings.TrimPrefix(repository, ociScheme), s.prefix)

	switch {
	case owned:
		s.refs.add(artifact, tag)
		s.refs.add(artifact, digest)

		// Helm dependencies refer to a chart in the repository namespace.
		if name != "" {
			s.refs.add(artifact+"/"+name, version)
		}
	case key == "chart" && !isRepository && name != "":
		// Release files refer to a chart that is published to charts/<name>.
		s.refs.add(path.Join(chartsDir, name), tag)
	case s.deploy && !isRepository && tag != "":
		s.refs.tags[tag] = true
	}
}

// chart records the version of a chart in charts/ and its appVersion, which
// is the default tag of the image of the same name.
func (s yamlScan) chart(document *yaml.Node) {
	if len(document.Content) == 0 {
		return
	}

	root := document.Content[0]
	name, _ := scalar(root, "name")
	version, _ := scalar(root, "version")
	appVersion, _ := scalar(root, "appVersion")

	if name == "" {
		return
	}

	s.refs.add(path.Join(chartsDir, name), version)
	s.refs.add(path.Join(imagesDir, name), appVersion)
}

// scalar returns the value of a scalar in a map and whether the key exists.
func scalar(node *yaml.Node, key string) (string, bool) {
	if node.Kind != yaml.MappingNode {
		return "", false
	}

	for i := 1; i < len(node.Content); i += 2 {
		if node.Content[i-1].Value == key {
			value := node.Content[i]

			return strings.TrimSpace(value.Value), value.Kind == yaml.ScalarNode
		}
	}

	return "", false
}
