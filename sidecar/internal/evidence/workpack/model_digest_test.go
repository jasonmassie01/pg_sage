package workpack

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// A family id is 12 hex of an unkeyed SHA-256 of its command and real
// relation names, and a plan fingerprint an unkeyed SHA-256 of its shape:
// a provider could confirm a guessed name offline. A hashed model tier
// keys both with the pseudonym key, and the pseudonym map takes them back.
// No concurrency test: ForModel reads only the pack and the key.

func inverseOf(m *Pack) map[string]string {
	out := map[string]string{}
	for p, n := range m.Pseudonyms {
		out[n] = p
	}
	return out
}

func TestForModel_HashIdentifiersHidesFamilyDigests(t *testing.T) {
	local := modelFixture(t)
	var wl Workload
	if err := json.Unmarshal(local.File(fileWorkload), &wl); err != nil {
		t.Fatal(err)
	}
	if len(wl.Families) == 0 {
		t.Fatal("the fixture has no families")
	}
	m := hashed(t, local)
	all := tierBytes(m)
	byName := inverseOf(m)
	for _, f := range wl.Families {
		hex := familyHex(f.Key)
		if f.ID != familyID(f.Key) {
			t.Fatalf("family %s is not familyID of its key", f.ID)
		}
		if bytes.Contains(all, []byte(hex)) {
			t.Errorf("the hashed tier holds the unkeyed family digest %s of %q", hex, f.Key)
		}
		for _, id := range []string{f.ID, "growth/workload/" + hex} {
			model := ModelEvidenceID(id, byName)
			if model == id || !strings.Contains(string(all), model) {
				t.Errorf("%s maps to %s, which the hashed tier does not hold", id, model)
				continue
			}
			if _, err := Resolve(m, model); err != nil {
				t.Errorf("model id %s of %s does not resolve: %v", model, id, err)
			}
			if back := ModelEvidenceID(model, m.Pseudonyms); back != id {
				t.Errorf("model id %s maps back to %s, want %s", model, back, id)
			}
		}
	}
	plain := mustForModel(t, local, ModelOptions{})
	if !bytes.Contains(tierBytes(plain), []byte(familyHex(wl.Families[0].Key))) {
		t.Fatal("an unhashed tier lost its family ids")
	}
}

func TestForModel_HashIdentifiersKeysPlanFingerprints(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef"
	cat := fixtureCatalog()
	plans := cat[filePlans].(Plans)
	plans.Plans[0].Fingerprint = "v2u:" + digest
	cat[filePlans] = plans
	w := fourWeeks()
	local := withSections(t, mustAssemble(t, synthRequest(w), synthHistory(w)), cat)
	m := hashed(t, local)
	if bytes.Contains(tierBytes(m), []byte(digest)) {
		t.Fatal("the hashed tier holds the unkeyed plan fingerprint")
	}
	var got Plans
	if err := json.Unmarshal(m.File(filePlans), &got); err != nil {
		t.Fatal(err)
	}
	fp := got.Plans[0].Fingerprint
	p, ok := strings.CutPrefix(fp, "v2u:")
	if !ok || m.Pseudonyms[p] != digest {
		t.Fatalf("hashed fingerprint %q does not map back to %s", fp, digest)
	}
}

// The guard refuses a family digest that reaches a hashed tier unkeyed,
// whatever field holds it.
func TestCheckLeaks_RefusesAnUnkeyedDigest(t *testing.T) {
	const hex = "7c358befef3f"
	needles := map[string][]needle{}
	addDigestNeedles(needles, map[string]bool{hex: true, "123456789012": true})
	for _, s := range []string{"workload/family/" + hex, "see " + hex + " here"} {
		tree := map[string]any{fileTexts: map[string]any{"note": s}}
		err := checkLeaks(tree, leakGuard{needles: needles})
		if !errors.Is(err, ErrModelLeak) || !strings.Contains(err.Error(), kindDigest) {
			t.Errorf("%q: %v, want ErrModelLeak naming %q", s, err, kindDigest)
		}
	}
	ok := map[string]any{fileTexts: map[string]any{"note": "x" + hex + "y"}}
	if err := checkLeaks(ok, leakGuard{needles: needles}); err != nil {
		t.Errorf("a longer token is not the digest: %v", err)
	}
}
