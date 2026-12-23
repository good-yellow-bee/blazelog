package privacy

import "testing"

func TestMaskFieldsKeepsOnlyAShopVersion(t *testing.T) {
	for value, want := range map[string]string{
		"1.7.8.11":                 "1.7.8.11",
		"8.2.9":                    "8.2.9",
		"203.0.113.9":              IP,
		"jan.kowalski@example.com": Email,
	} {
		got := Default().MaskFields(map[string]any{"prestashop_version": value})["prestashop_version"]
		if got != want {
			t.Errorf("%q became %v, want %q", value, got, want)
		}
	}
}
