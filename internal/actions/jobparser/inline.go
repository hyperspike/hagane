// Copyright 2026 The Hagane Authors. MIT, as the rest of this package.

package jobparser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"gitea.com/gitea/runner/act/exprparser"
	"gitea.com/gitea/runner/act/model"
	"github.com/rhysd/actionlint"
	"go.yaml.in/yaml/v4"
)

// InlineInputs writes a called workflow's inputs into its expressions:
// inputs.name becomes the value, as a literal, and any other use of the
// inputs context an object holding them all. Runners each learn a called
// job's inputs their own way; this way they needn't.
//
// A value only ever goes in as an expression literal, so it can't end the
// expression it's in or add one.
func InlineInputs(content []byte, inputs map[string]any) ([]byte, error) {
	doc, err := resolveYamlAliases(content)
	if err != nil {
		return nil, fmt.Errorf("resolve aliases: %w", err)
	}
	if err := inlineNode(doc, inputs, false); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// inlineNode rewrites n's scalars; bare says n is an if:, an expression
// with or without ${{ }}.
func inlineNode(n *yaml.Node, inputs map[string]any, bare bool) error {
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag != "" && n.Tag != "!!str" || !strings.Contains(strings.ToLower(n.Value), "inputs") {
			return nil
		}
		v, err := inlineString(n.Value, inputs, bare)
		if err != nil {
			return err
		}
		n.Value = v
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := inlineNode(n.Content[i+1], inputs, n.Content[i].Value == "if"); err != nil {
				return err
			}
		}
	default:
		for _, c := range n.Content {
			if err := inlineNode(c, inputs, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func inlineString(s string, inputs map[string]any, bare bool) (string, error) {
	if bare && !strings.Contains(s, "${{") {
		if e, err := inlineExpr(s, inputs); err == nil {
			return e, nil
		}
		return s, nil // a variable that happens to be named if, or a mistake its runner reports
	}
	parts, err := splitSubExpressions(s)
	if err != nil {
		return "", fmt.Errorf("%q: %w", s, err)
	}
	var b strings.Builder
	for _, p := range parts {
		if !p.isExpr {
			b.WriteString(p.text)
			continue
		}
		e, err := inlineExpr(p.text, inputs)
		if err != nil {
			return "", err
		}
		b.WriteString("${{ " + e + " }}")
	}
	return b.String(), nil
}

// inlineExpr replaces the inputs context in one expression.
func inlineExpr(e string, inputs map[string]any) (string, error) {
	toks, _, lerr := actionlint.LexExpression(e + "}}")
	if lerr != nil {
		return "", fmt.Errorf("expression %q: %s", e, lerr.Message)
	}
	var b strings.Builder
	at := 0
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.Kind != actionlint.TokenKindIdent || !strings.EqualFold(t.Value, "inputs") ||
			i > 0 && toks[i-1].Kind == actionlint.TokenKindDot {
			continue
		}
		b.WriteString(e[at:t.Offset])
		at = t.Offset + len(t.Value)
		if i+2 < len(toks) && toks[i+1].Kind == actionlint.TokenKindDot && toks[i+2].Kind == actionlint.TokenKindIdent {
			var v any
			for k, x := range inputs {
				if strings.EqualFold(k, toks[i+2].Value) {
					v = x
				}
			}
			lit, err := exprLiteral(v)
			if err != nil {
				return "", err
			}
			b.WriteString(lit)
			at = toks[i+2].Offset + len(toks[i+2].Value)
			i += 2
			continue
		}
		if inputs == nil {
			inputs = map[string]any{}
		}
		lit, err := exprJSON(inputs)
		if err != nil {
			return "", err
		}
		b.WriteString(lit)
	}
	b.WriteString(e[at:])
	return b.String(), nil
}

// exprLiteral is v as an expression.
func exprLiteral(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "''", nil // an input not given and with no default is empty
	case bool:
		return strconv.FormatBool(x), nil
	case string:
		if !strings.ContainsAny(x, "{}'") {
			return "'" + x + "'", nil
		}
	}
	return exprJSON(v)
}

// exprJSON is v through fromJSON, its braces and quotes escaped where
// they'd mean anything to an expression's or a template's scanner.
func exprJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	var b strings.Builder
	inString, esc := false, false
	for _, c := range strings.TrimSpace(buf.String()) {
		switch {
		case esc:
			esc = false
		case inString && c == '\\':
			esc = true
		case c == '"':
			inString = !inString
		case inString && (c == '{' || c == '}' || c == '\''):
			fmt.Fprintf(&b, `\u%04x`, c)
			continue
		case !inString && c == '}':
			b.WriteByte(' ') // never "}}"
		}
		b.WriteRune(c)
	}
	return "fromJSON('" + b.String() + "')", nil
}

// EvaluateIf says whether a job's if: lets it run, with GitHub's rule that
// one which doesn't call a status function also needs its needs to have
// succeeded.
func EvaluateIf(expr, jobID string, job *Job, gitCtx map[string]any, results map[string]*JobResult, vars map[string]string,
	inputs map[string]any) (bool, error) {
	matrix, actJob, err := jobMatrix(job)
	if err != nil {
		return false, err
	}
	expr = strings.TrimSpace(expr)
	if in, ok := strings.CutPrefix(expr, "${{"); ok && indexExprEnd(in) == len(in)-2 {
		expr = strings.TrimSpace(in[:len(in)-2])
	}
	v, err := NewInterpeter(jobID, actJob, matrix, toGitContext(gitCtx), results, vars, inputs).
		Evaluate(expr, exprparser.DefaultStatusCheckSuccess)
	if err != nil {
		return false, fmt.Errorf("if: %w", err)
	}
	return exprparser.IsTruthy(v), nil
}

// jobMatrix is the one combination a split job has.
func jobMatrix(job *Job) (map[string]any, *model.Job, error) {
	j := &model.Job{Strategy: &model.Strategy{FailFastString: job.Strategy.FailFastString,
		MaxParallelString: job.Strategy.MaxParallelString, RawMatrix: job.Strategy.RawMatrix}}
	ms, err := j.GetMatrixes()
	if err != nil {
		return nil, nil, err
	}
	if len(ms) == 0 {
		return nil, j, nil
	}
	return ms[0], j, nil
}

// ReadSingle reads a workflow Parse split and Marshal wrote.
func ReadSingle(payload []byte) (*SingleWorkflow, error) {
	w := &SingleWorkflow{}
	if err := yaml.Unmarshal(payload, w); err != nil {
		return nil, err
	}
	return w, nil
}
