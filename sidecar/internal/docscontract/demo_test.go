package docscontract

import (
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Release packaging contract. The app job also starts this project with a fresh database.
func TestShopQuickstartUsesThisReleaseAndOnlyOneLocalPort(t *testing.T) {
	root := repoRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "demo", "compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	version, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Services map[string]struct {
			Image       string
			Ports       []string
			Environment map[string]string
		}
	}
	if err = yaml.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	app, shop := c.Services["pg_sage"], c.Services["shop"]
	want := "\x24{DEMO_IMAGE:-ghcr.io/jasonmassie01/pg_sage:" + strings.TrimSpace(string(version)) + "}"
	if app.Image != want || len(app.Ports) != 1 || app.Ports[0] != "127.0.0.1:8080:8080" ||
		len(shop.Ports) > 0 || shop.Image == "" || len(c.Services) != 2 {
		t.Fatalf("image %q, app ports %v, postgres ports %v", app.Image, app.Ports, shop.Ports)
	}
	if app.Environment["SAGE_PG_USER"] != "sage_agent" ||
		app.Environment["SAGE_PG_PASSWORD_FILE"] == "" || shop.Environment["POSTGRES_DB"] != "shop" {
		t.Fatal("demo needs a separate, unprivileged monitor and dedicated shop database")
	}
}
