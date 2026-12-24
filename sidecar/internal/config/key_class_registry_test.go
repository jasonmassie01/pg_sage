package config

import (
	_ "embed"
	"fmt"
	"strings"
	"sync"
)

//go:embed key_classes.txt
var keyClassesData string

var (
	keyClassesOnce sync.Once
	keyClasses     map[string]KeyClass
)

func loadKeyClasses() map[string]KeyClass {
	keyClassesOnce.Do(func() {
		parsed, err := parseKeyClasses(keyClassesData)
		if err != nil {
			// The embedded file is checked by tests; a broken one must not
			// silently classify keys as derivable.
			panic("config: key_classes.txt: " + err.Error())
		}
		keyClasses = parsed
	})
	return keyClasses
}

// KeyClassification returns a copy of the whole classification.
func KeyClassification() map[string]KeyClass {
	src := loadKeyClasses()
	out := make(map[string]KeyClass, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func parseKeyClasses(data string) (map[string]KeyClass, error) {
	out := map[string]KeyClass{}
	for i, line := range strings.Split(data, "\n") {
		if cut := strings.Index(line, "#"); cut >= 0 {
			line = line[:cut]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, fmt.Errorf("line %d: want \"<class> <key>\", got %q", i+1, line)
		}
		class, key := KeyClass(fields[0]), fields[1]
		switch class {
		case KeySafetyCritical, KeyOperatorPreference, KeyDerivable:
		default:
			return nil, fmt.Errorf("line %d: unknown class %q", i+1, class)
		}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("line %d: %s classified twice", i+1, key)
		}
		out[key] = class
	}
	return out, nil
}
