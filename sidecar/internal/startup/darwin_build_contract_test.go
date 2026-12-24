package startup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Go 1.27.5 writes a 13.0 minimum in Mach-O object files. The cross C compiler
// and external linker must target the same minimum on both shipped architectures.
// Static recipe only. No concurrent, database or runtime state to exercise here.
func TestDarwinDeploymentTarget(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(wave5SidecarRoot(t), "..", ".goreleaser.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Builds []struct {
			Overrides []struct {
				Goos, Goarch string
				Env          []string
			}
		}
	}
	if err := yaml.Unmarshal(data, &release); err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, build := range release.Builds {
		for _, o := range build.Overrides {
			for _, value := range o.Env {
				if strings.HasPrefix(value, "MACOSX_DEPLOYMENT_TARGET=") {
					targets = append(targets, o.Goos+"/"+o.Goarch+" "+value)
				}
			}
		}
	}
	slices.Sort(targets)
	want := []string{
		"darwin/amd64 MACOSX_DEPLOYMENT_TARGET=13.0",
		"darwin/arm64 MACOSX_DEPLOYMENT_TARGET=13.0",
	}
	if !slices.Equal(targets, want) {
		t.Fatalf("deployment targets = %q, want %q", targets, want)
	}
}
