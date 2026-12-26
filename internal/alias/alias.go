package alias

import (
	_ "embed"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
)

const DefaultWordlistID = "en-common-v1"

const (
	defaultWordCount = 3
	defaultMinLength = 3
	defaultMaxLength = 64
	shortestWord     = 3
	longestWord      = 5
)

var ErrInvalidAlias = errors.New("invalid room alias")

//go:embed words/en-common-v1.txt
var dictionary string

//go:embed words/manifest.json
var manifest string

type Rules struct {
	WordlistID string
	WordCount  int
	MinLength  int
	MaxLength  int
}

func DefaultRules() Rules {
	return Rules{
		WordlistID: DefaultWordlistID,
		WordCount:  defaultWordCount,
		MinLength:  defaultMinLength,
		MaxLength:  defaultMaxLength,
	}
}

type Generator struct {
	rules Rules
	words []string
}

func NewGenerator(rules Rules) (*Generator, error) {
	if rules.WordlistID != DefaultWordlistID {
		return nil, fmt.Errorf("unknown alias dictionary: %w", ErrInvalidAlias)
	}
	if rules.WordCount < 1 || rules.MinLength < 1 || rules.MaxLength < rules.MinLength {
		return nil, fmt.Errorf("alias length limits: %w", ErrInvalidAlias)
	}
	// Check the maximum with division before multiplying by the word count.
	hyphens := rules.WordCount - 1
	if hyphens > rules.MaxLength || rules.WordCount > (rules.MaxLength-hyphens)/longestWord ||
		rules.WordCount*shortestWord+hyphens < rules.MinLength {
		return nil, fmt.Errorf("word count incompatible with alias length limits: %w", ErrInvalidAlias)
	}
	return &Generator{rules: rules, words: strings.Fields(dictionary)}, nil
}

func (g *Generator) GenerateWord() string {
	return g.words[rand.IntN(len(g.words))]
}

func (g *Generator) Generate() string {
	words := make([]string, g.rules.WordCount)
	for i := range words {
		words[i] = g.GenerateWord()
	}
	return strings.Join(words, "-")
}

func Normalize(raw string) (string, error) {
	return normalize(raw, defaultMinLength, defaultMaxLength)
}

func (g *Generator) Normalize(raw string) (string, error) {
	return normalize(raw, g.rules.MinLength, g.rules.MaxLength)
}

func normalize(raw string, minLength, maxLength int) (string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) < minLength || len(raw) > maxLength {
		return "", fmt.Errorf("alias length: %w", ErrInvalidAlias)
	}
	separator := true
	for i := range len(raw) {
		switch b := raw[i]; {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
			separator = false
		case b == '-' && !separator:
			separator = true
		default:
			return "", fmt.Errorf("alias characters: %w", ErrInvalidAlias)
		}
	}
	if separator {
		return "", fmt.Errorf("trailing alias separator: %w", ErrInvalidAlias)
	}
	return strings.ToLower(raw), nil
}
