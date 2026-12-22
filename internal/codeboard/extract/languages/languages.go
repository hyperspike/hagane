// Package languages lists the extractors a client runs.
package languages

import (
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/asn1"
	"github.com/hyperspike/hagane/internal/codeboard/extract/bash"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cedar"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cmake"
	"github.com/hyperspike/hagane/internal/codeboard/extract/csharp"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cue"
	"github.com/hyperspike/hagane/internal/codeboard/extract/diagram"
	"github.com/hyperspike/hagane/internal/codeboard/extract/dockerfile"
	"github.com/hyperspike/hagane/internal/codeboard/extract/dotenv"
	"github.com/hyperspike/hagane/internal/codeboard/extract/goasm"
	"github.com/hyperspike/hagane/internal/codeboard/extract/golang"
	"github.com/hyperspike/hagane/internal/codeboard/extract/graphql"
	"github.com/hyperspike/hagane/internal/codeboard/extract/java"
	"github.com/hyperspike/hagane/internal/codeboard/extract/jsondoc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/just"
	"github.com/hyperspike/hagane/internal/codeboard/extract/kconfig"
	"github.com/hyperspike/hagane/internal/codeboard/extract/lua"
	"github.com/hyperspike/hagane/internal/codeboard/extract/makefile"
	"github.com/hyperspike/hagane/internal/codeboard/extract/mandoc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/manifest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/markdown"
	"github.com/hyperspike/hagane/internal/codeboard/extract/prisma"
	"github.com/hyperspike/hagane/internal/codeboard/extract/protobuf"
	"github.com/hyperspike/hagane/internal/codeboard/extract/python"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rego"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rules"
	"github.com/hyperspike/hagane/internal/codeboard/extract/rust"
	"github.com/hyperspike/hagane/internal/codeboard/extract/sql"
	"github.com/hyperspike/hagane/internal/codeboard/extract/swift"
	"github.com/hyperspike/hagane/internal/codeboard/extract/terraform"
	"github.com/hyperspike/hagane/internal/codeboard/extract/typescript"
	"github.com/hyperspike/hagane/internal/codeboard/extract/web"
	"github.com/hyperspike/hagane/internal/codeboard/extract/x86asm"
	"github.com/hyperspike/hagane/internal/codeboard/extract/xmldoc"
	"github.com/hyperspike/hagane/internal/codeboard/extract/yaml"
	"github.com/hyperspike/hagane/internal/codeboard/extract/zig"
)

// All is every language extractor, in a fixed order.
func All() []extract.Extractor {
	return []extract.Extractor{golang.Extractor{}, python.Extractor{}, typescript.Extractor{}, rust.Extractor{}, swift.Extractor{}, cfamily.Extractor{}, markdown.Extractor{}, mandoc.Extractor{}, web.Extractor{}, sql.Extractor{}, terraform.Extractor{}, protobuf.Extractor{}, asn1.Extractor{}, yaml.Extractor{}, makefile.Extractor{}, kconfig.Extractor{}, bash.Extractor{}, just.Extractor{}, dockerfile.Extractor{}, cmake.Extractor{}, goasm.Extractor{}, java.Extractor{}, csharp.Extractor{}, zig.Extractor{}, lua.Extractor{}, jsondoc.Extractor{}, xmldoc.Extractor{}, diagram.Extractor{}, cue.Extractor{}, rego.Extractor{}, cedar.Extractor{}, graphql.Extractor{}, x86asm.Extractor{}, prisma.Extractor{}, dotenv.Extractor{}, manifest.Extractor{}, rules.Extractor{}}
}
