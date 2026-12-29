package detect

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Sigma (security-signals.md §4.1, §4.4): a rule is a subset of Sigma's
// correlation rules. Threshold is event_count, distinct value_count and
// sequence temporal_ordered; a limit is a correlation over the rule's
// base rule (its Match), with group-by and timespan. What Sigma has no
// place for goes in tags: hagane.response.<r> for the rule's response,
// and on a limit's correlation hagane.anonymous and
// hagane.limit_response.<r>. first_seen and travel rules, and sequences
// that start with a finding, have no Sigma form.
//
// The log source is product hagane, category signals. A signal's fields
// are class, outcome, principal_kind, and detail.<key>; the base rule's
// condition is one selection, or "1 of selection_*" when classes have
// details of their own, and "and not 1 of filter_*" for details a signal
// mustn't have.

var sigmaGroups = map[Group]string{GroupPrincipal: "principal", GroupCredential: "credential", GroupAddress: "source_ip",
	GroupRepo: "repo"}

var sigmaTypes = map[Kind]string{Threshold: "event_count", Distinct: "value_count", Sequence: "temporal_ordered"}

// ExportSigma is r as Sigma: its base rules, then a correlation per limit.
func ExportSigma(r *Rule) (string, error) {
	typ, ok := sigmaTypes[r.Kind]
	if !ok {
		return "", invalid("A %s rule has no Sigma form: Sigma's correlations are event_count, value_count and temporal_ordered.", r.Kind)
	}
	if r.AfterFinding != "" {
		return "", invalid("A sequence that starts with a finding has no Sigma form.")
	}
	base := []string{r.ID + "-events"}
	docs := []any{sigmaBase(r, base[0], r.Name, r.Match)}
	if r.Then != nil {
		base = append(base, r.ID+"-then")
		docs = append(docs, sigmaBase(r, base[1], r.Name+" (then)", *r.Then))
	}
	for i, l := range r.Limits {
		name := r.ID
		if i > 0 {
			name = fmt.Sprintf("%s-limit-%d", r.ID, i+1)
		}
		c := yaml.Node{Kind: yaml.MappingNode}
		add := func(k string, v any) {
			var n yaml.Node
			_ = n.Encode(v)
			c.Content = append(c.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &n)
		}
		add("title", r.Name)
		add("name", name)
		if i == 0 && r.Description != "" {
			add("description", r.Description)
		}
		add("status", "experimental")
		cond := map[string]any{"gte": l.Threshold}
		if r.Kind == Distinct {
			cond["field"] = r.Field
		}
		groupBy := []string{sigmaGroups[l.Group]}
		if l.By != "" {
			groupBy = append(groupBy, "detail."+l.By)
		}
		corr := yaml.Node{Kind: yaml.MappingNode}
		for _, kv := range []struct {
			k string
			v any
		}{{"type", typ}, {"rules", base}, {"group-by", groupBy}, {"timespan", sigmaSpan(l.Window)}, {"condition", cond}} {
			var n yaml.Node
			_ = n.Encode(kv.v)
			corr.Content = append(corr.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: kv.k}, &n)
		}
		c.Content = append(c.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "correlation"}, &corr)
		add("level", r.Severity)
		tags := []string{"hagane.response." + string(r.Response)}
		if l.Anonymous {
			tags = append(tags, "hagane.anonymous")
		}
		if l.Response != "" {
			tags = append(tags, "hagane.limit_response."+string(l.Response))
		}
		add("tags", tags)
		docs = append(docs, &c)
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	for _, d := range docs {
		if err := enc.Encode(d); err != nil {
			return "", err
		}
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func sigmaSpan(d time.Duration) string {
	s := int64(d / time.Second)
	switch {
	case s%86400 == 0:
		return strconv.FormatInt(s/86400, 10) + "d"
	case s%3600 == 0:
		return strconv.FormatInt(s/3600, 10) + "h"
	case s%60 == 0:
		return strconv.FormatInt(s/60, 10) + "m"
	}
	return strconv.FormatInt(s, 10) + "s"
}

// sigmaBase is m as a Sigma base rule.
func sigmaBase(r *Rule, name, title string, m Match) *yaml.Node {
	common := map[string]any{}
	if m.Outcome != "" {
		common["outcome"] = m.Outcome
	}
	if len(m.PrincipalKinds) > 0 {
		common["principal_kind"] = m.PrincipalKinds
	}
	for k, vs := range m.Detail {
		common["detail."+k] = vs
	}
	for k, v := range m.MinDetail {
		common["detail."+k+"|gte"] = v
	}
	if len(m.Tags) > 0 {
		common["detail.network_tags|contains"] = m.Tags
	}
	detection := yaml.Node{Kind: yaml.MappingNode}
	put := func(k string, v any) {
		var n yaml.Node
		_ = n.Encode(v)
		detection.Content = append(detection.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &n)
	}
	sel := func(classes []string, extra map[string][]string) map[string]any {
		s := maps.Clone(common)
		if len(classes) == 1 {
			s["class"] = classes[0]
		} else {
			s["class"] = classes
		}
		for k, vs := range extra {
			s["detail."+k] = vs
		}
		return s
	}
	cond := "selection"
	if len(m.ClassDetail) == 0 {
		put("selection", sel(m.Classes, nil))
	} else {
		cond = "1 of selection_*"
		var plain []string
		i := 0
		for _, c := range m.Classes {
			if extra, ok := m.ClassDetail[c]; ok {
				i++
				put(fmt.Sprintf("selection_%d", i), sel([]string{c}, extra))
			} else {
				plain = append(plain, c)
			}
		}
		if len(plain) > 0 {
			i++
			put(fmt.Sprintf("selection_%d", i), sel(plain, nil))
		}
	}
	keys := slices.Sorted(maps.Keys(m.NotDetail))
	for i, k := range keys {
		put(fmt.Sprintf("filter_%d", i+1), map[string]any{"detail." + k: m.NotDetail[k]})
	}
	if len(keys) > 0 {
		cond += " and not 1 of filter_*"
	}
	put("condition", cond)
	doc := yaml.Node{Kind: yaml.MappingNode}
	for _, kv := range []struct {
		k string
		v any
	}{{"title", title}, {"name", name}, {"status", "experimental"}, {"logsource", map[string]string{"product": "hagane", "category": "signals"}}} {
		var n yaml.Node
		_ = n.Encode(kv.v)
		doc.Content = append(doc.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: kv.k}, &n)
	}
	doc.Content = append(doc.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "detection"}, &detection)
	return &doc
}

