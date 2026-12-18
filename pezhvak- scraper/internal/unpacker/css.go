package unpacker

import (
	"strings"
)

// RelPathMode controls how rewritten asset paths are formatted.
type RelPathMode int

const (
	// RelFromHTML rewrites canonical "assets/..." paths to "./assets/...".
	RelFromHTML RelPathMode = iota
	// RelFromCSS rewrites canonical "assets/..." paths to "../...".
	RelFromCSS
)

// FormatRelativePath converts a canonical project-relative asset path (e.g. "assets/fonts/kalameh-700.woff2")
// into the appropriate relative URL for either root HTML or assets/css/*.css files.
func FormatRelativePath(mode RelPathMode, canonicalRelPath string) string {
	clean := strings.TrimPrefix(canonicalRelPath, "./")
	if mode == RelFromCSS {
		if strings.HasPrefix(clean, "assets/") {
			return "../" + strings.TrimPrefix(clean, "assets/")
		}
		return "../" + clean
	}
	return "./" + clean
}

// CSSAssetRequest describes an embedded Data URI discovered during CSS scanning.
type CSSAssetRequest struct {
	DataURI      string
	RelMode      RelPathMode
	CategoryHint string
	SemanticName string
	DefaultPref  string
	Source       string
}

// CSSAssetResolver resolves a Data URI found in CSS and returns the rewritten relative URL.
// If ok is false, the Data URI was skipped and should be replaced with an empty URL.
type CSSAssetResolver func(req CSSAssetRequest) (rewrittenURL string, ok bool)

// FontFaceCollector receives each rewritten @font-face rule extracted from CSS.
type FontFaceCollector func(rule string)

// ProcessCSS scans potentially huge (10MB-100MB+) single-line CSS without regex backtracking:
//   - Extracts @font-face blocks, names font assets semantically from font-family/weight/style,
//     rewrites their url(...) paths relative to assets/css/fonts.css, and passes them to addFontFace.
//   - Rewrites remaining url(data:...), image-set(...), -webkit-image-set(...), and @import data: URIs.
func ProcessCSS(css string, relMode RelPathMode, resolve CSSAssetResolver, addFontFace FontFaceCollector) (cleanedCSS string, extractedFontFaces int) {
	if css == "" {
		return "", 0
	}

	var out strings.Builder
	// Avoid pre-allocating huge memory when large base64 strings are about to be stripped.
	initialCap := len(css)
	if initialCap > 256*1024 {
		initialCap = 256 * 1024
	}
	out.Grow(initialCap)

	n := len(css)
	i := 0
	lastFlush := 0

	flushTo := func(pos int) {
		if pos > lastFlush {
			out.WriteString(css[lastFlush:pos])
			lastFlush = pos
		}
	}

	for i < n {
		c := css[i]

		// Preserve CSS comments untouched.
		if c == '/' && i+1 < n && css[i+1] == '*' {
			end := findCommentEnd(css, i+2)
			i = end
			continue
		}

		// Preserve quoted strings untouched outside special functions.
		if c == '"' || c == '\'' {
			i = findStringEnd(css, i)
			continue
		}

		// Handle @font-face and @import rules.
		if c == '@' {
			if matchFoldAt(css, i, "@font-face") && isCSSBoundaryAfter(css, i+len("@font-face")) {
				bracePos := skipWSAndComments(css, i+len("@font-face"))
				if bracePos < n && css[bracePos] == '{' {
					closeBrace := findMatchingDelimiter(css, bracePos, '{', '}')
					if closeBrace > bracePos {
						flushTo(i)
						body := css[bracePos+1 : closeBrace]
						rewrittenRule := processFontFaceBlock(body, resolve)
						if addFontFace != nil && rewrittenRule != "" {
							addFontFace(rewrittenRule)
							extractedFontFaces++
						}
						i = closeBrace + 1
						lastFlush = i
						continue
					}
				}
			}

			if matchFoldAt(css, i, "@import") && isCSSBoundaryAfter(css, i+len("@import")) {
				argPos := skipWSAndComments(css, i+len("@import"))
				if argPos < n && (css[argPos] == '"' || css[argPos] == '\'') {
					strEnd := findStringEnd(css, argPos)
					rawVal := unquoteCSSString(css[argPos:strEnd])
					if IsDataURI(rawVal) {
						flushTo(argPos)
						rewritten, ok := resolve(CSSAssetRequest{
							DataURI:      rawVal,
							RelMode:      relMode,
							CategoryHint: "css",
							DefaultPref:  "style",
							Source:       "css @import",
						})
						if ok {
							out.WriteString(`"` + rewritten + `"`)
						} else {
							out.WriteString(`""`)
						}
						i = strEnd
						lastFlush = i
						continue
					}
				}
			}
		}

		// Handle url(...)
		if (c == 'u' || c == 'U') && isIdentStartBoundary(css, i) && matchFoldAt(css, i, "url(") {
			endParen, rawVal, okParsed := parseCSSURLCall(css, i+4)
			if okParsed && IsDataURI(rawVal) {
				flushTo(i)
				rewritten, ok := resolve(CSSAssetRequest{
					DataURI:      rawVal,
					RelMode:      relMode,
					CategoryHint: "images",
					DefaultPref:  "bg",
					Source:       "css url()",
				})
				if ok {
					out.WriteString(`url("` + rewritten + `")`)
				} else {
					out.WriteString(`url("")`)
				}
				i = endParen + 1
				lastFlush = i
				continue
			}
		}

		// Handle image-set(...) and -webkit-image-set(...)
		if ((c == 'i' || c == 'I') && isIdentStartBoundary(css, i) && matchFoldAt(css, i, "image-set(")) ||
			(c == '-' && isIdentStartBoundary(css, i) && matchFoldAt(css, i, "-webkit-image-set(")) {
			openIdx := strings.IndexByte(css[i:], '(') + i
			closeIdx := findMatchingDelimiter(css, openIdx, '(', ')')
			if closeIdx > openIdx {
				inner := css[openIdx+1 : closeIdx]
				if containsDataURIInsensitive(inner) {
					flushTo(openIdx + 1)
					out.WriteString(rewriteImageSetInner(inner, relMode, resolve))
					i = closeIdx
					lastFlush = i
					continue
				}
			}
		}

		i++
	}

	flushTo(n)
	return out.String(), extractedFontFaces
}

