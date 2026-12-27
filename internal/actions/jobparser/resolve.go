package jobparser

import "go.yaml.in/yaml/v4"

// ResolveAliases is the workflow's YAML with every alias replaced by a
// copy of its anchor's node, as Parse reads it: merge keys are refused,
// and so is expansion past maxExpandedNodes. Hagane's, for linting
// (internal/actions/lint.go), which needs the nodes' positions.
func ResolveAliases(content []byte) (*yaml.Node, error) {
	return resolveYamlAliases(content)
}