// ImportSigma reads Sigma in the subset ExportSigma writes: an id (the
// first correlation's name) and a definition, for Compile to check.
// Anything outside the subset is refused, with all of what wasn't
// understood.
func ImportSigma(text string) (string, Definition, error) {
	var d Definition
	if len(text) > 64<<10 {
		return "", d, invalid("Sigma rules are at most 64 KiB.")
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	bases := map[string]map[string]any{}
	var corrs []map[string]any
	var problems []string
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", d, invalid("Not YAML: %v", err)
		}
		if doc == nil {
			continue
		}
		name, _ := doc["name"].(string)
		switch {
		case doc["correlation"] != nil:
			corrs = append(corrs, doc)
		case doc["detection"] != nil:
			if name == "" {
				problems = append(problems, "a base rule without a name (correlations refer to rules by name)")
				continue
			}
			bases[name] = doc
		default:
			problems = append(problems, "a document that is neither a rule with detection nor a correlation")
		}
	}
	if len(corrs) == 0 {
		problems = append(problems, "no correlation: Hagane's rules are Sigma correlations (event_count, value_count, temporal_ordered)")
		return "", d, sigmaRefused(problems)
	}
	first := corrs[0]
	id, _ := first["name"].(string)
	d.Name, _ = first["title"].(string)
	d.Description, _ = first["description"].(string)
	d.Severity, _ = first["level"].(string)
	if d.Severity == "informational" {
		d.Severity = Low
	}
	var typ, field string
	var rules []string
	for i, c := range corrs {
		corr, _ := c["correlation"].(map[string]any)
		t, _ := corr["type"].(string)
		rs := strs(corr["rules"])
		cond, _ := corr["condition"].(map[string]any)
		f, _ := cond["field"].(string)
		if i == 0 {
			typ, field, rules = t, f, rs
		} else if t != typ || f != field || !slices.Equal(rs, rules) {
			problems = append(problems, "correlations of one rule with different types, rules or fields")
			continue
		}
		for k := range corr {
			if !slices.Contains([]string{"type", "rules", "group-by", "timespan", "condition"}, k) {
				problems = append(problems, "correlation."+k)
			}
		}
		var l LimitDef
		gb := strs(corr["group-by"])
		if len(gb) != 1 {
			problems = append(problems, "a correlation's group-by must be one field: principal, credential, source_ip or repo")
		} else {
			for g, s := range sigmaGroups {
				if s == gb[0] {
					l.Group = g
				}
			}
			if l.Group == "" {
				problems = append(problems, "group-by "+gb[0])
			}
		}
		span, _ := corr["timespan"].(string)
		w, err := parseSpan(span)
		if err != nil {
			problems = append(problems, "timespan "+span)
		}
		l.WindowSeconds = int64(w / time.Second)
		for k, v := range cond {
			switch k {
			case "gte":
				n, ok := v.(int)
				if !ok {
					problems = append(problems, "condition gte must be a whole number")
				}
				l.Threshold = n
			case "gt":
				n, ok := v.(int)
				if !ok {
					problems = append(problems, "condition gt must be a whole number")
				}
				l.Threshold = n + 1
			case "field":
			default:
				problems = append(problems, "condition."+k+" (only gte, gt and field)")
			}
		}
		if typ == "temporal_ordered" && l.Threshold == 0 {
			l.Threshold = 1
		}
		for _, tag := range strs(c["tags"]) {
			switch {
			case strings.HasPrefix(tag, "hagane.response.") && i == 0:
				d.Response = Response(strings.TrimPrefix(tag, "hagane.response."))
			case tag == "hagane.anonymous":
				l.Anonymous = true
			case strings.HasPrefix(tag, "hagane.limit_response."):
				l.Response = Response(strings.TrimPrefix(tag, "hagane.limit_response."))
			}
		}
		d.Limits = append(d.Limits, l)
	}
	if d.Response == "" {
		d.Response = NotifyOnly
	}
	switch typ {
	case "event_count":
		d.Kind = Threshold
	case "value_count":
		d.Kind, d.Field = Distinct, field
	case "temporal_ordered":
		d.Kind = Sequence
	default:
		problems = append(problems, "correlation type "+typ+" (only event_count, value_count and temporal_ordered)")
	}
	want := 1
	if d.Kind == Sequence {
		want = 2
	}
	if len(rules) != want {
		problems = append(problems, fmt.Sprintf("a %s correlation over %d rules (Hagane's take %d)", typ, len(rules), want))
	} else {
		for i, name := range rules {
			b, ok := bases[name]
			if !ok {
				problems = append(problems, "the rule "+name+", which isn't in the document")
				continue
			}
			m, ps := sigmaMatch(b)
			problems = append(problems, ps...)
			if i == 0 {
				d.Match = m
			} else {
				d.Then = &m
			}
		}
	}
	if id == "" {
		problems = append(problems, "a correlation without a name, the rule's id")
	}
	if len(problems) > 0 {
		return "", d, sigmaRefused(problems)
	}
	return id, d, nil
}

