package extract

import (
	"reflect"
	"testing"
)

func TestCommandTargets(t *testing.T) {
	for line, want := range map[string][]CommandTarget{
		"./scripts/release.sh v1":                           {{CommandScript, "scripts/release.sh", "", nil}},
		"FOO=1 bash -e hack/gen.sh && echo ok":              {{CommandScript, "hack/gen.sh", "", nil}},
		"python3 tools/lint.py --fix":                       {{CommandScript, "tools/lint.py", "", nil}},
		"go build -o bin/x ./cmd/codeboard":                 {{CommandPackage, "cmd/codeboard", "", nil}},
		"go test ./internal/extract/...":                    {{CommandPackage, "internal/extract", "", nil}},
		"docker build -f deploy/Dockerfile .":               {{CommandDockerfile, "deploy/Dockerfile", ".", nil}},
		"docker buildx build --file=x/Dockerfile.dev ..":    {{CommandDockerfile, "x/Dockerfile.dev", "..", nil}},
		"docker build -t app:dev --target web services/web": {{CommandDockerfile, "services/web/Dockerfile", "services/web", []string{"app:dev"}}},
		"docker build --tag=ghcr.io/o/api:1 -t $(IMG) -f api/Dockerfile api": {{CommandDockerfile, "api/Dockerfile", "api",
			[]string{"ghcr.io/o/api:1"}}},
		"podman build -f Containerfile": {{CommandDockerfile, "Containerfile", "", nil}},
		"docker build -t app $CTX":      nil,
		"go test ./...":                 nil,
		"sh -c 'echo hi'":               nil,
		"$(GO) run $(PKG)":              nil,
		"echo ./not-run.sh":             nil,
		"python -m pytest":              nil,
	} {
		if got := CommandTargets(line); !reflect.DeepEqual(got, want) {
			t.Errorf("CommandTargets(%q) = %v, want %v", line, got, want)
		}
	}
}
