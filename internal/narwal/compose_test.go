package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The reader has to understand what an agent writes: mapping and list form for
// environment, short and long command form, ports with and without a host side.
func TestLoadComposeUnderstands(t *testing.T) {
	p := writeTemp(t, "compose.yaml", `name: demo
services:
  web:
    image: alpine:3.20
    command: ["sh","-c","echo hallo"]
    environment:
      GREETING: hallo
    ports: ["18080:80"]
    depends_on: [db]
    networks: [vorn]
  db:
    build:
      context: .
      dockerfile: Dockerfile.db
    environment:
      - MODO=ruhe
networks:
  vorn:
`)
	proj, err := loadCompose(p)
	if err != nil {
		t.Fatalf("loadCompose: %v", err)
	}
	web := proj.Services["web"]
	if len(web.Command) != 3 || web.Command[0] != "sh" {
		t.Fatalf("command: %#v", web.Command)
	}
	if len(web.Environment) != 1 || web.Environment[0] != "GREETING=hallo" {
		t.Fatalf("environment: %#v", web.Environment)
	}
	if len(web.Ports) != 1 || web.Ports[0] != "18080:80" {
		t.Fatalf("ports: %#v", web.Ports)
	}
	if db := proj.Services["db"]; db.Build == nil || db.Build.Dockerfile != "Dockerfile.db" {
		t.Fatalf("build: %#v", db.Build)
	}
}

// A key nobody knows is an error with its line: a silently ignored key builds
// something other than the file says.
func TestLoadComposeRefusesUnknownKey(t *testing.T) {
	p := writeTemp(t, "compose.yaml", "services:\n  web:\n    image: alpine\n    irgendwas: 1\n")
	if _, err := loadCompose(p); err == nil || !strings.Contains(err.Error(), "irgendwas") {
		t.Fatalf("unknown key must be refused, got %v", err)
	}
}

func TestLoadComposeChecks(t *testing.T) {
	cases := map[string]string{
		"services:\n  web:\n    command: echo\n":                             "needs image or build",
		"services:\n  web:\n    image: a\n    depends_on: [cache]\n":         "not a service here",
		"services:\n  web:\n    image: a\n    ports: [\"53:53/udp\"]\n":      "only tcp",
		"services:\n  web:\n    image: a\n    volumes: [\"nur-ein-pfad\"]\n": "want source:target",
		"services: {}\n": "no services",
	}
	for body, want := range cases {
		p := writeTemp(t, "compose.yaml", body)
		if _, err := loadCompose(p); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("for %q want error %q, got %v", strings.TrimSpace(body), want, err)
		}
	}
}

// depends_on has to come before the service that needs it, and a cycle is
// reported with the service it closed on, instead of starting half a project.
func TestTopoOrder(t *testing.T) {
	proj := &composeProject{Services: map[string]composeService{
		"web":  {DependsOn: composeStringList{"db", "cache"}},
		"db":   {},
		"app":  {DependsOn: composeStringList{"web"}},
		"web2": {},
	}}
	order, err := topoOrder(proj)
	if err != nil {
		t.Fatalf("topoOrder: %v", err)
	}
	pos := map[string]int{}
	for i, n := range order {
		pos[n] = i
	}
	if !(pos["db"] < pos["web"] && pos["web"] < pos["app"]) {
		t.Fatalf("order: %v", order)
	}
	cyclic := &composeProject{Services: map[string]composeService{
		"a": {DependsOn: composeStringList{"b"}},
		"b": {DependsOn: composeStringList{"a"}},
	}}
	if _, err := topoOrder(cyclic); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("a cycle must be refused: %v", err)
	}
}
