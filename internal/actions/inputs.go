package actions

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A task's secrets and variables (S4 A4): its run's, the repo's over its
// org's, and its environment's over both once its deployment is approved
// (00125), for a trusted run only. Secrets are opened as the task is handed
// out, and the delivery audited by name; their values are kept, while the
// task runs, to mask its log.

// SecretAAD is what a secret is sealed under: its scope (an org's or a
// repo's id) and its name.
func SecretAAD(scope uuid.UUID, name string) string {
	return secrets.AAD("actions_secrets", "sealed", scope.String()+"/"+name)
}

// EnvironmentSecretAAD is what an environment's secret is sealed under:
// the environment's id and the secret's name.
func EnvironmentSecretAAD(env uuid.UUID, name string) string {
	return secrets.AAD("environment_inputs", "value", env.String()+"/"+name)
}

// minMask is the shortest secret value masked in logs: shorter ones would
// mask ordinary text (the runner masks every value anyway).
const minMask = 4

// maxMasks bounds the tasks whose masks are kept; past it they're dropped,
// and read again as needed.
const maxMasks = 4096

// inputs are task's secrets (opened) and variables; deliver audits the
// secrets' names and keeps their values for masking.
func (s *Service) inputs(ctx context.Context, r runner, task int64, deliver bool) (given, vars, passed map[string]string, err error) {
	rows, err := s.q().TaskInputs(ctx, db.TaskInputsParams{Runner: r.ID, Task: task})
	if err != nil {
		return nil, nil, nil, internal(ctx, "a task's secrets", err)
	}
	// A called workflow's job gets the secrets it was passed, by its own
	// names for them.
	js, err := s.q().TaskSecretNames(ctx, db.TaskSecretNamesParams{Runner: r.ID, Task: task})
	if err != nil {
		return nil, nil, nil, internal(ctx, "a task's secrets", err)
	}
	if err := json.Unmarshal(js, &passed); err != nil {
		return nil, nil, nil, internal(ctx, "a task's secrets", err)
	}
	given, vars = map[string]string{}, map[string]string{}
	var names, values []string
	for _, in := range rows {
		if in.Kind == "variable" {
			vars[in.Name] = in.Value
			continue
		}
		as := []string{in.Name}
		if passed != nil {
			as = as[:0]
			for alias, source := range passed {
				if source == in.Name {
					as = append(as, alias)
				}
			}
			if len(as) == 0 {
				continue
			}
		}
		aad := SecretAAD(in.Scope, in.Name)
		if in.Environment {
			aad = EnvironmentSecretAAD(in.Scope, in.Name)
		}
		v, err := s.seal.Open(ctx, in.Value, aad)
		if errors.Is(err, secrets.ErrNoStore) {
			continue // no secret store: secrets can't have been set
		}
		if err != nil {
			return nil, nil, nil, internal(ctx, "opening a secret", err)
		}
		for _, n := range as {
			given[n] = v
		}
		names = append(names, in.Name)
		values = append(values, maskValues(v)...)
	}
	sort.Strings(names)
	if deliver && len(names) > 0 {
		if err := s.q().ActionsDelivered(ctx, db.ActionsDeliveredParams{Runner: r.ID, Task: task, Names: names, Now: s.now()}); err != nil {
			return nil, nil, nil, internal(ctx, "auditing a task's secrets", err)
		}
	}
	s.keepMasks(task, values)
	return given, vars, passed, nil
}

// maskValues are what of a secret a log line is masked of: the value, and
// each of its lines (a multi-line secret is logged line by line).
func maskValues(v string) []string {
	var out []string
	for _, part := range append([]string{v}, strings.Split(v, "\n")...) {
		part = strings.TrimRight(part, "\r")
		if len(part) >= minMask {
			out = append(out, part)
		}
	}
	return out
}

func (s *Service) keepMasks(task int64, values []string) {
	// Longest first, so a value containing another is masked whole.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.masks) >= maxMasks {
		clear(s.masks)
	}
	s.masks[task] = values
}

func (s *Service) dropMasks(task int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.masks, task)
}

// masksOf are task's mask values, read again (not audited again) when this
// server didn't hand the task out or has dropped them.
func (s *Service) masksOf(ctx context.Context, r runner, task int64) ([]string, error) {
	s.mu.Lock()
	m, ok := s.masks[task]
	s.mu.Unlock()
	if ok {
		return m, nil
	}
	if _, _, _, err := s.inputs(ctx, r, task, false); err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) {
			return nil, err
		}
		return nil, internal(ctx, "a task's masks", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.masks[task], nil
}

func mask(line string, values []string) string {
	for _, v := range values {
		if strings.Contains(line, v) {
			line = strings.ReplaceAll(line, v, "***")
		}
	}
	return line
}
