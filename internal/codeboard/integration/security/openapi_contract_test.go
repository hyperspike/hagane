package security

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
)

// The API contract (api/openapi.yaml) is written by hand, and the graph
// schemas mirror Go types from internal/codegraph. Every response the portal
// tests receive from the API is validated against it, so drift between the
// spec and the Go structs fails a test that names the operation.

// contractServer is the server URL the spec is rewritten to; requests are
// mapped onto it whatever the portal's base path and host.
const contractServer = "http://contract.test/portal/api/v1"

var contract struct {
	once   sync.Once
	doc    *openapi3.T
	router routers.Router
	err    error
}

func loadContract() (*openapi3.T, routers.Router, error) {
	contract.once.Do(func() {
		loader := openapi3.NewLoader()
		doc, err := loader.LoadFromFile("../../portal/api/openapi.yaml")
		if err != nil {
			contract.err = err
			return
		}
		if err := doc.Validate(context.Background()); err != nil {
			contract.err = err
			return
		}
		doc.Servers = openapi3.Servers{{URL: contractServer}}
		// GRAPH_REPORT.md is text; kin-openapi has no decoder for it.
		openapi3filter.RegisterBodyDecoder("text/markdown", openapi3filter.PlainBodyDecoder)
		// The activity stream is Server-Sent Events: the body is text, and
		// each event's JSON is checked against its schema by
		// validateEventStream.
		openapi3filter.RegisterBodyDecoder("text/event-stream", openapi3filter.PlainBodyDecoder)
		contract.doc = doc
		contract.router, contract.err = gorillamux.NewRouter(doc)
	})
	return contract.doc, contract.router, contract.err
}

// validateContract checks one API response; rel is the path below
// <base>/api/v1.
func validateContract(t *testing.T, req *http.Request, rel string, status int, hdr http.Header, body []byte) {
	t.Helper()
	if err := contractError(req.Method, rel, req.URL.RawQuery, status, hdr, body); err != nil {
		t.Errorf("contract: %v\nbody: %s", err, clipBody(string(bytes.TrimSpace(body))))
	}
}

// contractError reports how a response departs from the spec.
func contractError(method, rel, rawQuery string, status int, hdr http.Header, body []byte) error {
	doc, router, err := loadContract()
	if err != nil {
		return fmt.Errorf("load api/openapi.yaml: %w", err)
	}
	u := contractServer + rel
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	vr, err := http.NewRequest(method, u, nil)
	if err != nil {
		return fmt.Errorf("cannot map %s %s: %w", method, rel, err)
	}
	route, params, err := router.FindRoute(vr)
	if err != nil {
		// No operation: the API must answer with its Error schema.
		if !strings.HasPrefix(hdr.Get("Content-Type"), "application/json") {
			return fmt.Errorf("%s %s (no operation): %d with Content-Type %q, want an Error", method, rel, status, hdr.Get("Content-Type"))
		}
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			return fmt.Errorf("%s %s (no operation): body is not JSON: %w", method, rel, err)
		}
		if err := doc.Components.Schemas["Error"].Value.VisitJSON(v, openapi3.MultiErrors()); err != nil {
			return fmt.Errorf("%s %s (no operation) %d: not an Error: %w", method, rel, status, err)
		}
		return nil
	}
	opts := &openapi3filter.Options{MultiError: true, IncludeResponseStatus: true}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: vr, PathParams: params, Route: route, Options: opts},
		Status:                 status,
		Header:                 hdr,
		Options:                opts,
	}
	in.SetBodyBytes(body)
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		return fmt.Errorf("%s %s (operation %s) %d does not match api/openapi.yaml: %w", method, rel, route.Operation.OperationID, status, err)
	}
	return nil
}

// TestOpenAPIContractLoads: the spec parses, validates, and names every
// operation the portal serves.
func TestOpenAPIContractLoads(t *testing.T) {
	doc, _, err := loadContract()
	if err != nil {
		t.Fatal(err)
	}
	ops := 0
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			ops++
			if op.OperationID == "" {
				t.Errorf("%s %s has no operationId", method, path)
			}
			if op.Responses.Default() == nil {
				t.Errorf("%s %s declares no default (Error) response", method, path)
			}
		}
	}
	if ops < 30 {
		t.Errorf("only %d operations in the spec", ops)
	}
}

