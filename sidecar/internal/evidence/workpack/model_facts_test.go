package workpack

import (
	"bytes"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Exercise the same in-memory path used by Review. Decode is an independent
// consumer of the sealed archive. Neither path needs a database or a model.
func TestForModel_ResolvesSealedFacts(t *testing.T) {
	local := modelFixture(t)
	for _, name := range []string{"plain", "hashed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := ModelOptions{HashIdentifiers: name == "hashed", PseudonymKey: testPseudonymKey()}
			direct := mustForModel(t, local, opts)
			decoded, err := Decode(direct.Body, direct.Manifest)
			if err != nil {
				t.Fatalf("decode sealed tier: %v", err)
			}
			if len(direct.IDs()) != len(local.IDs()) || !slices.Equal(direct.IDs(), decoded.IDs()) {
				t.Fatalf("fact counts local %d, direct %d, decoded %d",
					len(local.IDs()), len(direct.IDs()), len(decoded.IDs()))
			}
			if len(decoded.Pseudonyms) != 0 || (len(direct.Pseudonyms) > 0) != opts.HashIdentifiers {
				t.Fatal("pseudonym map must stay local to the hashed derivation")
			}
			checkResolvedModelFacts(t, direct, decoded, opts.HashIdentifiers)
			checkModelFactIsolation(t, direct, local, opts.HashIdentifiers)
		})
	}
}

func checkResolvedModelFacts(t *testing.T, direct, decoded *Pack, hashed bool) {
	t.Helper()
	names := regexp.MustCompile(`\b(public|orders|customers|o_live|token|state)\b`)
	for _, id := range direct.IDs() {
		got, err := Resolve(direct, id)
		if err != nil || got.ID != id || len(got.Value) == 0 || got.Source == "" {
			t.Fatalf("missing direct fact %q: %v", id, err)
		}
		want, err := Resolve(decoded, id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("fact %q differs from the sealed tier: %v", id, err)
		}
		if hashed && (names.MatchString(id) || names.Match(got.Value)) {
			t.Fatal("hashed fact exposed a local identifier")
		}
		for _, marker := range seededSecrets {
			if strings.Contains(id, marker) || bytes.Contains(got.Value, []byte(marker)) {
				t.Fatal("model fact exposed a local value")
			}
		}
	}
}

func checkModelFactIsolation(t *testing.T, m, local *Pack, hashed bool) {
	t.Helper()
	const schema = "schema/table/public.orders"
	if hashed {
		if _, err := Resolve(m, schema); !errors.Is(err, ErrUnknownEvidence) {
			t.Fatalf("local ID in hashed tier: %v", err)
		}
	} else if !slices.Equal(m.IDs(), local.IDs()) {
		t.Fatal("plain model tier changed the evidence IDs")
	}
	const id = "setting/primary_conninfo"
	modelFact, err := Resolve(m, id)
	if err != nil || !bytes.Contains(modelFact.Value, []byte(`"value":"redacted"`)) {
		t.Fatalf("expected redacted setting in direct model tier: %v", err)
	}
	localFact, err := Resolve(local, id)
	if err != nil || !bytes.Contains(localFact.Value, []byte("hunter2-conninfo")) {
		t.Fatalf("local setting was changed during model derivation: %v", err)
	}
	if _, err := Resolve(m, "workload/query/999"); !errors.Is(err, ErrUnknownEvidence) {
		t.Fatalf("unknown model query: %v", err)
	}
}

func TestForModel_RefusesUnindexableSection(t *testing.T) {
	local := modelFixture(t)
	for i := range local.Files {
		if local.Files[i].Name == fileCoverage {
			// Valid JSON passes tree decoding but cannot represent Coverage.
			local.Files[i].Data = []byte("[]")
		}
	}
	m, err := ForModel(local, ModelOptions{})
	if m != nil || !errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), fileCoverage) {
		t.Fatalf("expected a corrupt coverage error and no model pack, got error %v", err)
	}
}
