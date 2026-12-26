package privacy

import "testing"

func TestShortTextsMeetCustomPatterns(t *testing.T) {
	m, err := New([]CustomPattern{{Name: "code", Pattern: `Q7X`}})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.MaskText("Q7X"); got != Secret {
		t.Errorf("got %q", got)
	}
}

// Keys that mask to the same text must leave the same value every time.
func TestCollidingMaskedKeysAreStable(t *testing.T) {
	m := Default()
	fields := map[string]any{"a@example.com": "1", "b@example.com": "2", "c@example.com": "3"}
	labels := map[string]string{"a@example.com": "1", "b@example.com": "2", "c@example.com": "3"}
	for range 50 {
		if got := m.MaskFields(fields)[Email]; got != "3" {
			t.Fatalf("field %v", got)
		}
		if got := m.MaskLabels(labels)[Email]; got != "3" {
			t.Fatalf("label %v", got)
		}
	}
}