// RewriteInlineStyle rewrites data: URIs inside an HTML element's inline style="..." attribute.
func RewriteInlineStyle(style string, resolve CSSAssetResolver) string {
	if !containsDataURIInsensitive(style) {
		return style
	}
	cleaned, _ := ProcessCSS(style, RelFromHTML, resolve, nil)
	return cleaned
}

func rewriteImageSetInner(inner string, relMode RelPathMode, resolve CSSAssetResolver) string {
	var out strings.Builder
	out.Grow(minInt(len(inner), 64*1024))

	n := len(inner)
	i := 0
	lastFlush := 0
	flushTo := func(pos int) {
		if pos > lastFlush {
			out.WriteString(inner[lastFlush:pos])
			lastFlush = pos
		}
	}

	for i < n {
		c := inner[i]
		if c == '/' && i+1 < n && inner[i+1] == '*' {
			i = findCommentEnd(inner, i+2)
			continue
		}

		// Handle url("data:...") inside image-set()
		if (c == 'u' || c == 'U') && isIdentStartBoundary(inner, i) && matchFoldAt(inner, i, "url(") {
			endParen, rawVal, okParsed := parseCSSURLCall(inner, i+4)
			if okParsed && IsDataURI(rawVal) {
				flushTo(i)
				rewritten, ok := resolve(CSSAssetRequest{
					DataURI:      rawVal,
					RelMode:      relMode,
					CategoryHint: "images",
					DefaultPref:  "bg",
					Source:       "css image-set()",
				})
				if ok {
					out.WriteString(`url("` + rewritten + `")`)
				} else {
					out.WriteString(`url("")`)
				}
				i = endParen + 1
				lastFlush = i
				continue
			}
		}

		// Handle bare quoted "data:..." inside image-set("data:..." 1x, ...)
		if c == '"' || c == '\'' {
			strEnd := findStringEnd(inner, i)
			rawVal := unquoteCSSString(inner[i:strEnd])
			if IsDataURI(rawVal) {
				flushTo(i)
				rewritten, ok := resolve(CSSAssetRequest{
					DataURI:      rawVal,
					RelMode:      relMode,
					CategoryHint: "images",
					DefaultPref:  "bg",
					Source:       "css image-set()",
				})
				if ok {
					out.WriteString(`"` + rewritten + `"`)
				} else {
					out.WriteString(`""`)
				}
				i = strEnd
				lastFlush = i
				continue
			}
			i = strEnd
			continue
		}

		i++
	}

	flushTo(n)
	return out.String()
}

