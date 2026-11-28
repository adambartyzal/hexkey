package render

import (
	"fmt"
	"regexp"
	"strings"
)

type alertSpec struct {
	Key     string // "note", "tip", "important", "warning", "caution"
	Label   string // "Note", "Tip", "Important", "Warning", "Caution"
	R, G, B int    // GitHub light-mode RGB for PDF
	SVGPath string // 16x16 Octicon-style SVG path
}

func (a alertSpec) iconSVG() []byte {
	return []byte(fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="48" height="48" viewBox="0 0 16 16" fill="rgb(%d,%d,%d)">%s</svg>`,
		a.R, a.G, a.B, a.SVGPath,
	))
}

var githubAlerts = map[string]alertSpec{
	"NOTE": {
		Key:     "note",
		Label:   "Note",
		R:       9,
		G:       105,
		B:       218,
		SVGPath: `<path d="M0 8a8 8 0 1 1 16 0A8 8 0 0 1 0 8Zm8-6.5a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13ZM6.5 7.75A.75.75 0 0 1 7.25 7h1a.75.75 0 0 1 .75.75v2.75h.25a.75.75 0 0 1 0 1.5h-2a.75.75 0 0 1 0-1.5h.25v-2h-.25a.75.75 0 0 1-.75-.75ZM8 6a1 1 0 1 1 0-2 1 1 0 0 1 0 2Z"/>`,
	},
	"TIP": {
		Key:     "tip",
		Label:   "Tip",
		R:       26,
		G:       127,
		B:       55,
		SVGPath: `<path d="M8 1.5c-2.363 0-4 1.69-4 3.75 0 .984.424 1.625.984 2.304l.214.253c.223.264.47.556.673.848.284.411.537.896.621 1.49a.75.75 0 0 1-1.484.211c-.04-.282-.163-.547-.37-.847a8.456 8.456 0 0 0-.542-.68c-.084-.1-.173-.205-.268-.32C3.201 7.75 2.5 6.766 2.5 5.25 2.5 2.31 4.863 0 8 0s5.5 2.31 5.5 5.25c0 1.516-.701 2.5-1.328 3.259-.095.115-.184.22-.268.319-.207.245-.383.453-.541.681-.208.3-.33.565-.37.847a.751.751 0 0 1-1.485-.212c.084-.593.337-1.078.621-1.489.203-.292.45-.584.673-.848.075-.088.147-.173.213-.253.561-.679.985-1.32.985-2.304 0-2.06-1.637-3.75-4-3.75ZM5.75 12h4.5a.75.75 0 0 1 0 1.5h-4.5a.75.75 0 0 1 0-1.5ZM6 15.25a.75.75 0 0 1 .75-.75h2.5a.75.75 0 0 1 0 1.5h-2.5a.75.75 0 0 1-.75-.75Z"/>`,
	},
	"IMPORTANT": {
		Key:     "important",
		Label:   "Important",
		R:       130,
		G:       80,
		B:       223,
		SVGPath: `<path d="M0 1.75C0 .784.784 0 1.75 0h12.5C15.216 0 16 .784 16 1.75v9.5A1.75 1.75 0 0 1 14.25 13H8.06l-2.573 2.573A1.458 1.458 0 0 1 3 14.543V13H1.75A1.75 1.75 0 0 1 0 11.25Zm1.75-.25a.25.25 0 0 0-.25.25v9.5c0 .138.112.25.25.25h2a.75.75 0 0 1 .75.75v2.19l2.72-2.72a.749.749 0 0 1 .53-.22h6.5a.25.25 0 0 0 .25-.25v-9.5a.25.25 0 0 0-.25-.25Zm7 2.25v2.5a.75.75 0 0 1-1.5 0v-2.5a.75.75 0 0 1 1.5 0ZM9 9a1 1 0 1 1-2 0 1 1 0 0 1 2 0Z"/>`,
	},
	"WARNING": {
		Key:     "warning",
		Label:   "Warning",
		R:       154,
		G:       103,
		B:       0,
		SVGPath: `<path d="M6.457 1.047c.659-1.234 2.427-1.234 3.086 0l6.082 11.378A1.75 1.75 0 0 1 14.082 15H1.918a1.75 1.75 0 0 1-1.543-2.575Zm1.763.707a.25.25 0 0 0-.44 0L1.698 13.132a.25.25 0 0 0 .22.368h12.164a.25.25 0 0 0 .22-.368Zm.53 3.996v2.5a.75.75 0 0 1-1.5 0v-2.5a.75.75 0 0 1 1.5 0ZM9 11a1 1 0 1 1-2 0 1 1 0 0 1 2 0Z"/>`,
	},
	"CAUTION": {
		Key:     "caution",
		Label:   "Caution",
		R:       207,
		G:       34,
		B:       46,
		SVGPath: `<path d="M4.47.22A.749.749 0 0 1 5 0h6c.199 0 .389.079.53.22l4.25 4.25c.141.14.22.331.22.53v6a.749.749 0 0 1-.22.53l-4.25 4.25A.749.749 0 0 1 11 16H5a.749.749 0 0 1-.53-.22L.22 11.53A.749.749 0 0 1 0 11V5c0-.199.079-.389.22-.53Zm.84 1.28L1.5 5.31v5.38l3.81 3.81h5.38l3.81-3.81V5.31L10.69 1.5ZM8 4a.75.75 0 0 1 .75.75v3.5a.75.75 0 0 1-1.5 0v-3.5A.75.75 0 0 1 8 4Zm0 8a1 1 0 1 1 0-2 1 1 0 0 1 0 2Z"/>`,
	},
}

var reAlertPrefix = regexp.MustCompile(`^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:[ \t]+|\r?\n|$)`)

// parseAlertPrefix checks if text starts with a GitHub alert marker like "[!WARNING] ".
// Returns the alert spec and the length of the matched prefix to strip.
func parseAlertPrefix(s string) (alertSpec, int, bool) {
	loc := reAlertPrefix.FindStringSubmatchIndex(s)
	if loc == nil {
		return alertSpec{}, 0, false
	}
	kind := s[loc[2]:loc[3]]
	spec, ok := githubAlerts[kind]
	return spec, loc[1], ok
}

var reHTMLAlertBlockquote = regexp.MustCompile(`(?s)<blockquote>\s*<p>\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\](?:<br\s*/?>|\s)+`)

// transformHTMLAlerts converts GitHub alert blockquotes into styled HTML callouts.
func transformHTMLAlerts(rendered []byte) []byte {
	s := string(rendered)
	for {
		loc := reHTMLAlertBlockquote.FindStringSubmatchIndex(s)
		if loc == nil {
			break
		}
		kind := s[loc[2]:loc[3]]
		spec, ok := githubAlerts[kind]
		if !ok {
			break
		}

		// Find the matching closing </blockquote> for this alert.
		closeIdx := findMatchingBlockquoteClose(s, loc[1])
		if closeIdx < 0 {
			break
		}

		header := `<div class="markdown-alert markdown-alert-` + spec.Key + `">` +
			`<p class="markdown-alert-title"><svg viewBox="0 0 16 16" width="16" height="16" fill="currentColor" aria-hidden="true">` +
			spec.SVGPath + `</svg>` + spec.Label + `</p><p>`

		s = s[:loc[0]] + header + s[loc[1]:closeIdx] + `</div>` + s[closeIdx+len("</blockquote>"):]
	}
	return []byte(s)
}

func findMatchingBlockquoteClose(s string, start int) int {
	depth := 1
	pos := start
	for pos < len(s) {
		nextOpen := strings.Index(s[pos:], "<blockquote>")
		nextClose := strings.Index(s[pos:], "</blockquote>")
		if nextClose < 0 {
			return -1
		}
		if nextOpen >= 0 && nextOpen < nextClose {
			depth++
			pos += nextOpen + len("<blockquote>")
		} else {
			depth--
			if depth == 0 {
				return pos + nextClose
			}
			pos += nextClose + len("</blockquote>")
		}
	}
	return -1
}
