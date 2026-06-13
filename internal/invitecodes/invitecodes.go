package invitecodes

import (
	"crypto/rand"
	_ "embed"
	"fmt"
	"math/big"
	"strings"
)

//go:embed words.txt
var wordsRaw string

var words []string

func init() {
	for _, w := range strings.Fields(wordsRaw) {
		w = strings.TrimSpace(w)
		if w != "" {
			words = append(words, w)
		}
	}
}

// Generate returns a human-readable invite code like "happy-blue-waffle".
func Generate() (string, error) {
	if len(words) == 0 {
		return "", fmt.Errorf("word list is empty")
	}

	parts := make([]string, 3)
	max := big.NewInt(int64(len(words)))
	for i := range parts {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("generate random word: %w", err)
		}
		parts[i] = words[n.Int64()]
	}
	return strings.Join(parts, "-"), nil
}