func processFontFaceBlock(body string, resolve CSSAssetResolver) string {
	family, weight, style := parseFontFaceMeta(body)
	semanticFontName := buildFontSemanticName(family, weight, style)

	var out strings.Builder
	out.Grow(minInt(len(body)+32, 32*1024))

	n := len(body)
	i := 0
	lastFlush := 0
	flushTo := func(pos int) {
		if pos > lastFlush {
			out.WriteString(body[lastFlush:pos])
			lastFlush = pos
		}
	}

	for i < n {
		c := body[i]
		if c == '/' && i+1 < n && body[i+1] == '*' {
			i = findCommentEnd(body, i+2)
			continue
		}
		if c == '"' || c == '\'' {
			i = findStringEnd(body, i)
			continue
		}
		if (c == 'u' || c == 'U') && isIdentStartBoundary(body, i) && matchFoldAt(body, i, "url(") {
			endParen, rawVal, okParsed := parseCSSURLCall(body, i+4)
			if okParsed && IsDataURI(rawVal) {
				flushTo(i)
				rewritten, ok := resolve(CSSAssetRequest{
					DataURI:      rawVal,
					RelMode:      RelFromCSS, // @font-face is always stored in assets/css/fonts.css
					CategoryHint: "fonts",
					SemanticName: semanticFontName,
					DefaultPref:  "font",
					Source:       "@font-face",
				})
				if ok {
					out.WriteString(`url("` + rewritten + `")`)
				} else {
					out.WriteString(`url("")`)
				}
				i = endParen + 1
				lastFlush = i
				continue
			}
		}
		i++
	}
	flushTo(n)

	trimmedBody := strings.TrimSpace(out.String())
	if trimmedBody == "" {
		return ""
	}
	return "@font-face {\n  " + trimmedBody + "\n}"
}

func parseFontFaceMeta(body string) (family, weight, style string) {
	decls := splitCSSDeclarations(body)
	for _, decl := range decls {
		colon := strings.IndexByte(decl, ':')
		if colon < 0 {
			continue
		}
		prop := strings.ToLower(strings.TrimSpace(decl[:colon]))
		val := strings.TrimSpace(decl[colon+1:])
		if val == "" {
			continue
		}
		// Strip trailing !important if present.
		if idx := strings.Index(strings.ToLower(val), "!important"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		switch prop {
		case "font-family":
			// Take first font family if comma-separated.
			if comma := strings.IndexByte(val, ','); comma >= 0 {
				val = strings.TrimSpace(val[:comma])
			}
			family = strings.Trim(val, `"' `)
		case "font-weight":
			weight = normalizeFontWeight(val)
		case "font-style":
			style = normalizeFontStyle(val)
		}
	}
	return family, weight, style
}

func splitCSSDeclarations(body string) []string {
	var decls []string
	n := len(body)
	start := 0
	parenDepth := 0

	for i := 0; i < n; i++ {
		c := body[i]
		if c == '/' && i+1 < n && body[i+1] == '*' {
			i = findCommentEnd(body, i+2) - 1
			continue
		}
		if c == '"' || c == '\'' {
			i = findStringEnd(body, i) - 1
			continue
		}
		switch c {
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case ';':
			if parenDepth == 0 {
				part := strings.TrimSpace(body[start:i])
				if part != "" {
					decls = append(decls, part)
				}
				start = i + 1
			}
		}
	}
	if start < n {
		part := strings.TrimSpace(body[start:])
		if part != "" {
			decls = append(decls, part)
		}
	}
	return decls
}

func normalizeFontWeight(val string) string {
	fields := strings.Fields(strings.ToLower(val))
	if len(fields) == 0 {
		return ""
	}
	mapToken := func(tok string) string {
		switch tok {
		case "thin", "hairline":
			return "100"
		case "extralight", "ultralight":
			return "200"
		case "light":
			return "300"
		case "normal", "regular":
			return "400"
		case "medium":
			return "500"
		case "semibold", "demibold":
			return "600"
		case "bold":
			return "700"
		case "extrabold", "ultrabold":
			return "800"
		case "black", "heavy":
			return "900"
		default:
			return slugifyASCII(tok, 12)
		}
	}

	if len(fields) >= 2 {
		a := mapToken(fields[0])
		b := mapToken(fields[1])
		if a != "" && b != "" {
			return a + "-" + b
		}
	}
	return mapToken(fields[0])
}

func normalizeFontStyle(val string) string {
	lower := strings.ToLower(strings.TrimSpace(val))
	switch {
	case strings.HasPrefix(lower, "italic"):
		return "italic"
	case strings.HasPrefix(lower, "oblique"):
		return "oblique"
	default:
		return ""
	}
}

func buildFontSemanticName(family, weight, style string) string {
	base := slugifyText(family, 28)
	if base == "" {
		return ""
	}
	parts := []string{base}
	if weight != "" {
		parts = append(parts, weight)
	}
	if style != "" {
		parts = append(parts, style)
	}
	return strings.Join(parts, "-")
}

// parseCSSURLCall parses the argument of url(...) starting immediately after "url(".
// Returns the index of the closing ')', the extracted raw URL string, and whether parsing succeeded.
func parseCSSURLCall(s string, start int) (int, string, bool) {
	n := len(s)
	pos := skipWSAndComments(s, start)
	if pos >= n {
		return -1, "", false
	}

	if s[pos] == '"' || s[pos] == '\'' {
		strEnd := findStringEnd(s, pos)
		raw := unquoteCSSString(s[pos:strEnd])
		closePos := skipWSAndComments(s, strEnd)
		if closePos < n && s[closePos] == ')' {
			return closePos, raw, true
		}
		// Fallback: scan until ')' in case of trailing modifiers (rare).
		closeParen := findMatchingDelimiter(s, start-1, '(', ')')
		if closeParen > strEnd {
			return closeParen, raw, true
		}
		return -1, "", false
	}

	// Unquoted url(...)
	var rawBuf strings.Builder
	i := pos
	for i < n {
		c := s[i]
		if c == '\\' && i+1 < n {
			rawBuf.WriteByte(s[i+1])
			i += 2
			continue
		}
		if c == ')' {
			return i, strings.TrimSpace(rawBuf.String()), true
		}
		rawBuf.WriteByte(c)
		i++
	}
	return -1, "", false
}

func unquoteCSSString(quoted string) string {
	if len(quoted) < 2 {
		return quoted
	}
	q := quoted[0]
	inner := quoted[1:]
	if len(inner) > 0 && inner[len(inner)-1] == q {
		inner = inner[:len(inner)-1]
	}
	if strings.IndexByte(inner, '\\') < 0 {
		return inner
	}
	var b strings.Builder
	b.Grow(len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			next := inner[i+1]
			if next == '\n' {
				i++
				continue
			}
			if next == '\r' && i+2 < len(inner) && inner[i+2] == '\n' {
				i += 2
				continue
			}
			b.WriteByte(next)
			i++
			continue
		}
		b.WriteByte(inner[i])
	}
	return b.String()
}

