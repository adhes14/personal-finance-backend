package auth

import (
	"strings"
	"testing"
)

func TestNormalizeLocale(t *testing.T) {
	cases := map[string]string{
		"":       "en",
		"en":     "en",
		"en-US":  "en",
		"es":     "es-419",
		"es-419": "es-419",
		"es_BO":  "es-419",
		"it":     "it",
		"it-IT":  "it",
		"fr-FR":  "en",
	}
	for in, want := range cases {
		if got := NormalizeLocale(in); got != want {
			t.Fatalf("NormalizeLocale(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDefaultCategoryTaxonomies(t *testing.T) {
	requiredLocales := []string{"en", "es-419", "it"}
	requiredSystemKeys := []string{
		SystemKeyFinancingCosts,
		SystemKeyLoanInterest,
		SystemKeyDebtInsurance,
	}

	for _, locale := range requiredLocales {
		taxonomy, ok := defaultCategoryTaxonomies[locale]
		if !ok {
			t.Fatalf("missing taxonomy for locale %q", locale)
		}

		requiredTypes := map[string]bool{
			"income":     false,
			"expense":    false,
			"savings":    false,
			"investment": false,
			"debt":       false,
		}
		foundSystemKeys := make(map[string]bool)
		parentsByType := make(map[string]map[string]bool)

		for _, spec := range taxonomy {
			if _, ok := requiredTypes[spec.Type]; !ok {
				t.Fatalf("[%s] unexpected category type %q", locale, spec.Type)
			}
			requiredTypes[spec.Type] = true

			if spec.SystemKey != "" {
				foundSystemKeys[spec.SystemKey] = true
			}

			name := strings.TrimSpace(spec.Name)
			if name == "" {
				t.Fatalf("[%s] empty parent category name for type %q", locale, spec.Type)
			}
			if parentsByType[spec.Type] == nil {
				parentsByType[spec.Type] = make(map[string]bool)
			}
			key := strings.ToLower(name)
			if parentsByType[spec.Type][key] {
				t.Fatalf("[%s] duplicate parent category %q in type %q", locale, spec.Name, spec.Type)
			}
			parentsByType[spec.Type][key] = true

			if len(spec.Subcategories) == 0 {
				t.Fatalf("[%s] parent category %q (%s) must have at least one subcategory", locale, spec.Name, spec.Type)
			}

			seenSubs := make(map[string]bool)
			for _, sub := range spec.Subcategories {
				subTrim := strings.TrimSpace(sub.Name)
				if subTrim == "" {
					t.Fatalf("[%s] empty subcategory under %q (%s)", locale, spec.Name, spec.Type)
				}
				subKey := strings.ToLower(subTrim)
				if seenSubs[subKey] {
					t.Fatalf("[%s] duplicate subcategory %q under %q (%s)", locale, sub.Name, spec.Name, spec.Type)
				}
				seenSubs[subKey] = true
				if sub.SystemKey != "" {
					foundSystemKeys[sub.SystemKey] = true
				}
			}
		}

		for typ, found := range requiredTypes {
			if !found {
				t.Fatalf("[%s] missing required category type %q in default taxonomy", locale, typ)
			}
		}
		for _, sysKey := range requiredSystemKeys {
			if !foundSystemKeys[sysKey] {
				t.Fatalf("[%s] missing required system_key %q in default taxonomy", locale, sysKey)
			}
		}
	}
}
