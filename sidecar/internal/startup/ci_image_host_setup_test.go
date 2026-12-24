package startup

import (
	"strings"
	"testing"
)

// The host needs musl to run the extracted Alpine binary. Only this
// exact host step is unrelated to PostgreSQL provisioning.
const imageHostName = "      - name: Load Alpine executables for the image journey"
const imageHostRun = "        run: sudo apt-get update && sudo apt-get install -y musl"

func withoutImageHostSetup(file, body string) string {
	if file != "ci.yml" && file != "release.yml" {
		return body
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if line == imageHostName && i+2 < len(lines) &&
			strings.HasPrefix(lines[i+1], "        if: ") && lines[i+2] == imageHostRun {
			lines[i+2] = ""
			break
		}
	}
	return strings.Join(lines, "\n")
}

func TestNoCIJobCanExtendMuslException(t *testing.T) {
	step := imageHostName + "\n        if: true\n" + imageHostRun
	for _, body := range []string{step + " postgresql", step + "\n" + imageHostRun, imageHostRun} {
		if !strings.Contains(withoutImageHostSetup("ci.yml", body), "apt-get") {
			t.Errorf("missed install in %q", body)
		}
	}
	if !strings.Contains(withoutImageHostSetup("unknown.yml", step), "apt-get") {
		t.Fatal("musl allowance escaped its workflows")
	}
}
