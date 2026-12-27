// Package jobparser parses GitHub-Actions workflows into single-job
// workflows, expanding matrices and reusable workflows, as runners take
// them.
//
// It is Gitea's modules/actions/jobparser (v1.27.3), with its licence
// (MIT, ../LICENSE.gitea): Hagane uses Gitea's parser, not Forgejo's,
// because Forgejo's runner (where Forgejo's lives) is GPL. The changes are
// its imports (Gitea's util and container helpers are in helpers.go), and
// testdata/prefixed_newline.out.yaml: Gitea pins go.yaml.in/yaml/v4 to
// rc.3, and v4.0.0 writes a block scalar that starts with a blank line
// as |- where rc.3 wrote |2-. Both parse to the same value. The
// expression parser comes from third_party/actionlint. resolve.go is
// Hagane's: it exports the alias expansion for the linter.
// Its siblings ../workflowpattern and ../glob are Gitea's too, likewise.
package jobparser
