# Decision: monitors in impact queries

Status: accepted, 2026-11-27. Code: `internal/codegraph/monitors.go`,
`internal/codegraph/query.go` (`Affected`), `internal/codegraph/impact.go`,
`internal/extract/metrictests.go`. Queries: `CodeMonitorEdgesFrom`,
`CodeMonitorEdgesTo`. MCP tools: `graph_affected`, `graph_impact`.

## Problem

Alerts, recording rules and dashboard panels reach code only through
metrics (`docs/decisions/extraction-coverage.md`, "Metrics"). Code
`defines` a metric, and a rule or panel `references` it. Neither link is
a dependency chain from code to alert:

- `graph_affected` on an alert or a metric listed no tests and no code.
  `defines` is not a dependency kind, so the walk back from the metric
  stopped at the alert.
- Nothing told a change to a route or a counter which alerts watch what
  it records. `graph_path` joined one test and one alert, if both were
  named.
- The tests listed for the code recording a metric were mostly
  incidental. On this repository, 70 tests reach `Metrics.httpRequests`,
  nearly all because they start the server. One,
  `TestTelemetrySampleWorkload`, checks the metric, and nothing marked it.

## Decision

- **Tests asserting on a metric reference it.** A string literal in a
  test case naming a defined metric, or one of its derived series, gives
  a `references` edge from the test to the metric. The name must be a
  whole word of at least 8 characters with an `_` or `:`.
- **Metric sources.** For a metric, alert, recording rule or panel,
  `graph_affected` returns `metric_sources`: the code defining the
  metrics it watches. Recording rules are followed back to the series
  they read, at most 4 deep. Tests are looked for from the node, its
  metrics and those sources, nearest first. Tests asserting on the
  metric are one hop from it, so they come first.
- **Monitors.** `graph_affected` and `graph_impact` return `monitors`:
  the alerts, recording rules and panels on metrics that the node, or the
  changed declarations, record. Each monitor lists those metrics. A node
  records a metric when:
  - it is the metric, or defines it;
  - a test references it; or
  - something it depends on defines it, within 3 dependency hops (a
    route, its middleware, the field holding the counter).

  A recording rule on a recorded metric makes its own series recorded,
  so alerts on that series are listed too. Alerts come first, then
  recording rules, then panels; at most 50 are listed. Each hop expands
  at most 2,000 nodes.
- **Access:** the two queries read `code_edges` joined to `code_nodes`
  in the caller's transaction, so row-level security applies
  (`TestCodeGraphPathEdgesFollowScopeAccess`).

## Measured

On this repository:

- `graph_affected` on `CodeboardHighErrorRate` lists
  `Metrics.httpRequests` as its source, and
  `TestTelemetrySampleWorkload` as its first test.
- The route `GET /m/{id}` and a change to `internal/telemetry/metrics.go`
  list the alert among their monitors. `codegraph.validate`, which
  records nothing, has no monitors.
- `cmd/codeboard::serve` and `telemetry.New` reach 8 of the alerts (each
  listed twice in this test run, which also extracted a rendered copy of
  the chart under the ignored `bin/`). `server.New` reaches 3.
- Each query took 40 to 140 ms.

## Not done

- Ranking monitors by how directly the node records the metric. A
  function that builds every metric (`telemetry.New`) is listed with all
  of them, which is true but broad.
- Assertions through constants (`const name = "x_total"` in a test
  helper) and metric names built at runtime.
- Exporters' metrics. Metrics that the corpus does not define have no
  node, so alerts on them are not linked.