func sigmaRefused(problems []string) error {
	slices.Sort(problems)
	return invalid("Outside the Sigma Hagane reads: %s.", strings.Join(slices.Compact(problems), "; "))
}

var spanRe = regexp.MustCompile(`^(\d+)([smhd])$`)

func parseSpan(s string) (time.Duration, error) {
	m := spanRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("timespan %q", s)
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	unit := map[string]time.Duration{"s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
	return time.Duration(n) * unit, nil
}

func strs(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, fmt.Sprint(e))
		}
		return out
	}
	return nil
}

// sigmaMatch reads a base rule's detection back into a Match.
func sigmaMatch(doc map[string]any) (MatchDef, []string) {
	var m MatchDef
	var problems []string
	ls, _ := doc["logsource"].(map[string]any)
	if ls["product"] != "hagane" {
		problems = append(problems, "logsource product other than hagane")
	}
	det, _ := doc["detection"].(map[string]any)
	cond, _ := det["condition"].(string)
	var sels, filters []string
	for k := range det {
		switch {
		case k == "condition":
		case k == "selection" || strings.HasPrefix(k, "selection_"):
			sels = append(sels, k)
		case k == "filter" || strings.HasPrefix(k, "filter_"):
			filters = append(filters, k)
		default:
			problems = append(problems, "detection."+k)
		}
	}
	sort.Strings(sels)
	sort.Strings(filters)
	selCond := "selection"
	if len(sels) != 1 || sels[0] != "selection" {
		selCond = "1 of selection_*"
	}
	wantCond := selCond
	if len(filters) > 0 {
		wantCond += " and not 1 of filter_*"
		if len(filters) == 1 && filters[0] == "filter" {
			wantCond = selCond + " and not filter"
		}
	}
	if strings.Join(strings.Fields(cond), " ") != wantCond {
		problems = append(problems, fmt.Sprintf("condition %q (Hagane reads %q)", cond, wantCond))
	}
	type sel struct {
		classes []string
		common  map[string]string // field → its value, as text, to compare
		detail  map[string][]string
	}
	var parsed []sel
	for _, name := range sels {
		body, _ := det[name].(map[string]any)
		s := sel{common: map[string]string{}, detail: map[string][]string{}}
		for k, v := range body {
			switch {
			case k == "class":
				s.classes = strs(v)
			case k == "outcome", k == "principal_kind", k == "detail.network_tags|contains", strings.HasSuffix(k, "|gte") && strings.HasPrefix(k, "detail."):
				s.common[k] = fmt.Sprint(v)
				switch {
				case k == "outcome":
					m.Outcome, _ = v.(string)
				case k == "principal_kind":
					m.PrincipalKinds = strs(v)
				case k == "detail.network_tags|contains":
					m.Tags = strs(v)
				default:
					f, ok := v.(float64)
					if n, isInt := v.(int); isInt {
						f, ok = float64(n), true
					}
					if !ok {
						problems = append(problems, k+" must be a number")
					}
					if m.MinDetail == nil {
						m.MinDetail = map[string]float64{}
					}
					m.MinDetail[strings.TrimSuffix(strings.TrimPrefix(k, "detail."), "|gte")] = f
				}
			case strings.HasPrefix(k, "detail.") && !strings.Contains(k, "|"):
				s.detail[strings.TrimPrefix(k, "detail.")] = strs(v)
			default:
				problems = append(problems, name+"."+k)
			}
		}
		if len(s.classes) == 0 {
			problems = append(problems, name+" without a class")
		}
		parsed = append(parsed, s)
	}
	if len(parsed) == 1 {
		m.Classes = parsed[0].classes
		if len(parsed[0].detail) > 0 {
			m.Detail = parsed[0].detail
		}
	} else if len(parsed) > 1 {
		// Details every selection has alike are the rule's; the rest are
		// their one class's.
		for i, s := range parsed {
			if !maps.Equal(s.common, parsed[0].common) {
				problems = append(problems, "selections that differ in outcome, principal_kind, tags or minimums")
			}
			m.Classes = append(m.Classes, s.classes...)
			if len(s.detail) == 0 {
				continue
			}
			if len(s.classes) != 1 {
				problems = append(problems, fmt.Sprintf("selection %d has details and several classes", i+1))
				continue
			}
			if m.ClassDetail == nil {
				m.ClassDetail = map[string]map[string][]string{}
			}
			m.ClassDetail[s.classes[0]] = s.detail
		}
	}
	for _, name := range filters {
		body, _ := det[name].(map[string]any)
		for k, v := range body {
			if !strings.HasPrefix(k, "detail.") || strings.Contains(k, "|") {
				problems = append(problems, name+"."+k)
				continue
			}
			if m.NotDetail == nil {
				m.NotDetail = map[string][]string{}
			}
			m.NotDetail[strings.TrimPrefix(k, "detail.")] = strs(v)
		}
		if len(body) > 1 && len(filters) > 1 {
			problems = append(problems, name+" with several fields (one each, so that any of them filters)")
		}
	}
	return m, problems
}
