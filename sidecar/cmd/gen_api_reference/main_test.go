package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The command consumes files only. Parallel cases use independent directories
// so no generated document or process-wide working directory can be changed.
const (
	examplePage = "Intro\r\n<!-- BEGIN API ROUTES -->\r\nold\r\n<!-- END API ROUTES -->\r\nEnd"
	exampleRows = "fleet GET /api/v1/home gate:viewer scope:aggregate\n" +
		"local GET /api/v1/home gate:viewer scope:aggregate\n"
)

func input(t *testing.T, directory, name, body string) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestReferenceReplacesOnlyTheMarkedBlockAndConverges(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	page := input(t, dir, "guide", examplePage)
	table := input(t, dir, "registry", exampleRows)
	var previous string
	for pass := 1; pass <= 2; pass++ {
		if err := generate(page, table); err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		want := "| `GET /api/v1/home` | viewer | aggregate | Rank visible databases by urgency |"
		if !strings.HasPrefix(text, "Intro\n<!-- BEGIN API ROUTES -->\n") ||
			!strings.HasSuffix(text, "\n<!-- END API ROUTES -->\nEnd") ||
			strings.Contains(text, "\nold\n") || strings.Count(text, want) != 1 {
			t.Fatalf("generated reference on pass %d: %s", pass, text)
		}
		if pass == 2 && previous != text {
			t.Fatal("the same inputs rewrote the guide a second time")
		}
		previous = text
	}
}

func TestInvalidInputCannotEraseTheGuide(t *testing.T) {
	for _, tc := range []struct{ name, page, table, message string }{
		{"missing guide", "", exampleRows, ""},
		{"missing registry", examplePage, "", ""},
		{"missing markers", "handwritten", exampleRows, "reference markers"},
		{"unknown route", examplePage, "x GET /absent gate:admin scope:-", "missing summary"},
		{"missing gate", examplePage, "x GET /api/v1/home gate: scope:-", "incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			page := input(t, dir, "guide", tc.page)
			table := input(t, dir, "registry", tc.table)
			err := generate(page, table)
			if err == nil || !strings.Contains(err.Error(), tc.message) ||
				tc.message == "" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected error %v", err)
			}
			body, readErr := os.ReadFile(page)
			if tc.page == "" {
				if !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("created a guide from missing input: %v", readErr)
				}
			} else if readErr != nil || string(body) != tc.page {
				t.Fatalf("changed the original guide: %s (%v)", body, readErr)
			}
		})
	}
}