// TestOpenAPIContractCatchesDrift: the validator really rejects responses
// that depart from the spec, so a passing suite means something.
func TestOpenAPIContractCatchesDrift(t *testing.T) {
	js := http.Header{"Content-Type": {"application/json"}}
	good := `{"principal":{"id":"` + uuid.NewString() + `","kind":"human","display_name":"x"},"auth_method":"session","base_path":"/portal"}`
	if err := contractError(http.MethodGet, "/session", "", 200, js, []byte(good)); err != nil {
		t.Fatalf("a valid session rejected: %v", err)
	}
	for name, c := range map[string]struct {
		method, rel string
		status      int
		hdr         http.Header
		body        string
	}{
		"missing required field": {"GET", "/session", 200, js, `{"auth_method":"session","base_path":""}`},
		"wrong enum":             {"GET", "/session", 200, js, strings.Replace(good, `"session"`, `"cookie"`, 1)},
		"wrong type":             {"GET", "/scopes", 200, js, `{"scopes":"none"}`},
		"bad uuid":               {"GET", "/memories/" + uuid.NewString(), 404, js, `{"error":"not_found","message":"x","request_id":"r","candidates":[{"key":1}]}`},
		"unknown error code":     {"GET", "/session", 401, js, `{"error":"nope","message":"x"}`},
		"html error":             {"GET", "/nope", 404, http.Header{"Content-Type": {"text/html"}}, `<p>no</p>`},
		"wrong media type":       {"GET", "/session", 200, http.Header{"Content-Type": {"text/html"}}, good},
	} {
		if err := contractError(c.method, c.rel, "", c.status, c.hdr, []byte(c.body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// eventSchemas names the schema of each activity stream event's data
// (api/openapi.yaml, streamActivity).
var eventSchemas = map[string]string{
	"delivery":  "SignalDelivery",
	"agents":    "AgentList",
	"heartbeat": "StreamHeartbeat",
	"end":       "StreamEnd",
}

// eventStreamError checks a Server-Sent Events body: only the fields the
// stream uses, known events, one line of JSON data each that matches the
// event's schema, numeric ids, and nothing after an end event.
func eventStreamError(body string) error {
	doc, _, err := loadContract()
	if err != nil {
		return err
	}
	ended := false
	for i, block := range strings.Split(body, "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		if ended {
			return fmt.Errorf("event %d after end: %q", i, block)
		}
		var name, data string
		for _, line := range strings.Split(block, "\n") {
			field, value, _ := strings.Cut(line, ": ")
			switch field {
			case "retry":
			case "event":
				name = value
			case "id":
				if _, err := strconv.ParseInt(value, 10, 64); err != nil {
					return fmt.Errorf("event %d: id %q is not a seq", i, value)
				}
			case "data":
				if data != "" {
					return fmt.Errorf("event %d: more than one data line", i)
				}
				data = value
			default:
				return fmt.Errorf("event %d: unexpected line %q", i, line)
			}
		}
		if name == "" {
			if data != "" {
				return fmt.Errorf("event %d: data without an event name", i)
			}
			continue
		}
		schema, ok := eventSchemas[name]
		if !ok {
			return fmt.Errorf("event %d: unknown event %q", i, name)
		}
		var v any
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			return fmt.Errorf("event %d (%s): data is not JSON: %w", i, name, err)
		}
		if err := doc.Components.Schemas[schema].Value.VisitJSON(v, openapi3.MultiErrors()); err != nil {
			return fmt.Errorf("event %d (%s) does not match %s: %w", i, name, schema, err)
		}
		ended = name == "end"
	}
	return nil
}

// TestEventStreamContractCatchesDrift: the stream checker rejects what
// the spec does not allow.
func TestEventStreamContractCatchesDrift(t *testing.T) {
	good := "retry: 5000\n\nevent: heartbeat\ndata: {\"at\":\"2026-01-01T00:00:00Z\"}\n\nevent: end\ndata: {\"reason\":\"lifetime\"}\n\n"
	if err := eventStreamError(good); err != nil {
		t.Fatalf("a valid stream rejected: %v", err)
	}
	for name, body := range map[string]string{
		"unknown event":    "event: subject\ndata: {}\n\n",
		"bad end reason":   "event: end\ndata: {\"reason\":\"bored\"}\n\n",
		"missing field":    "event: delivery\ndata: {\"seq\":1}\n\n",
		"not json":         "event: heartbeat\ndata: hello\n\n",
		"text id":          "event: heartbeat\nid: x\ndata: {\"at\":\"2026-01-01T00:00:00Z\"}\n\n",
		"event after end":  "event: end\ndata: {\"reason\":\"session\"}\n\nevent: heartbeat\ndata: {\"at\":\"2026-01-01T00:00:00Z\"}\n\n",
		"two data lines":   "event: heartbeat\ndata: {}\ndata: {}\n\n",
		"unexpected field": "event: heartbeat\nsubject: x\ndata: {\"at\":\"2026-01-01T00:00:00Z\"}\n\n",
	} {
		if err := eventStreamError(body); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
