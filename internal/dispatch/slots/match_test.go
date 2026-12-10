package slots

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestR6_TheWrapperMatchesHeavyCommands: which command lines take a slot,
// and what is recorded of them.
func TestR6_TheWrapperMatchesHeavyCommands(t *testing.T) {
	heavyLines := map[string]string{
		"pnpm run build": "pnpm run build",
		"pnpm build":     "pnpm run build",
		"pnpm -r --workspace-concurrency=2 run typecheck": "pnpm run typecheck",
		"pnpm --filter @x/api typecheck":                  "pnpm run typecheck",
		"pnpm -F api test":                                "pnpm test",
		"pnpm test:unit":                                  "pnpm run test:unit",
		"pnpm recursive run lint":                         "pnpm run lint",
		"pnpm tsc -p tsconfig.json":                       "pnpm tsc -p tsconfig.json",
		"pnpm exec tsc --noEmit":                          "pnpm exec tsc",
		"pnpm dlx vitest run":                             "pnpm dlx vitest run",
		"pnpm turbo run build":                            "pnpm turbo run build",
		"npm run lint":                                    "npm run lint",
		"npm test":                                        "npm test",
		"npm -w api run build-all":                        "npm run build-all",
		"npm exec -- tsc":                                 "npm exec tsc",
		"npx tsc --noEmit":                                "npx tsc",
		"npx jest":                                        "npx jest",
		"yarn lint":                                       "yarn run lint",
		"yarn workspace api build":                        "yarn run build",
		"yarn workspaces foreach -A run typecheck":        "yarn workspaces run typecheck",
		"yarn workspaces run test":                        "yarn workspaces run test",
		"turbo run build":                                 "turbo run build",
		"turbo lint typecheck --filter=api":               "turbo run lint typecheck",
		"turbo run api#test":                              "turbo run api#test",
		"tsc":                                             "tsc",
		"tsc --noEmit -p packages/api":                    "tsc -p packages/api",
		"tsc -b":                                          "tsc --build",
		"jest --runInBand":                                "jest",
		"jest --watchman=false":                           "jest",
		"vitest":                                          "vitest",
		"vitest run --maxWorkers=2":                       "vitest run",
		"go test ./...":                                   "go test ./...",
		"go test -race -run TestX ./internal/...":         "go test ./internal/...",
		"go build ./...":                                  "go build ./...",
		"go -C sub vet ./...":                             "go vet ./...",
		"go test -json ./...":                             "go test ./...",
		"go test -json -run X ./...":                      "go test ./...",
		"go test":                                         "go test",
		"go test ./internal/dispatch/slots":               "go test ./internal/dispatch/slots",
		"go test -run TestX ./internal/dispatch/api":      "go test ./internal/dispatch/api",
		"go build .":                                      "go build .",
		"go build ./cmd/dispatcher":                       "go build ./cmd/dispatcher",
		"go vet ./cmd/carman":                             "go vet ./cmd/carman",
		"go install golang.org/x/tools/cmd/stringer@v0.30.0": "go install golang.org/x/tools/cmd/stringer@v0.30.0",
		"go test -run ./... .":                               "go test .",
		"pnpm run build:dev":                                 "pnpm run build:dev",
		"pnpm build:development":                             "pnpm run build:development",
		"npm run test:device":                                "npm run test:device",
		"pnpm lint:devtools":                                 "pnpm run lint:devtools",
		"yarn test:restart":                                  "yarn run test:restart",
		"pnpm run e2e:serve-docs":                            "pnpm run e2e:serve-docs",
		"turbo run build:dev":                                "turbo run build:dev",
	}
	for line, what := range heavyLines {
		f := strings.Fields(line)
		c := Match(f[0], f[1:])
		if !c.Heavy || c.What != what {
			t.Errorf("%q: heavy %v, what %q; want heavy, %q", line, c.Heavy, c.What, what)
		}
	}
	lightLines := []string{
		"pnpm install", "pnpm i", "pnpm add -D typescript", "pnpm run dev", "pnpm run build:watch", "pnpm test:watch",
		"pnpm --version", "pnpm", "pnpm run", "pnpm exec prettier --check .", "pnpm start", "pnpm why react",
		"npm install", "npm ci", "npm run", "npm run format", "npm --version", "npx prettier .",
		"yarn", "yarn install", "yarn check", "yarn dev", "yarn add left-pad",
		"turbo", "turbo daemon status", "turbo prune api", "turbo run dev", "turbo --version", "turbo watch build",
		"tsc --watch", "tsc -w", "tsc --version", "tsc --init", "tsc --showConfig", "tsc -h",
		"jest --watch", "jest --watchAll", "jest --listTests", "jest --version",
		"vitest watch", "vitest dev", "vitest --watch", "vitest list", "vitest --version",
		"go version", "go env GOPATH", "go mod tidy", "go build -n ./...", "go test -h",
		"go list ./...", "go run ./cmd/x ./...", "go generate ./...", "go doc fmt",
		"pnpm run dev:api", "pnpm start:prod", "npm run serve", "yarn preview", "pnpm run test:watch", "pnpm watch:build",
		"pnpm test --watch", "npm test -- --watch", "pnpm run test -- --watchAll", "yarn test --watch", "npx jest --watch",
		"node index.js", "make build",
	}
	for _, line := range lightLines {
		f := strings.Fields(line)
		if c := Match(f[0], f[1:]); c.Heavy {
			t.Errorf("%q: heavy (%q); want light", line, c.What)
		}
	}
}

