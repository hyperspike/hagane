package golang

import (
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

func TestExtractViper(t *testing.T) {
	g := extracttest.Run(t, Extractor{}, "testdata/viper")
	ex, inf := codegraph.ProvenanceExtracted, codegraph.ProvenanceInferred
	g.WantEdges(t, map[string]string{
		// Package-level getters, with a literal and a named constant.
		"config::CRLRefresh -references-> cfg:vault.crl_refresh": ex,
		"config::Addr -references-> cfg:vault.addr":              ex,
		// SetDefault configures; BindEnv reads and names the variable.
		"config::Init -configures-> cfg:vault.crl_refresh": ex,
		"config::Init -references-> cfg:db.url":            ex,
		"config::Init -references-> env:DATABASE_URL":      ex,
		// A *viper.Viper field, a Sub through a local, a wrapper and a
		// function returning a viper.
		"config::Conf.Log -references-> cfg:log-format":  ex,
		"config::Conf.Log -references-> cfg:log":         ex,
		"config::Conf.Log -references-> cfg:log.level":   ex,
		"config::Timeout -references-> cfg:http.timeout": ex,
		"config::Port -references-> cfg:http.port":       ex,
		// AutomaticEnv with the prefix and replacer.
		"config::CRLRefresh -references-> env:VOUCHER_VAULT_CRL_REFRESH": inf,
		"config::Conf.Log -references-> env:VOUCHER_LOG_FORMAT":          inf,
		"config::Conf.Log -references-> env:VOUCHER_LOG_LEVEL":           inf,
		"config::DBURL -references-> env:DATABASE_URL":                   inf,
		"config::DBURL -references-> env:VOUCHER_DB_URL":                 inf,
	})
	g.NoEdges(t,
		// A flag set's GetString is not viper's.
		"cmd::main -references-> cfg:vault.addr",
		// Sub reads no variable, and the wrapper's own read names no key.
		"config::Conf.Log -references-> env:VOUCHER_LOG",
		"config::dur -references-> cfg:key",
	)
	if n, f := g.Nodes[extract.ConfigKey("Vault.CRL_Refresh")], g.NodeFile["cfg:vault.crl_refresh"]; n.Kind != extract.ConfigKind ||
		f != extract.ConfigPath {
		t.Errorf("key node %+v in %s", n, f)
	}
}
