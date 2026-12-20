// Package languages lists the extractors a client runs.
package languages

import (
	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/asn1"
	"vouchersecurity.com/codeboard/internal/extract/bash"
	"vouchersecurity.com/codeboard/internal/extract/cedar"
	"vouchersecurity.com/codeboard/internal/extract/cfamily"
	"vouchersecurity.com/codeboard/internal/extract/cmake"
	"vouchersecurity.com/codeboard/internal/extract/csharp"
	"vouchersecurity.com/codeboard/internal/extract/cue"
	"vouchersecurity.com/codeboard/internal/extract/diagram"
	"vouchersecurity.com/codeboard/internal/extract/dockerfile"
	"vouchersecurity.com/codeboard/internal/extract/dotenv"
	"vouchersecurity.com/codeboard/internal/extract/goasm"
	"vouchersecurity.com/codeboard/internal/extract/golang"
	"vouchersecurity.com/codeboard/internal/extract/graphql"
	"vouchersecurity.com/codeboard/internal/extract/java"
	"vouchersecurity.com/codeboard/internal/extract/jsondoc"
	"vouchersecurity.com/codeboard/internal/extract/just"
	"vouchersecurity.com/codeboard/internal/extract/kconfig"
	"vouchersecurity.com/codeboard/internal/extract/lua"
	"vouchersecurity.com/codeboard/internal/extract/makefile"
	"vouchersecurity.com/codeboard/internal/extract/mandoc"
	"vouchersecurity.com/codeboard/internal/extract/manifest"
	"vouchersecurity.com/codeboard/internal/extract/markdown"
	"vouchersecurity.com/codeboard/internal/extract/prisma"
	"vouchersecurity.com/codeboard/internal/extract/protobuf"
	"vouchersecurity.com/codeboard/internal/extract/python"
	"vouchersecurity.com/codeboard/internal/extract/rego"
	"vouchersecurity.com/codeboard/internal/extract/rules"
	"vouchersecurity.com/codeboard/internal/extract/rust"
	"vouchersecurity.com/codeboard/internal/extract/sql"
	"vouchersecurity.com/codeboard/internal/extract/swift"
	"vouchersecurity.com/codeboard/internal/extract/terraform"
	"vouchersecurity.com/codeboard/internal/extract/typescript"
	"vouchersecurity.com/codeboard/internal/extract/web"
	"vouchersecurity.com/codeboard/internal/extract/x86asm"
	"vouchersecurity.com/codeboard/internal/extract/xmldoc"
	"vouchersecurity.com/codeboard/internal/extract/yaml"
	"vouchersecurity.com/codeboard/internal/extract/zig"
)

// All is every language extractor, in a fixed order.
func All() []extract.Extractor {
	return []extract.Extractor{golang.Extractor{}, python.Extractor{}, typescript.Extractor{}, rust.Extractor{}, swift.Extractor{}, cfamily.Extractor{}, markdown.Extractor{}, mandoc.Extractor{}, web.Extractor{}, sql.Extractor{}, terraform.Extractor{}, protobuf.Extractor{}, asn1.Extractor{}, yaml.Extractor{}, makefile.Extractor{}, kconfig.Extractor{}, bash.Extractor{}, just.Extractor{}, dockerfile.Extractor{}, cmake.Extractor{}, goasm.Extractor{}, java.Extractor{}, csharp.Extractor{}, zig.Extractor{}, lua.Extractor{}, jsondoc.Extractor{}, xmldoc.Extractor{}, diagram.Extractor{}, cue.Extractor{}, rego.Extractor{}, cedar.Extractor{}, graphql.Extractor{}, x86asm.Extractor{}, prisma.Extractor{}, dotenv.Extractor{}, manifest.Extractor{}, rules.Extractor{}}
}
