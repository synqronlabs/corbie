// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"fmt"
	"reflect"
	"strings"
)

// LoadSection reads one top-level section that core does not own, such as a cloud service's
// settings, from the same defaults, file, and overlay that Load reads (core/ARCHITECTURE.md,
// extension point 8). defaults are keyed relative to the section. It neither validates the section
// nor resolves its secrets: the section's owner does both.
func LoadSection(localFile, key string, defaults map[string]any, target any) error {
	if err := checkSectionKey(key); err != nil {
		return err
	}
	if v := reflect.ValueOf(target); target == nil || v.Kind() != reflect.Pointer || v.IsNil() {
		return fmt.Errorf("config: section %q needs a non-nil pointer to load into", key)
	}

	prefixed := make(map[string]any, len(defaults))
	for k, v := range defaults {
		prefixed[key+"."+k] = v
	}
	k, _, err := loadLayers(localFile, prefixed)
	if err != nil {
		return err
	}
	if err := k.Unmarshal(key, target); err != nil {
		return fmt.Errorf("config: unmarshalling %s: %w", key, err)
	}
	return nil
}

// checkSectionKey rejects a key that is not a single top-level name, or that names a section core
// owns, so another module can never read or shadow core's settings through LoadSection.
func checkSectionKey(key string) error {
	if key == "" || strings.Contains(key, ".") {
		return fmt.Errorf("config: section key %q must be one top-level name", key)
	}
	if coreKeys()[key] {
		return fmt.Errorf("config: %q is a core section; read it with Load", key)
	}
	return nil
}

// coreKeys returns the top-level keys of App.
func coreKeys() map[string]bool {
	keys := map[string]bool{}
	t := reflect.TypeFor[App]()
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("koanf"), ",")
		if name != "" {
			keys[name] = true
		}
	}
	return keys
}
