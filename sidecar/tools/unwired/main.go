// Command unwired finds production symbols with no production reference.
// Run from sidecar/tools/unwired. It has a separate module so the analysis
// libraries stay out of the shipped binary.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
)

func main() {
	root := flag.String("root", "../..", "sidecar module")
	dead := flag.String("deadcode", "", "additional deadcode -json output")
	report := flag.Bool("report", false, "print all findings without comparing the reviewed file")
	snapshot := flag.Bool("snapshot", false, "write the full production inventory as JSON")
	prior := flag.String("base", "", "previous inventory for incremental review")
	flag.Parse()
	if err := run(*root, *dead, *report, *snapshot, *prior); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(root, dead string, report, snapshot bool, prior string) error {
	mode := packages.LoadSyntax
	cfg := &packages.Config{Dir: root, Mode: mode, Tests: false}
	packagesFound, err := packages.Load(cfg, "./...")
	if err != nil {
		return err
	}
	if packages.PrintErrors(packagesFound) > 0 || len(packagesFound) == 0 {
		return fmt.Errorf("cannot review a partial production graph")
	}
	g := newGraph()
	for _, p := range packagesFound {
		g.inspect(p)
	}
	found := g.unused()
	if dead != "" {
		if err := includeDeadcode(found, dead); err != nil {
			return err
		}
	}
	if snapshot {
		return json.NewEncoder(os.Stdout).Encode(found)
	}
	return compare(root, found, report, prior)
}

func compare(root string, found map[string]string, report bool, prior string) error {
	var base map[string]string
	if prior != "" {
		b, err := os.ReadFile(prior)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(b, &base); err != nil {
			return err
		}
	}
	var allow map[string]string
	if !report {
		data, err := os.ReadFile(filepath.Join(root, ".deadcode-allow"))
		if err != nil {
			return err
		}
		allow, err = parseAllow(string(data))
		if err != nil {
			return err
		}
	}
	issues := delta(found, base, allow)
	for _, v := range issues {
		fmt.Println(v)
	}
	if !report && len(issues) > 0 {
		return fmt.Errorf("%d unresolved production references", len(issues))
	}
	return nil
}

func violations(found, known map[string]string) []string {
	var out []string
	for item, where := range found {
		if _, ok := known[item]; !ok {
			out = append(out, where+": "+item)
		}
	}
	for key := range known {
		if _, ok := found[key]; !ok {
			out = append(out, "stale entry: "+key)
		}
	}
	slices.Sort(out)
	return out
}

func parseAllow(text string) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		item, why, ok := strings.Cut(line, "\t")
		why = strings.TrimSpace(why)
		if !ok || item == "" || why == "" || why == "used later" || out[item] != "" {
			return nil, fmt.Errorf(".deadcode-allow:%d needs one symbol and a reason", i+1)
		}
		out[item] = why
	}
	return out, nil
}

func nameOf(o types.Object) string {
	name := o.Pkg().Path() + "."
	if f, ok := o.(*types.Func); ok {
		recv := f.Signature().Recv()
		if recv != nil {
			typ := recv.Type()
			if ptr, ok := typ.(*types.Pointer); ok {
				typ = ptr.Elem()
			}
			if n, ok := typ.(*types.Named); ok {
				name += n.Obj().Name() + "."
			}
		}
		return "func " + name + o.Name()
	}
	return "type " + name + o.Name()
}

func includeDeadcode(found map[string]string, name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var report []struct {
		Path  string
		Funcs []struct {
			Name     string
			Position struct {
				File string
				Line int
			}
		}
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return err
	}
	for _, pkg := range report {
		if pkg.Path == "" || len(pkg.Funcs) == 0 {
			return fmt.Errorf("unexpected deadcode report format")
		}
		for _, f := range pkg.Funcs {
			if f.Name == "" {
				return fmt.Errorf("missing function in %s", pkg.Path)
			}
			// Shared test fixtures are absent from production by design.
			// Match the same source boundary as the typed graph.
			const support = "github.com/pg-sage/sidecar/internal/testsupport/"
			if strings.HasPrefix(pkg.Path, support) {
				continue
			}
			key := "binary " + pkg.Path + "." + f.Name
			found[key] = fmt.Sprintf("%s:%d", f.Position.File, f.Position.Line)
		}
	}
	return nil
}

func delta(found, base, allow map[string]string) []string {
	known := make(map[string]string, len(allow))
	for k, v := range allow {
		known[k] = v
	}
	for k := range base {
		if _, stillPresent := found[k]; stillPresent {
			known[k] = "present in comparison commit"
		}
	}
	return violations(found, known)
}
