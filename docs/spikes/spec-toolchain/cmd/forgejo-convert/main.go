// Command forgejo-convert converts Forgejo's Swagger 2.0 API description to
// OpenAPI 3.0 and reports what the conversion produced. It is the first step
// of the spec-toolchain spike: the converted spec is a reference to redesign
// from, domain by domain, not the forge's spec.
//
//	go run ./cmd/forgejo-convert -in forgejo-v17-swagger.json -out forgejo-v17-openapi3.json
//
// The input is Forgejo's templates/swagger/v1_json.tmpl with its two template
// placeholders ({{AppVer}}, {{AppSubUrl}}) replaced.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
)

func main() {
	in := flag.String("in", "", "Swagger 2.0 JSON")
	out := flag.String("out", "", "OpenAPI 3.0 JSON to write")
	flag.Parse()
	if err := run(*in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "forgejo-convert:", err)
		os.Exit(1)
	}
}

func run(in, out string) error {
	raw, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	var v2 openapi2.T
	if err := json.Unmarshal(raw, &v2); err != nil {
		return fmt.Errorf("parse swagger: %w", err)
	}
	v3, err := openapi2conv.ToV3(&v2)
	if err != nil {
		return fmt.Errorf("convert: %w", err)
	}

	ops, noID, formOps, noSuccessSchema := 0, 0, 0, 0
	tags := map[string]int{}
	for _, item := range v3.Paths.Map() {
		for _, op := range item.Operations() {
			ops++
			if op.OperationID == "" {
				noID++
			}
			if op.RequestBody != nil && op.RequestBody.Value != nil {
				for ct := range op.RequestBody.Value.Content {
					if strings.HasPrefix(ct, "multipart/") || ct == "application/x-www-form-urlencoded" {
						formOps++
					}
				}
			}
			for code, resp := range op.Responses.Map() {
				if strings.HasPrefix(code, "2") && resp.Value != nil && len(resp.Value.Content) == 0 &&
					code != "204" {
					noSuccessSchema++
				}
			}
			for _, t := range op.Tags {
				tags[t]++
			}
		}
	}

	// Validate as OpenAPI 3.0 (kin-openapi's own validator).
	loader := openapi3.NewLoader()
	b, err := json.MarshalIndent(v3, "", "  ")
	if err != nil {
		return err
	}
	doc, err := loader.LoadFromData(b)
	if err != nil {
		return fmt.Errorf("reload: %w", err)
	}
	verr := doc.Validate(context.Background())

	fmt.Printf("paths: %d, operations: %d, schemas: %d\n", len(v3.Paths.Map()), ops,
		len(v3.Components.Schemas))
	fmt.Printf("operations without operationId: %d\n", noID)
	fmt.Printf("operations with form or multipart bodies: %d\n", formOps)
	fmt.Printf("2xx responses (not 204) without a body schema: %d\n", noSuccessSchema)
	names := make([]string, 0, len(tags))
	for t := range tags {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		fmt.Printf("  tag %-14s %d\n", t, tags[t])
	}
	if verr != nil {
		fmt.Printf("validation: %v\n", verr)
	} else {
		fmt.Println("validation: ok")
	}
	if out != "" {
		return os.WriteFile(out, b, 0o644)
	}
	return nil
}
