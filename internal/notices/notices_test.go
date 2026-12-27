package notices

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNotices(t *testing.T) {
	t.Parallel()
	if !strings.Contains(Text, "github.com/jackc/pgx/v5") || !strings.Contains(Text, "Apache License") {
		t.Fatal("the notices miss what ships; run make notices")
	}
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/licences.txt", nil))
	if rec.Code != 200 || rec.Body.String() != Text || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("%d %q", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/licences.txt", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatal(rec.Code)
	}
}
