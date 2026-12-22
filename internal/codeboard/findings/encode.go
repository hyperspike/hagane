package findings

// EncodeSARIF is runs as a SARIF 2.1.0 log that ParseSARIF reads back to
// the same runs (with "" as root: paths stay relative): how the client
// uploads its own analysers' findings to Hagane, whose upload takes SARIF.
func EncodeSARIF(runs []Run) map[string]any {
	out := make([]any, 0, len(runs))
	for _, r := range runs {
		seen := map[string]bool{}
		rules := []any{}
		results := make([]any, 0, len(r.Findings))
		for _, f := range r.Findings {
			if !seen[f.RuleID] {
				seen[f.RuleID] = true
				rules = append(rules, map[string]any{"id": f.RuleID})
			}
			region := map[string]any{}
			if f.StartLine > 0 {
				region["startLine"] = f.StartLine
			}
			if f.EndLine > 0 {
				region["endLine"] = f.EndLine
			}
			res := map[string]any{
				"ruleId": f.RuleID, "level": f.Level, "message": map[string]any{"text": f.Message},
				"locations": []any{map[string]any{"physicalLocation": map[string]any{
					"artifactLocation": map[string]any{"uri": f.Path}, "region": region}}},
				"properties": map[string]any{"codeboard-category": f.Category},
			}
			if f.Fingerprint != "" {
				res["partialFingerprints"] = map[string]any{"codeboard": f.Fingerprint}
			}
			if f.Suppressed {
				res["suppressions"] = []any{map[string]any{"kind": "inSource", "status": "accepted"}}
			}
			results = append(results, res)
		}
		driver := map[string]any{"name": r.Tool, "rules": rules}
		if r.Version != "" {
			driver["version"] = r.Version
		}
		out = append(out, map[string]any{"tool": map[string]any{"driver": driver}, "results": results})
	}
	return map[string]any{"version": "2.1.0", "$schema": "https://json.schemastore.org/sarif-2.1.0.json", "runs": out}
}
