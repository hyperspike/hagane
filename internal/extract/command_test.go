package extract

import (
	"reflect"
	"testing"
)

func TestCommandTargets(t *testing.T) {
	for line, want := range map[string][]CommandTarget{
		"./scripts/release.sh v1":                           {{CommandScript, "scripts/release.sh", ""}},
		"FOO=1 bash -e hack/gen.sh && echo ok":              {{CommandScript, "hack/gen.sh", ""}},
		"python3 tools/lint.py --fix":                       {{CommandScript, "tools/lint.py", ""}},
		"go build -o bin/x ./cmd/codeboard":                 {{CommandPackage, "cmd/codeboard", ""}},
		"go test ./internal/extract/...":                    {{CommandPackage, "internal/extract", ""}},
		"docker build -f deploy/Dockerfile .":               {{CommandDockerfile, "deploy/Dockerfile", "."}},
		"docker buildx build --file=x/Dockerfile.dev ..":    {{CommandDockerfile, "x/Dockerfile.dev", ".."}},
		"docker build -t app:dev --target web services/web": {{CommandDockerfile, "services/web/Dockerfile", "services/web"}},
		"podman build -f Containerfile":                     {{CommandDockerfile, "Containerfile", ""}},
		"docker build -t app $CTX":                          nil,
		"go test ./...":                                     nil,
		"sh -c 'echo hi'":                                   nil,
		"$(GO) run $(PKG)":                                  nil,
		"echo ./not-run.sh":                                 nil,
		"python -m pytest":                                  nil,
	} {
		if got := CommandTargets(line); !reflect.DeepEqual(got, want) {
			t.Errorf("CommandTargets(%q) = %v, want %v", line, got, want)
		}
	}
}
