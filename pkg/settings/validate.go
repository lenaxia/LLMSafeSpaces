// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package settings

import (
	"fmt"
	"regexp"
	"strings"
)

// Validate checks that value is valid for the given setting definition.
// Returns nil if valid, or a descriptive error.
func Validate(def SettingDef, value any) error {
	switch def.Type {
	case TypeBool:
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("key %q: expected bool, got %T", def.Key, value)
		}
	case TypeInt:
		n, ok := toInt(value)
		if !ok {
			return fmt.Errorf("key %q: expected int, got %T", def.Key, value)
		}
		if def.Min != nil && n < *def.Min {
			return fmt.Errorf("key %q: value %d below minimum %d", def.Key, n, *def.Min)
		}
		if def.Max != nil && n > *def.Max {
			return fmt.Errorf("key %q: value %d above maximum %d", def.Key, n, *def.Max)
		}
	case TypeString:
		s, ok := value.(string)
		if !ok {
			return fmt.Errorf("key %q: expected string, got %T", def.Key, value)
		}
		if def.Pattern != "" {
			re, err := regexp.Compile(def.Pattern)
			if err != nil {
				return fmt.Errorf("key %q: invalid pattern %q: %w", def.Key, def.Pattern, err)
			}
			if !re.MatchString(s) {
				return fmt.Errorf("key %q: value %q does not match pattern %q", def.Key, s, def.Pattern)
			}
		}
		// #2152's SSRF finding: the ask-notify webhook URL is POSTed
		// from the API pod, so an internal destination is refused at
		// WRITE time too — the schema pattern above only checks shape
		// (^https?://), it cannot see address ranges. The static guard
		// here (offline: literal IPs, loopback aliases, cluster names);
		// the delivery worker re-validates per pass and resolves
		// hostnames (the setting is re-read every pass).
		if def.Key == "notifyAskWebhookURL" && s != "" {
			if err := ValidateAskWebhookURL(s); err != nil {
				return fmt.Errorf("key %q: %w", def.Key, err)
			}
		}
		if def.RejectMutableTags {
			if err := validateImageRefPinned(s); err != nil {
				return fmt.Errorf("key %q: %w", def.Key, err)
			}
		}
	case TypeEnum:
		s, ok := value.(string)
		if !ok {
			return fmt.Errorf("key %q: expected string for enum, got %T", def.Key, value)
		}
		found := false
		for _, e := range def.Enum {
			if s == e {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("key %q: value %q not in allowed values %v", def.Key, s, def.Enum)
		}
	case TypeStrings:
		var items []string
		switch v := value.(type) {
		case []string:
			items = v
		case []any:
			for i, item := range v {
				s, ok := item.(string)
				if !ok {
					return fmt.Errorf("key %q: element %d is %T, expected string", def.Key, i, item)
				}
				items = append(items, s)
			}
		default:
			return fmt.Errorf("key %q: expected []string, got %T", def.Key, value)
		}
		if err := validateStringsVocabulary(def, items); err != nil {
			return err
		}
	default:
		return fmt.Errorf("key %q: unknown type %q", def.Key, def.Type)
	}
	return nil
}

// validateStringsVocabulary rejects TypeStrings elements outside a
// non-empty def.Enum. The error is self-teaching: it names every
// rejected value AND the full valid vocabulary, so the caller (the
// admin UI toast, an MCP tool, a curl) can correct the write without
// reading source. Free-form lists (empty Enum) are unaffected.
func validateStringsVocabulary(def SettingDef, items []string) error {
	if len(def.Enum) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(def.Enum))
	for _, e := range def.Enum {
		allowed[e] = true
	}
	var unknown []string
	for _, it := range items {
		if !allowed[it] {
			unknown = append(unknown, fmt.Sprintf("%q", it))
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	msg := fmt.Sprintf("key %q: unknown value(s) %s; valid values: %s",
		def.Key, strings.Join(unknown, ", "), strings.Join(def.Enum, ", "))
	if len(def.Locked) > 0 {
		msg += fmt.Sprintf(" (%s always included)", strings.Join(def.Locked, ", "))
	}
	return fmt.Errorf("%s", msg)
}

// toInt converts a value to int, handling float64 (from JSON) and int.
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if n == float64(int(n)) {
			return int(n), true
		}
		return 0, false
	default:
		return 0, false
	}
}