// TestR6_TheWrappersNamesAreTheImages: every name the agent image links
// to the wrapper is one Match knows, and the other way round.
func TestR6_TheWrappersNamesAreTheImages(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/agent/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*&& for name in ([a-z ]+); do ln -s \.\./build-slot`).FindSubmatch(b)
	if m == nil {
		t.Fatal("the Dockerfile links no names to build-slot (for name in ...; do ln -s ../build-slot ...)")
	}
	got := strings.Fields(string(m[1]))
	want := slices.Clone(Names)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the image links %v; Match knows %v", got, want)
	}
}

// TestR6_AHeavyCommandRunsWithinTheBounds: Node's heap is held to the
// bound unless set (a higher one left as it is, and said), pnpm's workspaces run one at a time unless the
// environment says, and turbo's tasks one at a time unless its line says.
func TestR6_AHeavyCommandRunsWithinTheBounds(t *testing.T) {
	cases := []struct {
		env, want string
	}{
		{"", "--max-old-space-size=3072"},
		{"NODE_OPTIONS=--enable-source-maps", "--enable-source-maps --max-old-space-size=3072"},
		{"NODE_OPTIONS=--max-old-space-size=8192", "--max-old-space-size=8192"},
		{"NODE_OPTIONS=--max-old-space-size 8192 --trace-warnings", "--max-old-space-size=8192 --trace-warnings"},
		{"NODE_OPTIONS=--max-old-space-size=2048", "--max-old-space-size=2048"},
		{"NODE_OPTIONS=--max_old_space_size=nonsense", "--max-old-space-size=3072"},
	}
	for _, tc := range cases {
		var env []string
		if tc.env != "" {
			env = []string{tc.env}
		}
		got, _, notes := Match("tsc", nil).Bounded(env, nil, 3072)
		if i := slices.Index(got, "NODE_OPTIONS="+tc.want); i < 0 {
			t.Errorf("%q: %v; want NODE_OPTIONS=%s", tc.env, got, tc.want)
		}
		// What it did not hold, or put in place of a setting, it says.
		said := strings.Join(notes, "\n")
		if strings.Contains(tc.env, "8192") != strings.Contains(said, "8192 MiB, above the build slots' 3072: left as it is") ||
			strings.Contains(tc.env, "nonsense") != strings.Contains(said, "not a size") {
			t.Errorf("%q: said %q", tc.env, said)
		}
		if !slices.Contains(got, "npm_config_workspace_concurrency=1") || !slices.Contains(got, "pnpm_config_workspace_concurrency=1") {
			t.Errorf("no workspace concurrency: %v", got)
		}
	}
	if got, _, _ := Match("tsc", nil).Bounded([]string{"npm_config_workspace_concurrency=3"}, nil, 0); slices.Contains(got, "npm_config_workspace_concurrency=1") ||
		slices.ContainsFunc(got, func(e string) bool { return strings.HasPrefix(e, "NODE_OPTIONS=") }) {
		t.Errorf("a concurrency set, and no heap bound: %v", got)
	}
	for line, want := range map[string]string{
		"turbo run build":                 "turbo run build --concurrency=1",
		"turbo run build -- --coverage":   "turbo run build --concurrency=1 -- --coverage",
		"turbo run build --concurrency 4": "turbo run build --concurrency 4",
		"pnpm turbo run lint":             "pnpm turbo run lint --concurrency=1",
		"npx turbo lint --concurrency=2":  "npx turbo lint --concurrency=2",
		"pnpm run build":                  "pnpm run build",
	} {
		f := strings.Fields(line)
		c := Match(f[0], f[1:])
		_, args, _ := c.Bounded(nil, f[1:], 3072)
		if got := strings.Join(append([]string{f[0]}, args...), " "); !c.Heavy || got != want {
			t.Errorf("%q: %q; want %q", line, got, want)
		}
	}
}
