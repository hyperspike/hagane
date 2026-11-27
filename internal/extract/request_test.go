package extract

import "testing"

func TestIsBaseURL(t *testing.T) {
	for expr, want := range map[string]bool{
		"appSubUrl": true, "window.config.appSubUrl": true, "BASE_URL": true, "settings.API_URL": true,
		"remoteServiceBaseUrl": true, "this.apiBaseAddress": true, "API": true, "origin": true, "BASE": true,
		"repoLink": false, "this.run.link": false, "id": false, "url": false, "getBase()": false,
	} {
		if got := IsBaseURL(expr); got != want {
			t.Errorf("IsBaseURL(%q) = %v, want %v", expr, got, want)
		}
	}
}

func TestRequestPath(t *testing.T) {
	for in, want := range map[string]string{
		"/api/pets/*":                "/api/pets/*",
		"https://host:8080/a/b?x=1":  "/a/b",
		"*/issues/*":                 "**/issues/*",
		"/pets/{petId}":              "/pets/*",
		"/v*.json":                   "",
		"*/*":                        "",
		"/":                          "/",
		"relative":                   "",
	} {
		if got := RequestPath(in); got != want {
			t.Errorf("RequestPath(%q) = %q, want %q", in, got, want)
		}
	}
}
