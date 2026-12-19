package alias

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDictionary(t *testing.T) {
	var metadata struct {
		ID, Source, License string
		Count               int
	}
	if err := json.Unmarshal([]byte(manifest), &metadata); err != nil {
		t.Fatal(err)
	}
	generator, err := NewGenerator(DefaultRules())
	if err != nil {
		t.Fatal(err)
	}
	if metadata.ID != DefaultWordlistID || metadata.License != "CC-BY-4.0" ||
		!strings.HasPrefix(metadata.Source, "https://www.eff.org/") || len(generator.words) != metadata.Count || metadata.Count != 1294 {
		t.Fatalf("invalid dictionary provenance: %+v", metadata)
	}
	seen := checkWords(t, generator.words)

	got := generator.Generate()
	if normalized, err := generator.Normalize(got); err != nil || normalized != got {
		t.Fatalf("generated alias = %q, err = %v", got, err)
	}
	words := strings.Split(got, "-")
	if len(words) != 3 {
		t.Fatalf("wrong number of words: %q", got)
	}
	for _, word := range words {
		if !seen[word] {
			t.Fatalf("alias contains unknown word %q", word)
		}
	}
}

func checkWords(t *testing.T, words []string) map[string]bool {
	t.Helper()
	seen := make(map[string]bool)
	for _, word := range words {
		if word == "gore" || len(word) < 3 || len(word) > 5 || seen[word] {
			t.Fatalf("invalid dictionary word %q", word)
		}
		for _, letter := range word {
			if letter < 'a' || letter > 'z' {
				t.Fatalf("invalid dictionary character %q", letter)
			}
		}
		seen[word] = true
	}

	return seen
}

func TestNormalize(t *testing.T) {
	if value, err := Normalize("  Quiet-blue-21 \n"); err != nil || value != "quiet-blue-21" {
		t.Fatalf("normalize = %q, %v", value, err)
	}
	for _, invalid := range []string{"ab", "-room", "room-", "x--y", "x/y", "x y", "x_1", "Key", strings.Repeat("a", 65)} {
		if _, err := Normalize(invalid); !errors.Is(err, ErrInvalidAlias) {
			t.Errorf("normalize(%q) = %v, want invalid alias", invalid, err)
		}
	}
	for _, rules := range []Rules{
		{WordlistID: "unknown", WordCount: 3, MinLength: 3, MaxLength: 64},
		{WordlistID: DefaultWordlistID, WordCount: 0, MinLength: 3, MaxLength: 64},
		{WordlistID: DefaultWordlistID, WordCount: 3, MinLength: 18, MaxLength: 64},
		{WordlistID: DefaultWordlistID, WordCount: 3, MinLength: 3, MaxLength: 15},
	} {
		if _, err := NewGenerator(rules); err == nil {
			t.Errorf("invalid rules accepted: %+v", rules)
		}
	}
}
