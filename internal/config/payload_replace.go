package config

import (
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// PayloadReplaceRule applies ordered literal or RE2 replacements to existing
// text in the final upstream payload. It runs after override rules and before
// filter rules.
type PayloadReplaceRule struct {
	Models       []PayloadModelRule   `yaml:"models" json:"models"`
	Target       PayloadReplaceTarget `yaml:"target" json:"target"`
	Replacements []PayloadReplacement `yaml:"replacements" json:"replacements"`
}

// PayloadReplaceTarget selects role-based text positions or existing JSON paths.
// Paths are relative to the provider payload root and are mutually exclusive with
// role, positions, and all.
type PayloadReplaceTarget struct {
	Role      string   `yaml:"role,omitempty" json:"role,omitempty"`
	Positions []int    `yaml:"positions,omitempty" json:"positions,omitempty"`
	All       bool     `yaml:"all,omitempty" json:"all,omitempty"`
	Paths     []string `yaml:"paths,omitempty" json:"paths,omitempty"`
}

// PayloadReplacement is either a one-entry literal map ({"old":"new"}) or a
// regex object ({"pattern":"...","replacement":"..."}).
type PayloadReplacement map[string]string

// UnmarshalYAML preserves replacement order through the enclosing slice and
// rejects implicit numeric or boolean coercion.
func (r *PayloadReplacement) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("payload replacement must be a mapping")
	}
	if len(node.Content) == 4 {
		values := make(map[string]string, 2)
		for index := 0; index < 2; index++ {
			keyNode := node.Content[index*2]
			valueNode := node.Content[index*2+1]
			if keyNode.Kind != yaml.ScalarNode || keyNode.Tag != "!!str" || valueNode.Kind != yaml.ScalarNode || valueNode.Tag != "!!str" {
				return fmt.Errorf("payload replacement pattern and replacement must be strings")
			}
			values[keyNode.Value] = valueNode.Value
		}
		if pattern, patternOK := values["pattern"]; patternOK {
			if replacement, replacementOK := values["replacement"]; replacementOK {
				*r = PayloadReplacement{"pattern": pattern, "replacement": replacement}
				return nil
			}
		}
	}
	if len(node.Content) != 2 {
		return fmt.Errorf("payload replacement must contain exactly one literal mapping or pattern/replacement")
	}
	from, to := node.Content[0], node.Content[1]
	if from.Kind != yaml.ScalarNode || from.Tag != "!!str" || to.Kind != yaml.ScalarNode || to.Tag != "!!str" {
		return fmt.Errorf("payload replacement literal source and destination must be strings")
	}
	*r = PayloadReplacement{from.Value: to.Value}
	return nil
}

// UnmarshalJSON enforces the same string-only contract as YAML.
func (r *PayloadReplacement) UnmarshalJSON(data []byte) error {
	var values map[string]any
	if err := json.Unmarshal(data, &values); err != nil {
		return fmt.Errorf("decode payload replacement: %w", err)
	}
	if len(values) == 2 {
		pattern, patternOK := values["pattern"].(string)
		replacement, replacementOK := values["replacement"].(string)
		if patternOK && replacementOK {
			*r = PayloadReplacement{"pattern": pattern, "replacement": replacement}
			return nil
		}
	}
	if len(values) != 1 {
		return fmt.Errorf("payload replacement must contain exactly one literal mapping or pattern/replacement")
	}
	for source, value := range values {
		replacement, ok := value.(string)
		if !ok {
			return fmt.Errorf("payload replacement destination must be a string")
		}
		*r = PayloadReplacement{source: replacement}
		return nil
	}
	return fmt.Errorf("payload replacement must not be empty")
}

// Resolve returns the configured source and replacement, and whether source is
// a Go RE2 regular expression.
func (r PayloadReplacement) Resolve() (source, replacement string, isRegex bool, ok bool) {
	if pattern, exists := r["pattern"]; exists {
		replacement, replacementExists := r["replacement"]
		if !replacementExists || strings.TrimSpace(pattern) == "" {
			return "", "", false, false
		}
		return pattern, replacement, true, true
	}
	if len(r) != 1 {
		return "", "", false, false
	}
	for from, to := range r {
		if strings.TrimSpace(from) == "" {
			return "", "", false, false
		}
		return from, to, false, true
	}
	return "", "", false, false
}

// Validate checks role/path selection and replacement shape.
func (r PayloadReplaceRule) Validate() error {
	if len(r.Target.Paths) > 0 {
		if r.Target.Role != "" || r.Target.All || len(r.Target.Positions) > 0 {
			return fmt.Errorf("target.paths and role selectors are mutually exclusive")
		}
		for _, path := range r.Target.Paths {
			if strings.TrimSpace(path) == "" {
				return fmt.Errorf("target.paths must contain non-empty paths")
			}
		}
	} else {
		switch r.Target.Role {
		case "system", "developer", "user":
		default:
			return fmt.Errorf("target.role must be system, developer, or user")
		}
		if r.Target.All {
			if len(r.Target.Positions) != 0 {
				return fmt.Errorf("target.all and target.positions are mutually exclusive")
			}
		} else if len(r.Target.Positions) == 0 {
			return fmt.Errorf("target.positions must not be empty unless target.all is true")
		}
		for _, position := range r.Target.Positions {
			if position < 1 {
				return fmt.Errorf("target.positions must be positive one-based positions")
			}
		}
	}
	if len(r.Replacements) == 0 {
		return fmt.Errorf("replacements must not be empty")
	}
	for _, replacement := range r.Replacements {
		if _, _, _, ok := replacement.Resolve(); !ok {
			return fmt.Errorf("invalid payload replacement")
		}
	}
	return nil
}

// ClonePayloadReplaceRules returns a deep copy suitable for config snapshots.
func ClonePayloadReplaceRules(rules []PayloadReplaceRule) []PayloadReplaceRule {
	if len(rules) == 0 {
		return nil
	}
	out := make([]PayloadReplaceRule, len(rules))
	for i := range rules {
		out[i].Models = append([]PayloadModelRule(nil), rules[i].Models...)
		out[i].Target.Positions = append([]int(nil), rules[i].Target.Positions...)
		out[i].Target.Paths = append([]string(nil), rules[i].Target.Paths...)
		out[i].Replacements = make([]PayloadReplacement, len(rules[i].Replacements))
		for j := range rules[i].Replacements {
			out[i].Replacements[j] = make(PayloadReplacement, len(rules[i].Replacements[j]))
			for key, value := range rules[i].Replacements[j] {
				out[i].Replacements[j][key] = value
			}
		}
	}
	return out
}
