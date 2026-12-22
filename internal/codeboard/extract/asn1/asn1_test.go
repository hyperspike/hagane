package asn1_test

import (
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/asn1"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

const (
	ex  = codegraph.ProvenanceExtracted
	amb = codegraph.ProvenanceAmbiguous
)

func TestModules(t *testing.T) {
	g := extracttest.Run(t, asn1.Extractor{}, "testdata/specs")
	if len(g.Warnings) != 0 {
		t.Fatalf("warnings: %v", g.Warnings)
	}
	const (
		pkix = "pkix.asn::PKIX1Explicit88"
		algs = "algs.asn::AlgorithmInformation"
	)
	g.WantNodes(t, map[string]string{
		"pkix.asn":                           "file",
		"dictionary.asn":                     "file",
		pkix:                                 "module",
		algs:                                 "module",
		"old/algs.asn::AlgorithmInformation": "module",
		pkix + ".Certificate":                "type",
		pkix + ".Version":                    "type",
		pkix + ".v3":                         "value",
		pkix + ".ub-extensions":              "value",
		pkix + ".CurrentVersions":            "value_set",
		pkix + ".pkix-rsa":                   "value",
		pkix + ".Trailer":                    "type", // after the skipped macro
		algs + ".ALGORITHM":                  "class",
		algs + ".DIGEST-ALGORITHM":           "class", // an alias of a class
		algs + ".AlgorithmIdentifier":        "type",
		algs + ".id-sha256":                  "value",
		algs + ".rsa":                        "object",
		algs + ".sha256":                     "object", // governed by the alias
		algs + ".KnownAlgorithms":            "object_set",
		"old/algs.asn::AlgorithmInformation.ALGORITHM": "class", // TYPE-IDENTIFIER
		"kernel.asn1::RSAPubKey":                       "type",  // headerless
		"kernel.asn1::Modulus":                         "type",
	})
	for _, k := range []string{pkix + ".OBJECT-TYPE", pkix + ".TYPE", "dictionary.asn::VENDOR"} {
		if _, ok := g.Nodes[k]; ok {
			t.Errorf("unexpected node %s", k)
		}
	}
	g.WantEdges(t, map[string]string{
		"pkix.asn -contains-> " + pkix:                   ex,
		pkix + " -contains-> " + pkix + ".Certificate":   ex,
		"kernel.asn1 -contains-> kernel.asn1::RSAPubKey": ex,
		// IMPORTS: the OID picks one of two modules of the same name;
		// two modules named Common are ambiguous.
		pkix + " -imports-> " + algs:           ex,
		pkix + " -imports-> dup/a.asn::Common": amb,
		pkix + " -imports-> dup/b.asn::Common": amb,
		// Local and imported type references.
		pkix + ".Certificate -references-> " + pkix + ".TBSCertificate":      ex,
		pkix + ".Certificate -references-> " + algs + ".AlgorithmIdentifier": ex,
		pkix + ".Certificate -references-> " + algs + ".KnownAlgorithms":     ex,
		pkix + ".TBSCertificate -references-> " + pkix + ".Version":          ex,
		pkix + ".TBSCertificate -references-> " + pkix + ".Extension":        ex, // SEQUENCE OF
		pkix + ".TBSCertificate -references-> " + pkix + ".ub-extensions":    ex, // in a constraint
		pkix + ".TBSCertificate -references-> dup/a.asn::Common.Shared":      amb,
		pkix + ".TBSCertificate -references-> dup/b.asn::Common.Shared":      amb,
		pkix + ".v3 -references-> " + pkix + ".Version":                      ex,
		pkix + ".CurrentVersions -references-> " + pkix + ".v3":              ex,
		pkix + ".pkix-rsa -references-> " + algs + ".id-rsa":                 ex,
		// Classes, fields, parameters and objects.
		algs + ".DIGEST-ALGORITHM -references-> " + algs + ".ALGORITHM":    ex,
		algs + ".AlgorithmIdentifier -references-> " + algs + ".ALGORITHM": ex, // ALGORITHM.&id
		algs + ".id-sha256 -references-> " + algs + ".id-rsa":              ex,
		algs + ".rsa -references-> " + algs + ".ALGORITHM":                 ex,
		algs + ".rsa -references-> " + algs + ".RSAParams":                 ex,
		algs + ".rsa -references-> " + algs + ".id-rsa":                    ex,
		algs + ".KnownAlgorithms -references-> " + algs + ".rsa":           ex,
		algs + ".KnownAlgorithms -references-> " + algs + ".sha256":        ex,
		"kernel.asn1::RSAPubKey -references-> kernel.asn1::Modulus":        ex,
	})
	g.NoEdges(t,
		pkix+" -imports-> old/algs.asn::AlgorithmInformation",
		pkix+".Certificate -references-> old/algs.asn::AlgorithmInformation.AlgorithmIdentifier",
	)
	for k, e := range g.Edges {
		if e.Kind == "references" && g.NodeFile[e.Dst] == "pkix.asn" && g.Nodes[e.Dst].Kind == "module" {
			t.Errorf("reference to a module: %s", k)
		}
		if e.Dst == algs+".AlgorithmSet" || e.Src == pkix+".TBSCertificate" && g.Nodes[e.Dst].Name == "Missing" {
			t.Errorf("unexpected edge %s", k)
		}
	}

	mod := g.Nodes[pkix]
	if mod.Attrs["oid"] != "1.3.6.1.5.5.7.0.18" || mod.Attrs["tags"] != "EXPLICIT" || mod.Summary != "Certificates, after RFC 5280." {
		t.Errorf("module: %+v", mod)
	}
	if mod.StartLine != 2 || mod.EndLine != 69 {
		t.Errorf("module lines %d-%d", mod.StartLine, mod.EndLine)
	}
	cert := g.Nodes[pkix+".Certificate"]
	if cert.Signature != "Certificate ::= SEQUENCE" || cert.Summary != "The signed certificate. It spans two comment lines." ||
		cert.QualifiedName != "PKIX1Explicit88.Certificate" || cert.StartLine != 22 || cert.EndLine != 26 {
		t.Errorf("Certificate: %+v", cert)
	}
	if s := g.Nodes[algs+".AlgorithmIdentifier"].Signature; s != "AlgorithmIdentifier{ALGORITHM:AlgorithmSet} ::= SEQUENCE" {
		t.Errorf("parameterised signature %q", s)
	}
	if p := g.Nodes[algs+".AlgorithmIdentifier"].Attrs["parameters"]; !slices.Equal(p.([]string), []string{"AlgorithmSet"}) {
		t.Errorf("parameters %v", p)
	}
	if s := g.Nodes[algs+".ALGORITHM"].Summary; s != "An algorithm, identified by an OID, with optional parameters. Nested block comments are allowed." {
		t.Errorf("block comment summary %q", s)
	}
	if s := g.Nodes[pkix+".TBSCertificate"].Summary; s != "" {
		t.Errorf("TBSCertificate summary %q, want none", s)
	}
	if n := g.Nodes["dictionary.asn"]; n.EndLine != 3 || len(g.Files) != 7 {
		t.Errorf("dictionary %+v, %d files", n, len(g.Files))
	}
}
