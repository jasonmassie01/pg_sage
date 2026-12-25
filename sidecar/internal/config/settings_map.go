package config

import (
	_ "embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

//go:embed settings_map.txt
var settingsData string

type settingRow struct {
	fate, target string
	class        KeyClass
	until        string
}

var settingMap = sync.OnceValue(func() map[string]settingRow {
	out := map[string]settingRow{}
	for i, line := range strings.Split(settingsData, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 7 || out[fields[0]].class != "" {
			panic(fmt.Sprintf("settings_map.txt line %d", i+1))
		}
		cl := KeyClass(fields[3])
		if cl != KeyOperatorPreference && cl != KeySafetyCritical && cl != KeyDerivable {
			panic(fmt.Sprintf("settings_map.txt class on line %d", i+1))
		}
		out[fields[0]] = settingRow{fields[1], fields[2], cl, fields[5]}
	}
	return out
})

// SettingRetired does not include future removals. Until their replacement
// has equivalent effect those controls must keep protecting existing installs.
func SettingRetired(key string) bool { return settingMap()[key].fate == "unread" }

type KeyNote struct{ Key, Value, Fate, Target, Text string }

func keyNotice(path string, v *yaml.Node, r settingRow) KeyNote {
	value := "***"
	// A boolean or number can be compared without ever displaying arbitrary
	// strings, connection URLs, tokens, lists, objects or environment references.
	if v.Kind == yaml.ScalarNode && (v.Tag == "!!int" || v.Tag == "!!float" || v.Tag == "!!bool") {
		value = v.Value
	}
	if r.class == KeySafetyCritical || LooksSecretKey(path) {
		value = "***"
	}
	text := "Still in use. Review this key before version " + r.until + "."
	switch r.fate {
	case "unread":
		text = "No longer used. Remove this line."
	case "permission":
		text = "Review Permission before removing this setting."
	case "settings page":
		text = "Review notifications before removing this setting."
	case "fixed":
		text = "Fixed at " + r.target + " in version " + r.until + "."
		if value != "***" && value != r.target {
			text += " Yours differs."
		}
	case "merged":
		text = "Moves to " + r.target + "."
	}
	return KeyNote{Key: path, Value: value, Fate: r.fate, Target: r.target, Text: text}
}

func walkSettings(m *yaml.Node, base string, notes *[]KeyNote) {
	if m.Kind != yaml.MappingNode {
		return
	}
	kept := m.Content[:0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		key := base + k.Value
		if v.Kind == yaml.MappingNode {
			walkSettings(v, key+".", notes)
		}
		if v.Kind == yaml.SequenceNode {
			for _, child := range v.Content {
				walkSettings(child, key+"[].", notes)
			}
		}
		r, ok := settingMap()[key]
		if ok && r.fate != "keep" && v.Tag != "!!null" {
			*notes = append(*notes, keyNotice(key, v, r))
			if r.fate == "unread" {
				continue
			}
		}
		kept = append(kept, k, v)
	}
	m.Content = kept
}

const cleanupHeader = "# Review before replacing your file. Rewriting YAML may remove comments.\n"

// NextConfig never resolves environment references or replaces a live
// restriction with a broader default. Original values remain where migration
// needs a runtime policy decision or a future release's support.
func NextConfig(raw string) (string, []KeyNote, error) {
	if strings.TrimSpace(raw) == "" {
		return cleanupHeader + "{}\n", nil, nil
	}
	if err := requireOneDocument(raw); err != nil {
		return "", nil, errors.New("expected one YAML document")
	}
	raw = strings.TrimPrefix(raw, cleanupHeader)
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		return "", nil, errors.New("invalid settings YAML")
	}
	if len(doc.Content) == 0 {
		return cleanupHeader + "{}\n", nil, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return "", nil, errors.New("expected a settings mapping")
	}
	if problems := keyProblems(expandBracedEnv(raw)); len(problems) > 0 {
		return "", nil, errors.New("invalid setting, run config validate to locate the key")
	}
	if hasAliases(root) {
		return "", nil, errors.New("expand YAML anchors before rewriting settings")
	}
	if err := validateBeforeMerge(root); err != nil {
		return "", nil, err
	}
	notes := []KeyNote{}
	walkSettings(root, "", &notes)
	if err := mergeSettings(root); err != nil {
		return "", nil, err
	}
	result, err := yaml.Marshal(&doc)
	if err != nil {
		return "", nil, errors.New("cannot encode settings")
	}
	sort.SliceStable(notes, func(i, j int) bool { return notes[i].Key < notes[j].Key })
	return cleanupHeader + string(result), notes, nil
}

func hasAliases(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return true
	}
	for _, child := range n.Content {
		if hasAliases(child) {
			return true
		}
	}
	return false
}

// OldSettings returns only setting names and migration guidance to the UI.
func (c *Config) OldSettings(stored ...string) []KeyNote {
	out := append([]KeyNote(nil), c.oldSettings...)
	seen := map[string]bool{}
	for i := range out {
		out[i].Value = ""
		seen[out[i].Key] = true
	}
	for _, key := range stored {
		row, ok := settingMap()[key]
		if !ok || row.fate == "keep" || seen[key] {
			continue
		}
		n := keyNotice(key, &yaml.Node{}, row)
		n.Value = ""
		n.Text = "Stored override. " + n.Text
		out = append(out, n)
		seen[key] = true
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func (c *Config) warnOldSettings() {
	if c.APIKey != "" {
		c.oldSettings = append(c.oldSettings, KeyNote{Key: "SAGE_API_KEY", Fate: "unread",
			Text: "This key does not protect the API. Use an access token in Advanced → Agents."})
	}
	seen := map[string]bool{}
	for _, note := range c.oldSettings {
		seen[note.Key] = true
	}
	for key := range c.explicitPaths {
		row, ok := settingMap()[key]
		if !ok || seen[key] || row.fate == "keep" {
			continue
		}
		c.oldSettings = append(c.oldSettings, keyNotice(key, &yaml.Node{}, row))
		seen[key] = true
	}
	if len(seen) == 0 {
		return
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	_, _ = fmt.Fprintf(configWarningOutput,
		"config: review %d old settings (%s). Run pg_sage config validate --next FILE.\n",
		len(names), strings.Join(names, ", "))
}
