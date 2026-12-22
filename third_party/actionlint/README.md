# actionlint (expression parser only)

The five files of [rhysd/actionlint](https://github.com/rhysd/actionlint)
v1.7.12 (MIT, LICENSE.txt) that make up its `${{ }}` expression lexer,
parser and AST, unchanged. Gitea's workflow parser and `act/exprparser`
(`internal/actions/jobparser`) use only these.

The whole module can't be used: it builds only against go.yaml.in/yaml/v4
v4.0.0-rc.3 or older, and kin-openapi needs v4.0.0. The main module's
go.mod replaces github.com/rhysd/actionlint with this directory.