func findCommentEnd(s string, start int) int {
	idx := strings.Index(s[start:], "*/")
	if idx < 0 {
		return len(s)
	}
	return start + idx + 2
}

func findStringEnd(s string, quotePos int) int {
	quote := s[quotePos]
	n := len(s)
	for i := quotePos + 1; i < n; i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == quote {
			return i + 1
		}
	}
	return n
}

func findMatchingDelimiter(s string, openPos int, openCh, closeCh byte) int {
	n := len(s)
	depth := 0
	for i := openPos; i < n; i++ {
		c := s[i]
		if c == '/' && i+1 < n && s[i+1] == '*' {
			i = findCommentEnd(s, i+2) - 1
			continue
		}
		if c == '"' || c == '\'' {
			i = findStringEnd(s, i) - 1
			continue
		}
		if c == openCh {
			depth++
		} else if c == closeCh {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func skipWSAndComments(s string, pos int) int {
	n := len(s)
	for pos < n {
		c := s[pos]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' {
			pos++
			continue
		}
		if c == '/' && pos+1 < n && s[pos+1] == '*' {
			pos = findCommentEnd(s, pos+2)
			continue
		}
		break
	}
	return pos
}

func matchFoldAt(s string, pos int, target string) bool {
	if pos+len(target) > len(s) {
		return false
	}
	return strings.EqualFold(s[pos:pos+len(target)], target)
}

func isIdentStartBoundary(s string, pos int) bool {
	if pos == 0 {
		return true
	}
	prev := s[pos-1]
	if (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9') || prev == '_' || prev == '-' {
		return false
	}
	return true
}

func isCSSBoundaryAfter(s string, pos int) bool {
	if pos >= len(s) {
		return true
	}
	c := s[pos]
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '{' || c == '/' || c == '"' || c == '\''
}

func containsDataURIInsensitive(s string) bool {
	if len(s) < 5 {
		return false
	}
	for i := 0; i <= len(s)-5; i++ {
		if (s[i] == 'd' || s[i] == 'D') && strings.EqualFold(s[i:i+5], "data:") {
			return true
		}
	}
	return false
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}