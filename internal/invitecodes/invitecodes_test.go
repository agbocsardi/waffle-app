package invitecodes

import (
	"strings"
	"testing"
)

func TestGenerate(t *testing.T) {
	code, err := Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if code == "" {
		t.Fatal("expected non-empty code")
	}

	parts := strings.Split(code, "-")
	if len(parts) != 3 {
		t.Fatalf("expected 3 word parts, got %d: %q", len(parts), code)
	}
	for _, part := range parts {
		if part == "" {
			t.Fatalf("empty word part in code: %q", code)
		}
		if strings.ToLower(part) != part {
			t.Fatalf("word not lowercase in code: %q", code)
		}
	}
}

func TestGenerateDifferentCodes(t *testing.T) {
	codes := make(map[string]bool)
	for i := 0; i < 50; i++ {
		code, err := Generate()
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		codes[code] = true
	}
	if len(codes) < 45 {
		t.Fatalf("expected many unique codes, got %d unique out of 50", len(codes))
	}
}

func TestWordListLoaded(t *testing.T) {
	if len(words) != 2048 {
		t.Fatalf("expected 2048 words, got %d", len(words))
	}
	seen := make(map[string]bool)
	for _, w := range words {
		if seen[w] {
			t.Fatalf("duplicate word: %q", w)
		}
		seen[w] = true
	}
}
