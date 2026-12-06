//go:build linux

package narwal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Names from the command line and from compose.yaml become directories and
// files under the store. ".." used to walk out of it.
func TestValidName(t *testing.T) {
	for _, ok := range []string{"web", "a.b", "a_b-1", "Web2", "x"} {
		if err := validName("box", ok); err != nil {
			t.Errorf("validName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "../x", "a/b", "-x", ".x", "_x", "a b", "a\\b"} {
		if err := validName("box", bad); err == nil {
			t.Errorf("validName(%q) = nil, want an error", bad)
		}
	}
}

func writeCompose(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadComposeRejectsEscapingProjectName(t *testing.T) {
	p := writeCompose(t, "name: ../../tmp/escape\nservices:\n  web:\n    image: alpine\n")
	if _, err := loadCompose(p); err == nil {
		t.Fatal("loadCompose accepted a project name that leaves the store")
	}
}

func TestLoadComposeRejectsEscapingServiceName(t *testing.T) {
	p := writeCompose(t, "services:\n  ../../box:\n    image: alpine\n")
	if _, err := loadCompose(p); err == nil {
		t.Fatal("loadCompose accepted a service name that leaves the store")
	}
}

func TestLoadComposeRejectsEscapingContainerName(t *testing.T) {
	p := writeCompose(t, "services:\n  web:\n    image: alpine\n    container_name: ../escape\n")
	_, err := loadCompose(p)
	if err == nil {
		t.Fatal("loadCompose accepted a container_name that leaves the store")
	}
	if !strings.Contains(err.Error(), "container_name") {
		t.Fatalf("error does not name the field: %v", err)
	}
}

func TestLoadComposeAcceptsOrdinaryNames(t *testing.T) {
	p := writeCompose(t, "name: shop\nservices:\n  db.primary:\n    image: alpine\n    container_name: shop-db-1\n")
	if _, err := loadCompose(p); err != nil {
		t.Fatalf("loadCompose refused ordinary names: %v", err)
	}
}
