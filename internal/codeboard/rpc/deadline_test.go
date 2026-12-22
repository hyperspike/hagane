package rpc

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A call that outlasts the server's write timeout still delivers its
// response once setDeadline has extended the deadline.
func TestSetDeadlineOutlastsServerWriteTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		extend bool
		want   bool
	}{{"server timeout cuts the response", false, false}, {"extended deadline delivers it", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.extend {
					setDeadline(w, time.Now().Add(5*time.Second))
				}
				time.Sleep(300 * time.Millisecond)
				_, _ = io.WriteString(w, "committed")
			}))
			srv.Config.WriteTimeout = 100 * time.Millisecond
			srv.Start()
			defer srv.Close()

			resp, err := srv.Client().Get(srv.URL)
			got := err == nil
			if got {
				body, rerr := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				got = rerr == nil && string(body) == "committed"
			}
			if got != tc.want {
				t.Fatalf("response delivered = %v, want %v (err %v)", got, tc.want, err)
			}
		})
	}
}
