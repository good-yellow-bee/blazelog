package config

import (
	"fmt"
	"reflect"
	"strings"

	"gopkg.in/yaml.v3"
)

// UnknownKeys lists the keys in a YAML document that target, a pointer to a config struct, has no field for.
func UnknownKeys(data []byte, target any) ([]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	return unknownKeys(doc.Content[0], reflect.TypeOf(target), ""), nil
}

// UnknownKeysHint returns text for the end of an error message that a misspelled key may have caused.
func UnknownKeysHint(keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	return "; the config file has unknown keys: " + strings.Join(keys, ", ")
}

func unknownKeys(node *yaml.Node, t reflect.Type, path string) []string {
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	var found []string
	switch {
	case t.Kind() == reflect.Slice && node.Kind == yaml.SequenceNode:
		for i, item := range node.Content {
			found = append(found, unknownKeys(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i))...)
		}
	case t.Kind() == reflect.Struct && node.Kind == yaml.MappingNode:
		fields := yamlFields(t)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Value == "<<" {
				found = append(found, unknownKeys(value, t, path)...)
				continue
			}
			keyPath := strings.TrimPrefix(path+"."+key.Value, ".")
			field, ok := fields[key.Value]
			if !ok {
				found = append(found, fmt.Sprintf("%s (line %d)", keyPath, key.Line))
				continue
			}
			found = append(found, unknownKeys(value, field, keyPath)...)
		}
	}
	return found
}

func yamlFields(t reflect.Type) map[string]reflect.Type {
	fields := make(map[string]reflect.Type)
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		fields[name] = field.Type
	}
	return fields
}
