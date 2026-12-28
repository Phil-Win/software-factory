package autocheck

import (
	"html"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxEvidence caps what a result keeps of what it saw (R11): the checked field or a short excerpt.
const maxEvidence = 500

var (
	emailRE   = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)
	hexAddrRE = regexp.MustCompile(`0x[0-9a-fA-F]{40}`)
	base58RE  = regexp.MustCompile(`\b[1-9A-HJ-NP-Za-km-z]{32,44}\b`)
	digitsRE  = regexp.MustCompile(`\d{8,}`)
	// Field names whose values identify a person or an item: stored as [hidden].
	sensitiveFieldRE = regexp.MustCompile(`(?i)email|name|wallet|address|cert|serial|owner`)
)

// Redact hides what could identify a person or an item: e-mail addresses, wallet-like strings and runs of
// eight or more digits (certificate and serial numbers).
func Redact(s string) string {
	s = emailRE.ReplaceAllString(s, "[hidden]")
	s = hexAddrRE.ReplaceAllString(s, "[hidden]")
	s = base58RE.ReplaceAllString(s, "[hidden]")
	return digitsRE.ReplaceAllString(s, "[hidden]")
}

// Excerpt is a short, redacted piece of text around the first place `around` appears (the start when it
// doesn't), at most maxEvidence bytes.
func Excerpt(text, around string) string {
	text = oneLine(text, 1<<20)
	start, end := 0, len(text)
	if i := strings.Index(strings.ToLower(text), strings.ToLower(around)); around != "" && i >= 0 {
		start, end = i-180, i+len(around)+180
	} else {
		end = 360
	}
	if start < 0 {
		start = 0
	}
	if end > len(text) {
		end = len(text)
	}
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	out := text[start:end]
	if start > 0 {
		out = "…" + out
	}
	if end < len(text) {
		out += "…"
	}
	return cap500(Redact(out))
}

// cap500 cuts s to at most maxEvidence bytes, on a character boundary.
func cap500(s string) string {
	if len(s) <= maxEvidence {
		return s
	}
	cut := maxEvidence - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max]
	}
	return s
}

var (
	scriptStyleRE = regexp.MustCompile(`(?is)<(script|style|noscript|template)\b.*?</(script|style|noscript|template)\s*>`)
	tagRE         = regexp.MustCompile(`(?s)<[^>]*>`)
	commentRE     = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// pageText is an HTML page's visible text, roughly: no scripts, styles, comments or tags.
func pageText(body string) string {
	body = commentRE.ReplaceAllString(body, " ")
	body = scriptStyleRE.ReplaceAllString(body, " ")
	body = tagRE.ReplaceAllString(body, " ")
	return strings.Join(strings.Fields(html.UnescapeString(body)), " ")
}

var (
	emptyRootRE = regexp.MustCompile(`(?i)<div[^>]+id=["']?(root|app|__next|main)["']?[^>]*>\s*</div>`)
	scriptTagRE = regexp.MustCompile(`(?i)<script\b`)
	bannerRE    = regexp.MustCompile(`(?i)something went wrong|\bnot found\b|\berror\b|\bsign in\b|\blog ?in\b|\bunauthori[sz]ed\b|\bforbidden\b|\baccess denied\b|\btry again\b`)
)

// scriptDrawn reports whether an HTML page looks drawn by script: an empty root element or almost no text,
// with scripts.
func scriptDrawn(body, text string) bool {
	return scriptTagRE.MatchString(body) && (emptyRootRE.MatchString(body) || len(text) < 200)
}

// errorBanner reports whether a page's text shows an error, "not found" or a sign-in message.
func errorBanner(text string) bool { return bannerRE.MatchString(text) }
