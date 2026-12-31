package server_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/hyperspike/hagane/internal/api"
)

// conformance checks every response the tests provoke against the spec.
// Handlers return problems as errors rather than as the per-operation typed
// responses, so nothing at compile time ties a handler's statuses to the
// spec; this does it at test time instead:
//
//   - the status is declared on the operation, or is one the shared
//     ErrorResponse (the operation's default) lists in x-statuses;
//   - the body and headers validate against that response's schema.
type conformance struct {
	router  routers.Router
	allowed []int // x-statuses of the shared default response
	mu      sync.Mutex
	errs    []string
}

// The audit export's JSON lines, and the forge's armored OpenPGP keys,
// are to the validator a string.
func init() {
	openapi3filter.RegisterBodyDecoder("application/x-ndjson", openapi3filter.PlainBodyDecoder)
	openapi3filter.RegisterBodyDecoder("application/pgp-keys", openapi3filter.PlainBodyDecoder)
}

// specRouter is the spec's router and the shared default response's
// x-statuses, made once per test binary: decoding the spec is most of
// what a small test allocates (about a gigabyte), and nothing changes
// either after it's made.
var specRouter = sync.OnceValues(func() (*conformance, error) {
	spec, err := api.GetSwagger()
	if err != nil {
		return nil, err
	}
	// Match any host; the two mounts are the spec's two servers.
	spec.Servers = openapi3.Servers{{URL: "/api/v1"}, {URL: "/api/ui"}}
	router, err := gorillamux.NewRouter(spec)
	if err != nil {
		return nil, err
	}
	c := &conformance{router: router}
	for _, v := range spec.Components.Responses["ErrorResponse"].Value.Extensions["x-statuses"].([]any) {
		c.allowed = append(c.allowed, int(v.(float64)))
	}
	return c, nil
})

func newConformance(t *testing.T) *conformance {
	t.Helper()
	shared, err := specRouter()
	if err != nil {
		t.Fatal(err)
	}
	c := &conformance{router: shared.router, allowed: shared.allowed}
	t.Cleanup(func() {
		for _, e := range c.errs {
			t.Error("spec conformance: " + e)
		}
	})
	return c
}

func (c *conformance) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A followed log or chat streams for as long as it's followed: unrecorded.
		if strings.HasSuffix(r.URL.Path, "/logs/stream") || strings.HasSuffix(r.URL.Path, "/chat/stream") || r.URL.Path == "/api/ui/sync" {
			next.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		c.check(r, rec)
	})
}

func (c *conformance) check(r *http.Request, rec *httptest.ResponseRecorder) {
	fail := func(f string, a ...any) {
		c.mu.Lock()
		c.errs = append(c.errs, fmt.Sprintf("%s %s -> %d: ", r.Method, r.URL.Path, rec.Code)+fmt.Sprintf(f, a...))
		c.mu.Unlock()
	}
	// Requests the validator or CrossOriginProtection reject before routing
	// are checked by their own tests.
	route, params, err := c.router.FindRoute(r)
	if err != nil {
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
			fail("no route in the spec: %v", err)
		}
		return
	}
	op := route.Operation
	if op.Responses.Status(rec.Code) == nil {
		if op.Responses.Default() == nil || !slices.Contains(c.allowed, rec.Code) {
			fail("status not declared by %s (declared: %s)", op.OperationID, declared(op))
			return
		}
	}
	in := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request: r, PathParams: params, Route: route,
			Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
		},
		Status:  rec.Code,
		Header:  rec.Header(),
		Body:    io.NopCloser(bytes.NewReader(rec.Body.Bytes())),
		Options: &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	}
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		fail("%s: %v", op.OperationID, err)
	}
}

func declared(op *openapi3.Operation) string {
	var codes []string
	for k := range op.Responses.Map() {
		codes = append(codes, k)
	}
	slices.Sort(codes)
	return strings.Join(codes, ",")
}
