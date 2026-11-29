package web

import (
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"hexkey/internal/store"
)

// DocEntry represents a Markdown document found in contentDir.
type DocEntry struct {
	Path    string // relative slash path, e.g. "Šablona.md" or "sub/guide.md"
	Title   string // human-readable title
	URL     string // wiki-style URL without .md, e.g. "/Šablona"
	Checked bool   // used by admin permissions UI
}

// listAllMarkdownDocs walks contentDir and returns all non-hidden .md files
// (excluding root index.md) sorted alphabetically.
func (s *Server) listAllMarkdownDocs() []DocEntry {
	var docs []DocEntry
	_ = filepath.WalkDir(s.contentDir, func(fullPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if fullPath != s.contentDir && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || !strings.EqualFold(filepath.Ext(name), ".md") {
			return nil
		}
		rel, err := filepath.Rel(s.contentDir, fullPath)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if strings.EqualFold(relSlash, "index.md") {
			return nil
		}
		src, _ := os.ReadFile(fullPath)
		docs = append(docs, DocEntry{
			Path:  relSlash,
			Title: s.documentTitle(relSlash, src, false),
			URL:   "/" + strings.TrimSuffix(relSlash, path.Ext(relSlash)),
		})
		return nil
	})
	sort.Slice(docs, func(i, j int) bool {
		return strings.ToLower(docs[i].Path) < strings.ToLower(docs[j].Path)
	})
	return docs
}

func (s *Server) allowedDocSet(u *store.User) map[string]bool {
	if u == nil || u.CanViewAll() || s.store == nil {
		return nil
	}
	docs, err := s.store.GetAllowedDocs(u.ID)
	if err != nil {
		return map[string]bool{}
	}
	set := make(map[string]bool, len(docs))
	for _, d := range docs {
		set[d] = true
	}
	return set
}

func (s *Server) canAccessMarkdown(u *store.User, mdRel string) bool {
	if s.store == nil || u == nil || u.CanViewAll() {
		return true
	}
	allowed := s.allowedDocSet(u)
	return allowed[mdRel]
}

var (
	reMDAssetLink  = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	reHTMLAssetSrc = regexp.MustCompile(`(?i)<img\b[^>]*\bsrc\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	reMDInlineLink = regexp.MustCompile(`\[[^\]]+\]\(([^)#\s]+)(?:#[^)]*)?\)`)
)

// canAccessAsset checks whether assetRel is referenced by at least one Markdown
// document that user u is allowed to read.
func (s *Server) canAccessAsset(u *store.User, assetRel string) bool {
	if s.store == nil || u == nil || u.CanViewAll() {
		return true
	}
	docs, err := s.store.GetAllowedDocs(u.ID)
	if err != nil || len(docs) == 0 {
		return false
	}
	want := path.Clean(assetRel)
	for _, docPath := range docs {
		src, err := s.readFile(docPath)
		if err != nil {
			continue
		}
		docDir := path.Dir(docPath)
		if docDir == "." {
			docDir = ""
		}
		for _, ref := range extractAssetRefs(string(src)) {
			resolved := resolveRelRef(docDir, ref)
			if resolved == want {
				return true
			}
		}
	}
	return false
}

func extractAssetRefs(mdText string) []string {
	var refs []string
	for _, m := range reMDAssetLink.FindAllStringSubmatch(mdText, -1) {
		if len(m) >= 2 && m[1] != "" {
			refs = append(refs, m[1])
		}
	}
	for _, m := range reHTMLAssetSrc.FindAllStringSubmatch(mdText, -1) {
		if len(m) >= 3 {
			if m[1] != "" {
				refs = append(refs, m[1])
			} else if m[2] != "" {
				refs = append(refs, m[2])
			}
		}
	}
	return refs
}

func resolveRelRef(docDir, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "data:") {
		return ""
	}
	if unescaped, err := url.PathUnescape(ref); err == nil {
		ref = unescaped
	}
	if strings.HasPrefix(ref, "/") {
		return strings.TrimPrefix(path.Clean(ref), "/")
	}
	if docDir == "" {
		return strings.TrimPrefix(path.Clean("/"+ref), "/")
	}
	return strings.TrimPrefix(path.Clean("/"+path.Join(docDir, ref)), "/")
}

// buildFilteredIndex builds the index Markdown for the given user.
//   - If auth is off or user is admin: returns content/index.md (or an auto-generated list if missing).
//   - If user is non-admin: filters content/index.md to only show links to allowed docs,
//     and appends any allowed docs not linked in index.md.
func (s *Server) buildFilteredIndex(u *store.User) []byte {
	indexSrc, err := s.readFile("index.md")
	hasIndex := err == nil

	if s.store == nil || u == nil || u.CanViewAll() {
		if hasIndex {
			return indexSrc
		}
		return s.autoIndexMarkdown(s.listAllMarkdownDocs())
	}

	allowed := s.allowedDocSet(u)
	allDocs := s.listAllMarkdownDocs()

	var allowedEntries []DocEntry
	for _, d := range allDocs {
		if allowed[d.Path] {
			allowedEntries = append(allowedEntries, d)
		}
	}

	if !hasIndex {
		return s.autoIndexMarkdown(allowedEntries)
	}

	// Filter lines of index.md: keep non-link lines, and only keep list-item link lines
	// pointing to allowed documents (or external URLs).
	linkedAllowed := make(map[string]bool)
	var kept []string
	for _, line := range strings.Split(string(indexSrc), "\n") {
		trimmed := strings.TrimSpace(line)
		if isListItemLine(trimmed) {
			matches := reMDInlineLink.FindAllStringSubmatch(line, -1)
			if len(matches) > 0 {
				lineAllowed := false
				for _, m := range matches {
					target := strings.TrimSpace(m[1])
					if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
						lineAllowed = true
						continue
					}
					relTarget := resolveRelRef("", target)
					if mdRel, _, ok := s.resolveMarkdown(relTarget); ok && allowed[mdRel] {
						lineAllowed = true
						linkedAllowed[mdRel] = true
					}
				}
				if !lineAllowed {
					continue
				}
			}
		}
		kept = append(kept, line)
	}

	// Append any allowed docs that were not already linked in index.md.
	var extra []DocEntry
	for _, d := range allowedEntries {
		if !linkedAllowed[d.Path] {
			extra = append(extra, d)
		}
	}
	if len(extra) > 0 {
		if len(kept) > 0 && strings.TrimSpace(kept[len(kept)-1]) != "" {
			kept = append(kept, "")
		}
		for _, d := range extra {
			linkTarget := strings.TrimPrefix(d.URL, "/")
			kept = append(kept, "- ["+d.Title+"]("+linkTarget+")")
		}
	}

	return []byte(strings.Join(kept, "\n"))
}

func isListItemLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ")
}

func (s *Server) autoIndexMarkdown(docs []DocEntry) []byte {
	var b strings.Builder
	b.WriteString("# ")
	b.WriteString(s.currentSiteName())
	b.WriteString("\n\n")
	if len(docs) == 0 {
		b.WriteString("*No documents available.*\n")
		return []byte(b.String())
	}
	for _, d := range docs {
		b.WriteString("- [")
		b.WriteString(d.Title)
		b.WriteString("](")
		b.WriteString(strings.TrimPrefix(d.URL, "/"))
		b.WriteString(")\n")
	}
	return []byte(b.String())
}
