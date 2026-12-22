package cfg

import "testing"

func TestLoad(t *testing.T) {
	t.Setenv("APP_URL", "http://x")
	if Load().URL != "http://x" {
		t.Fatal("url")
	}
}
