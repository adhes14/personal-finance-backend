package auth

import (
	"strings"
	"testing"
)

func TestDefaultCategoryTaxonomy(t *testing.T) {
	requiredTypes := map[string]bool{
		"income":     false,
		"expense":    false,
		"savings":    false,
		"investment": false,
		"debt":       false,
	}

	parentsByType := make(map[string]map[string]bool)

	for _, spec := range defaultCategoryTaxonomy {
		if _, ok := requiredTypes[spec.Type]; !ok {
			t.Fatalf("unexpected category type %q", spec.Type)
		}
		requiredTypes[spec.Type] = true

		name := strings.TrimSpace(spec.Name)
		if name == "" {
			t.Fatalf("empty parent category name for type %q", spec.Type)
		}
		if parentsByType[spec.Type] == nil {
			parentsByType[spec.Type] = make(map[string]bool)
		}
		key := strings.ToLower(name)
		if parentsByType[spec.Type][key] {
			t.Fatalf("duplicate parent category %q in type %q", spec.Name, spec.Type)
		}
		parentsByType[spec.Type][key] = true

		seenSubs := make(map[string]bool)
		for _, sub := range spec.Subcategories {
			subTrim := strings.TrimSpace(sub)
			if subTrim == "" {
				t.Fatalf("empty subcategory under %q (%s)", spec.Name, spec.Type)
			}
			subKey := strings.ToLower(subTrim)
			if seenSubs[subKey] {
				t.Fatalf("duplicate subcategory %q under %q (%s)", sub, spec.Name, spec.Type)
			}
			seenSubs[subKey] = true
		}
	}

	for typ, found := range requiredTypes {
		if !found {
			t.Fatalf("missing required category type %q in default taxonomy", typ)
		}
	}
}
