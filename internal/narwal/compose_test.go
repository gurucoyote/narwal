//go:build linux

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
		"web":  {DependsOn: composeDepends{"db": "service_started", "cache": "service_started"}},
		"db":   {},
		"app":  {DependsOn: composeDepends{"web": "service_started"}},
		"web2": {},
	}}
	order, err := topoOrder(proj, nil)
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
		"a": {DependsOn: composeDepends{"b": "service_started"}},
		"b": {DependsOn: composeDepends{"a": "service_started"}},
	}}
	if _, err := topoOrder(cyclic, nil); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("a cycle must be refused: %v", err)
	}
}

// The long depends_on form carries a condition, and restart policies are what
// they claim to be. Both were measured in the compose health round.
func TestDependsOnLongForm(t *testing.T) {
	p := writeTemp(t, "compose.yaml", `services:
  web:
    image: alpine
    depends_on:
      db:
        condition: service_healthy
      cache:
        condition: service_started
  db:
    image: alpine
  cache:
    image: alpine
`)
	proj, err := loadCompose(p)
	if err != nil {
		t.Fatalf("loadCompose: %v", err)
	}
	deps := proj.Services["web"].DependsOn
	if deps["db"] != "service_healthy" || deps["cache"] != "service_started" {
		t.Fatalf("depends_on: %#v", deps)
	}
}

func TestRestartPolicy(t *testing.T) {
	cases := []struct {
		policy string
		code   int
		want   bool
	}{
		{"", 1, false}, {"no", 1, false},
		{"always", 0, true}, {"unless-stopped", 0, true},
		{"on-failure", 1, true}, {"on-failure", 0, false},
	}
	for _, c := range cases {
		if got := restartPolicyOk(c.policy, c.code); got != c.want {
			t.Errorf("policy %q code %d: got %v, want %v", c.policy, c.code, got, c.want)
		}
	}
}

// An up that aborts on an unhealthy dependency has to leave a state behind:
// the boxes it started keep running, and down can only stop what it finds in
// the state (measured 06.12.2026, see docs/narwal-compose-dogfood.md).
func TestSavePartialKeepsRunningBoxes(t *testing.T) {
	t.Setenv("NARWAL_ROOT", t.TempDir())
	proj := &composeProject{Name: "demo", Services: map[string]composeService{
		"db":    {},
		"cache": {},
		"api":   {},
	}}
	// An earlier up left db behind; the aborted run started cache.
	if err := saveComposeState(composeUpState{
		Project: "demo",
		Started: map[string]string{"db": "db"},
		Health:  map[string]string{"db": "healthy"},
	}); err != nil {
		t.Fatalf("saveComposeState: %v", err)
	}
	ctx := &composeRun{project: proj, source: "/tmp/demo"}
	ctx.savePartial(map[string]string{"cache": "cache"}, map[string]string{"cache": "unhealthy"})

	st, err := loadComposeState("demo")
	if err != nil {
		t.Fatalf("loadComposeState: %v", err)
	}
	for svc, box := range map[string]string{"db": "db", "cache": "cache"} {
		if st.Started[svc] != box {
			t.Errorf("started[%s] = %q, want %q (state: %#v)", svc, st.Started[svc], box, st.Started)
		}
	}
	if st.Health["db"] != "healthy" || st.Health["cache"] != "unhealthy" {
		t.Errorf("health = %#v", st.Health)
	}
	if st.File != "/tmp/demo" {
		t.Errorf("file = %q", st.File)
	}
	if len(st.Started) != 2 {
		t.Errorf("started has %d entries, want 2: %#v", len(st.Started), st.Started)
	}
}

// The current run wins over the old state, or a restart would leave the box
// name of a previous run in place.
func TestMergeEntriesCurrentWins(t *testing.T) {
	got := mergeEntries(
		map[string]string{"db": "alter-kasten", "cache": "cache"},
		map[string]string{"db": "db"},
	)
	want := map[string]string{"db": "db", "cache": "cache"}
	if len(got) != len(want) {
		t.Fatalf("mergeEntries = %#v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("[%s] = %q, want %q", k, got[k], v)
		}
	}
}

// deploy is cluster placement: the file is refused with the pointer to docker,
// not with a yaml error about an unknown field.
func TestDeployIsRefused(t *testing.T) {
	p := writeTemp(t, "compose.yaml", "services:\n  web:\n    image: alpine\n    deploy:\n      replicas: 3\n")
	_, err := loadCompose(p)
	if err == nil || !strings.Contains(err.Error(), "use docker instead") {
		t.Fatalf("deploy must be refused with the pointer to docker, got %v", err)
	}
}

// tty: true used to be refused, because a detached box with a terminal had no
// reader. With attach it has one on demand: the field has to reach the box.
func TestComposeTakesTty(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "compose.yaml")
	body := "services:\n  web:\n    image: alpine:3.20\n    tty: true\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	proj, err := loadCompose(p)
	if err != nil {
		t.Fatalf("tty: true refused: %v", err)
	}
	if svc, ok := proj.Services["web"]; !ok || !svc.Tty {
		t.Fatalf("tty: true did not arrive: %+v", proj.Services)
	}
	// tty: false is the default and must stay accepted.
	if err := os.WriteFile(p, []byte("services:\n  web:\n    image: alpine:3.20\n    tty: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCompose(p); err != nil {
		t.Fatalf("tty: false refused: %v", err)
	}
	// stdin_open changes nothing for a detached box, so it is accepted.
	if err := os.WriteFile(p, []byte("services:\n  web:\n    image: alpine:3.20\n    stdin_open: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCompose(p); err != nil {
		t.Fatalf("stdin_open refused: %v", err)
	}
}
