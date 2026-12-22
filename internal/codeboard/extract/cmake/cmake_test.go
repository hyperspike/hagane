package cmake

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const ex = codegraph.ProvenanceExtracted

func TestCMake(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/repo", Extractor{}, cfamily.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"src/CMakeLists.txt::shop_core":       "target",
		"src/CMakeLists.txt::shop":            "target",
		"src/CMakeLists.txt::docs":            "target",
		"tests/CMakeLists.txt::cart_test":     "target",
		"cmake/Warnings.cmake::shop_warnings": "function",
		"cmake/helpers.cmake::shop_log":       "macro",
		"CMakeLists.txt::SHOP_TESTS":          "option",
		"CMakeLists.txt::SHOP_BACKEND":        "option",
	})
	for k, want := range map[string]string{
		"src/CMakeLists.txt::shop_core":       "The core library.",
		"CMakeLists.txt::SHOP_TESTS":          "Build the unit tests",
		"CMakeLists.txt::SHOP_BACKEND":        "Storage backend",
		"cmake/Warnings.cmake::shop_warnings": "Adds warning flags to a target.",
	} {
		if got := g.Nodes[k].Summary; got != want {
			t.Errorf("%s summary %q, want %q", k, got, want)
		}
	}
	if s := g.Nodes["src/CMakeLists.txt::shop_core"].Signature; s != "add_library(shop_core STATIC)" {
		t.Errorf("signature %q", s)
	}
	if _, ok := g.Nodes["src/CMakeLists.txt::Shop::core"]; ok {
		t.Error("an ALIAS is not a target")
	}
	g.WantEdges(t, map[string]string{
		// add_subdirectory, include by module path and by file.
		"CMakeLists.txt -imports-> src/CMakeLists.txt":   ex,
		"CMakeLists.txt -imports-> tests/CMakeLists.txt": ex,
		"CMakeLists.txt -imports-> cmake/Warnings.cmake": ex,
		"CMakeLists.txt -imports-> cmake/helpers.cmake":  ex,
		// Sources, through a variable, CMAKE_CURRENT_SOURCE_DIR and
		// target_sources: the link to C and C++.
		"src/CMakeLists.txt::shop_core -references-> src/cart.c":            ex,
		"src/CMakeLists.txt::shop_core -references-> src/item.c":            ex,
		"src/CMakeLists.txt::shop_core -references-> src/extra.c":           ex,
		"src/CMakeLists.txt::shop -references-> src/main.cpp":               ex,
		"tests/CMakeLists.txt::cart_test -references-> tests/cart_test.cpp": ex,
		"src/CMakeLists.txt::docs -references-> scripts/docs.sh":            ex,
		// target_link_libraries: through an ALIAS, and across directories;
		// external libraries are no edge.
		"src/CMakeLists.txt::shop -imports-> src/CMakeLists.txt::shop_core":        ex,
		"tests/CMakeLists.txt::cart_test -imports-> src/CMakeLists.txt::shop_core": ex,
		// Calls of functions and macros defined in included files.
		"src/CMakeLists.txt -calls-> cmake/Warnings.cmake::shop_warnings": ex,
		"src/CMakeLists.txt -calls-> cmake/helpers.cmake::shop_log":       ex,
		// Options in if() and compile definitions; configure_file.
		"CMakeLists.txt -references-> CMakeLists.txt::SHOP_TESTS":                  ex,
		"src/CMakeLists.txt::shop_core -references-> CMakeLists.txt::SHOP_BACKEND": ex,
		"CMakeLists.txt -references-> config.h.in":                                 ex,
		// Environment.
		"CMakeLists.txt -configures-> env:SHOP_MODE": ex,
		"CMakeLists.txt -references-> env:HOME_DIR":  ex,
	})
	g.NoEdges(t,
		"src/CMakeLists.txt::shop_core -references-> src/debug.c", // a generator expression
	)
}
