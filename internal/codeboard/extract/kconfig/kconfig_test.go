package kconfig

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/cfamily"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
	"github.com/hyperspike/hagane/internal/codeboard/extract/makefile"
)

const ex = codegraph.ProvenanceExtracted

func TestKconfig(t *testing.T) {
	g := extracttest.RunAll(t, "testdata/kernel", Extractor{}, makefile.Extractor{}, cfamily.Extractor{})
	if len(g.Warnings) > 0 {
		t.Errorf("warnings: %v", g.Warnings)
	}
	g.WantNodes(t, map[string]string{
		"Kconfig::NET":                                     "config",
		"drivers/net/Kconfig::NET_FOO":                     "config",
		"drivers/net/Kconfig::NET_FOO_DEBUG":               "config",
		"drivers/net/Kconfig::NET_FOO_MODE":                "section", // a named choice
		"drivers/net/Kconfig::menu-network-device-support": "section",
		"drivers/net/Kconfig.extra::CRC32":                 "config",
		"arch/x86/Kconfig::CRC32":                          "config", // defined twice: two nodes
	})
	foo := g.Nodes["drivers/net/Kconfig::NET_FOO"]
	if foo.Signature != "config NET_FOO (tristate)" || foo.Summary != "Foo ethernet driver" || foo.QualifiedName != "CONFIG_NET_FOO" {
		t.Errorf("NET_FOO: %+v", foo)
	}
	if n := g.Nodes["drivers/net/Kconfig.extra::CRC32"]; n.Summary != "CRC32 functions." {
		t.Errorf("help summary %q", n.Summary)
	}
	if n := g.Nodes["drivers/net/Kconfig::NET_FOO_DEBUG"]; n.Summary != "Debugging for Foo" {
		t.Errorf("prompt summary %q", n.Summary)
	}
	g.WantEdges(t, map[string]string{
		// source (from the root) and rsource (beside the file); a path
		// with a variable is dropped.
		"Kconfig -imports-> drivers/net/Kconfig":                   ex,
		"Kconfig -imports-> arch/x86/Kconfig":                      ex,
		"drivers/net/Kconfig -imports-> drivers/net/Kconfig.extra": ex,
		// Sections contain their entries, nested.
		"drivers/net/Kconfig::menu-network-device-support -contains-> drivers/net/Kconfig::NET_FOO":      ex,
		"drivers/net/Kconfig::menu-network-device-support -contains-> drivers/net/Kconfig::NET_FOO_MODE": ex,
		"drivers/net/Kconfig::NET_FOO_MODE -contains-> drivers/net/Kconfig::NET_FOO_FAST":                ex,
		"drivers/net/Kconfig::menu-network-device-support -references-> Kconfig::NET":                    ex,
		// depends on, default and prompt conditions, enclosing if.
		"drivers/net/Kconfig::NET_FOO -references-> Kconfig::PCI":                       ex,
		"drivers/net/Kconfig::NET_FOO -references-> arch/x86/Kconfig::NET_LEGACY":       ex,
		"drivers/net/Kconfig::NET_FOO_DEBUG -references-> drivers/net/Kconfig::NET_FOO": ex,
		// select and imply configure every definition of the symbol.
		"drivers/net/Kconfig::NET_FOO -configures-> drivers/net/Kconfig.extra::CRC32": ex,
		"drivers/net/Kconfig::NET_FOO -configures-> arch/x86/Kconfig::CRC32":          ex,
		"drivers/net/Kconfig::NET_FOO -references-> Kconfig::NET":                     ex,
		// A defconfig, including `is not set`.
		"arch/x86/configs/x86_64_defconfig -configures-> drivers/net/Kconfig::NET_FOO":       ex,
		"arch/x86/configs/x86_64_defconfig -configures-> drivers/net/Kconfig::NET_FOO_DEBUG": ex,
		// Kbuild: the symbol, the objects' sources and a subdirectory.
		"drivers/net/Makefile -references-> drivers/net/Kconfig::NET_FOO":       ex,
		"drivers/net/Makefile -references-> drivers/net/Kconfig::NET_FOO_DEBUG": ex,
		"drivers/net/Makefile -references-> drivers/net/foo_main.c":             ex,
		"drivers/net/Makefile -references-> drivers/net/foo_hw.c":               ex,
		"drivers/net/Makefile -references-> drivers/net/debug/Makefile":         ex,
		"drivers/net/debug/Makefile -references-> drivers/net/debug/dbg.c":      ex,
		// C: #ifdef CONFIG_X and IS_ENABLED(CONFIG_X).
		"drivers/net/foo_main.c -references-> drivers/net/Kconfig::NET_FOO_DEBUG":          ex,
		"drivers/net/foo_main.c::foo_probe -references-> arch/x86/Kconfig::CRC32":          ex,
		"drivers/net/foo_main.c::foo_probe -references-> drivers/net/Kconfig.extra::CRC32": ex,
	})
	g.NoEdges(t,
		// y, m and quoted strings are not symbols; no self-references.
		"drivers/net/Kconfig::NET_FOO -references-> drivers/net/Kconfig::NET_FOO",
	)
}
