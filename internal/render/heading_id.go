package render

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
)

// githubIDs generates GitHub-compatible heading anchor IDs that preserve
// Unicode letters (including Czech diacritics) so TOC links like
// "#1-předpříprava" and "#11-co-budeme-potřebovat" resolve properly.
type githubIDs struct {
	used map[string]int
}

func newGitHubIDs() parser.IDs {
	return &githubIDs{used: make(map[string]int)}
}

func (g *githubIDs) Generate(value []byte, _ ast.NodeKind) []byte {
	slug := slugifyGitHub(string(value))
	if slug == "" {
		slug = "section"
	}

	if count, exists := g.used[slug]; exists {
		g.used[slug] = count + 1
		unique := fmt.Sprintf("%s-%d", slug, count)
		g.used[unique] = 1
		return []byte(unique)
	}
	g.used[slug] = 1
	return []byte(slug)
}

func (g *githubIDs) Put(value []byte) {
	g.used[string(value)] = 1
}

func slugifyGitHub(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	var b strings.Builder
	b.Grow(len(s))

	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == ' ' || r == '-':
			b.WriteByte('-')
		case r == '_':
			b.WriteByte('_')
		}
	}
	return b.String()
}
