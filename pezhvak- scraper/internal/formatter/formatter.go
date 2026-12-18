package formatter

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

const indentUnit = "  "

var voidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "keygen": true, "link": true,
	"meta": true, "param": true, "source": true, "track": true, "wbr": true,
}

var preserveWhitespaceElements = map[string]bool{
	"pre": true, "code": true, "textarea": true, "script": true, "style": true,
}

var inlineElements = map[string]bool{
	"a": true, "abbr": true, "b": true, "bdi": true, "bdo": true, "br": true,
	"cite": true, "code": true, "data": true, "del": true, "dfn": true, "em": true,
	"i": true, "ins": true, "kbd": true, "label": true, "mark": true, "q": true,
	"rp": true, "rt": true, "ruby": true, "s": true, "samp": true, "small": true,
	"span": true, "strong": true, "sub": true, "sup": true, "time": true, "u": true,
	"var": true, "wbr": true,
}

// FormatHTML parses and pretty-prints HTML with 2-space indentation while strictly preserving
// whitespace inside <pre>, <code>, <textarea>, <script>, and <style> as well as UTF-8/RTL text.
func FormatHTML(raw string) (string, error) {
	var buf bytes.Buffer
	buf.Grow(len(raw))
	if err := FormatHTMLStream(strings.NewReader(raw), &buf); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// FormatHTMLStream streams HTML from r, formats it, and writes clean UTF-8 HTML to w.
func FormatHTMLStream(r io.Reader, w io.Writer) error {
	doc, err := html.Parse(r)
	if err != nil {
		return fmt.Errorf("parse HTML for formatting: %w", err)
	}
	bw := bufio.NewWriterSize(w, 256*1024)
	if err := renderFormattedChildren(bw, doc, 0); err != nil {
		return err
	}
	return bw.Flush()
}

// FormatHTMLFile formats an HTML file on disk atomically and returns its final byte size.
func FormatHTMLFile(path string) (int64, error) {
	inFile, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open HTML file %q: %w", path, err)
	}

	tmpPath := path + ".fmt.tmp"
	outFile, err := os.Create(tmpPath)
	if err != nil {
		inFile.Close()
		return 0, fmt.Errorf("create temp HTML file %q: %w", tmpPath, err)
	}

	cw := &countingWriter{w: outFile}
	fmtErr := FormatHTMLStream(bufio.NewReaderSize(inFile, 256*1024), cw)
	inCloseErr := inFile.Close()
	outCloseErr := outFile.Close()

	if fmtErr != nil {
		_ = os.Remove(tmpPath)
		return 0, fmtErr
	}
	if inCloseErr != nil {
		_ = os.Remove(tmpPath)
		return 0, inCloseErr
	}
	if outCloseErr != nil {
		_ = os.Remove(tmpPath)
		return 0, outCloseErr
	}
	if err := replaceFile(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return cw.n, nil
}

func renderFormattedChildren(w *bufio.Writer, parent *html.Node, depth int) error {
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		if err := renderFormattedNode(w, c, depth); err != nil {
			return err
		}
	}
	return nil
}

func renderFormattedNode(w *bufio.Writer, n *html.Node, depth int) error {
	switch n.Type {
	case html.DoctypeNode:
		if _, err := w.WriteString("<!DOCTYPE "); err != nil {
			return err
		}
		if _, err := w.WriteString(n.Data); err != nil {
			return err
		}
		if _, err := w.WriteString(">\n"); err != nil {
			return err
		}
		return nil

	case html.CommentNode:
		if err := writeIndent(w, depth); err != nil {
			return err
		}
		if _, err := w.WriteString("<!--"); err != nil {
			return err
		}
		if _, err := w.WriteString(n.Data); err != nil {
			return err
		}
		if _, err := w.WriteString("-->\n"); err != nil {
			return err
		}
		return nil

	case html.TextNode:
		collapsed := collapseASCIIWhitespace(n.Data)
		if collapsed == "" {
			return nil
		}
		if err := writeIndent(w, depth); err != nil {
			return err
		}
		if err := writeEscapedText(w, collapsed); err != nil {
			return err
		}
		return w.WriteByte('\n')

	case html.ElementNode:
		tagLower := strings.ToLower(n.Data)

		// Strictly preserve whitespace and raw content inside <pre>, <code>, <textarea>, <script>, <style>.
		if preserveWhitespaceElements[tagLower] {
			if err := writeIndent(w, depth); err != nil {
				return err
			}
			if err := html.Render(w, n); err != nil {
				return err
			}
			return w.WriteByte('\n')
		}

		// Void elements have no closing tag.
		if voidElements[tagLower] && n.Namespace == "" {
			if err := writeIndent(w, depth); err != nil {
				return err
			}
			if err := writeStartTag(w, n); err != nil {
				return err
			}
			return w.WriteByte('\n')
		}

		// Empty elements render cleanly on a single line.
		if !hasNonEmptyChild(n) {
			if err := writeIndent(w, depth); err != nil {
				return err
			}
			if err := writeStartTag(w, n); err != nil {
				return err
			}
			if err := writeEndTag(w, n); err != nil {
				return err
			}
			return w.WriteByte('\n')
		}

		// Elements containing only inline/text content render compactly without breaking inline flow.
		if isInlineFlowOnly(n) {
			if err := writeIndent(w, depth); err != nil {
				return err
			}
			if err := writeStartTag(w, n); err != nil {
				return err
			}
			if err := renderInlineChildren(w, n); err != nil {
				return err
			}
			if err := writeEndTag(w, n); err != nil {
				return err
			}
			return w.WriteByte('\n')
		}

		// Block / structural element: indent children cleanly.
		if err := writeIndent(w, depth); err != nil {
			return err
		}
		if err := writeStartTag(w, n); err != nil {
			return err
		}
		if err := w.WriteByte('\n'); err != nil {
			return err
		}
		if err := renderFormattedChildren(w, n, depth+1); err != nil {
			return err
		}
		if err := writeIndent(w, depth); err != nil {
			return err
		}
		if err := writeEndTag(w, n); err != nil {
			return err
		}
		return w.WriteByte('\n')
	}

	return nil
}

func renderInlineChildren(w *bufio.Writer, parent *html.Node) error {
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case html.TextNode:
			txt := collapseInlineText(c.Data, c.PrevSibling == nil, c.NextSibling == nil)
			if err := writeEscapedText(w, txt); err != nil {
				return err
			}
		case html.CommentNode:
			if _, err := w.WriteString("<!--" + c.Data + "-->"); err != nil {
				return err
			}
		case html.ElementNode:
			tagLower := strings.ToLower(c.Data)
			if preserveWhitespaceElements[tagLower] {
				if err := html.Render(w, c); err != nil {
					return err
				}
				continue
			}
			if err := writeStartTag(w, c); err != nil {
				return err
			}
			if voidElements[tagLower] && c.Namespace == "" {
				continue
			}
			if err := renderInlineChildren(w, c); err != nil {
				return err
			}
			if err := writeEndTag(w, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func isInlineFlowOnly(n *html.Node) bool {
	tagLower := strings.ToLower(n.Data)
	// Keep structural containers multi-line even if they contain only inline nodes.
	switch tagLower {
	case "html", "head", "body", "header", "nav", "main", "section", "article",
		"aside", "footer", "ul", "ol", "table", "thead", "tbody", "tfoot", "tr",
		"form", "fieldset", "picture", "video", "audio", "svg", "select", "optgroup":
		return false
	}

	totalLen := 0
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		switch c.Type {
		case html.TextNode:
			totalLen += len(strings.TrimSpace(c.Data))
			if totalLen > 180 {
				return false
			}
		case html.ElementNode:
			childTag := strings.ToLower(c.Data)
			if !inlineElements[childTag] {
				return false
			}
			if !isInlineSubtree(c) {
				return false
			}
		case html.CommentNode:
			return false
		}
	}
	return true
}

func isInlineSubtree(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			childTag := strings.ToLower(c.Data)
			if !inlineElements[childTag] || !isInlineSubtree(c) {
				return false
			}
		}
	}
	return true
}

func hasNonEmptyChild(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			if strings.TrimSpace(c.Data) != "" {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func writeStartTag(w *bufio.Writer, n *html.Node) error {
	if err := w.WriteByte('<'); err != nil {
		return err
	}
	if _, err := w.WriteString(n.Data); err != nil {
		return err
	}
	for _, a := range n.Attr {
		if err := w.WriteByte(' '); err != nil {
			return err
		}
		if a.Namespace != "" && !strings.Contains(a.Key, ":") {
			if _, err := w.WriteString(a.Namespace); err != nil {
				return err
			}
			if err := w.WriteByte(':'); err != nil {
				return err
			}
		}
		if _, err := w.WriteString(a.Key); err != nil {
			return err
		}
		if _, err := w.WriteString(`="`); err != nil {
			return err
		}
		if err := writeEscapedAttr(w, a.Val); err != nil {
			return err
		}
		if err := w.WriteByte('"'); err != nil {
			return err
		}
	}
	return w.WriteByte('>')
}

func writeEndTag(w *bufio.Writer, n *html.Node) error {
	if _, err := w.WriteString("</"); err != nil {
		return err
	}
	if _, err := w.WriteString(n.Data); err != nil {
		return err
	}
	return w.WriteByte('>')
}

func writeEscapedText(w *bufio.Writer, s string) error {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			if _, err := w.WriteString("&amp;"); err != nil {
				return err
			}
		case '<':
			if _, err := w.WriteString("&lt;"); err != nil {
				return err
			}
		case '>':
			if _, err := w.WriteString("&gt;"); err != nil {
				return err
			}
		default:
			if err := w.WriteByte(s[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeEscapedAttr(w *bufio.Writer, s string) error {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			if _, err := w.WriteString("&amp;"); err != nil {
				return err
			}
		case '"':
			if _, err := w.WriteString("&quot;"); err != nil {
				return err
			}
		default:
			if err := w.WriteByte(s[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeIndent(w *bufio.Writer, depth int) error {
	for i := 0; i < depth; i++ {
		if _, err := w.WriteString(indentUnit); err != nil {
			return err
		}
	}
	return nil
}

func collapseASCIIWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inWS := false
	for _, r := range s {
		if isASCIIWSRune(r) {
			if b.Len() > 0 {
				inWS = true
			}
			continue
		}
		if inWS {
			b.WriteByte(' ')
			inWS = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func collapseInlineText(s string, isFirst, isLast bool) string {
	var b strings.Builder
	b.Grow(len(s))
	inWS := false
	hasContent := false

	for _, r := range s {
		if isASCIIWSRune(r) {
			inWS = true
			continue
		}
		if inWS && (hasContent || !isFirst) {
			b.WriteByte(' ')
		}
		inWS = false
		hasContent = true
		b.WriteRune(r)
	}
	if inWS && !isLast && (hasContent || !isFirst) {
		b.WriteByte(' ')
	}
	return b.String()
}

func isASCIIWSRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f'
}

// FormatCSS pretty-prints CSS with 2-space indentation while preserving strings,
// comments, url(...) literals, pseudo-selectors, and UTF-8 text.
func FormatCSS(raw string) string {
	src := strings.TrimSpace(raw)
	if src == "" {
		return ""
	}

	var out strings.Builder
	out.Grow(len(src) + len(src)/8)

	depth := 0
	parenDepth := 0
	n := len(src)
	i := 0
	var lineBuf strings.Builder

	writeIndentStr := func(d int) {
		for k := 0; k < d; k++ {
			out.WriteString(indentUnit)
		}
	}

	flushLine := func(d int, isDeclaration bool) {
		stmt := strings.TrimSpace(lineBuf.String())
		lineBuf.Reset()
		if stmt == "" {
			return
		}
		if isDeclaration {
			stmt = formatCSSDeclaration(stmt)
		} else {
			stmt = normalizeCSSSelectorWhitespace(stmt)
		}
		writeIndentStr(d)
		out.WriteString(stmt)
	}

	for i < n {
		c := src[i]

		// Preserve CSS comments /* ... */
		if c == '/' && i+1 < n && src[i+1] == '*' {
			end := strings.Index(src[i+2:], "*/")
			var comment string
			if end < 0 {
				comment = src[i:]
				i = n
			} else {
				comment = src[i : i+2+end+2]
				i = i + 2 + end + 2
			}
			if strings.TrimSpace(lineBuf.String()) == "" {
				lineBuf.Reset()
				writeIndentStr(depth)
				out.WriteString(comment)
				out.WriteByte('\n')
			} else {
				lineBuf.WriteByte(' ')
				lineBuf.WriteString(comment)
			}
			continue
		}

		// Preserve quoted strings untouched.
		if c == '"' || c == '\'' {
			end := scanCSSString(src, i)
			lineBuf.WriteString(src[i:end])
			i = end
			continue
		}

		// Preserve url(...) untouched so paths/data URIs are never split.
		if (c == 'u' || c == 'U') && i+4 <= n && strings.EqualFold(src[i:i+4], "url(") &&
			(i == 0 || !isCSSIdentChar(src[i-1])) {
			end := scanCSSParen(src, i+3)
			lineBuf.WriteString(src[i:end])
			i = end
			continue
		}

		if c == '(' {
			parenDepth++
			lineBuf.WriteByte(c)
			i++
			continue
		}
		if c == ')' {
			if parenDepth > 0 {
				parenDepth--
			}
			lineBuf.WriteByte(c)
			i++
			continue
		}

		if parenDepth == 0 {
			switch c {
			case '{':
				stmt := normalizeCSSSelectorWhitespace(strings.TrimSpace(lineBuf.String()))
				lineBuf.Reset()
				writeIndentStr(depth)
				if stmt != "" {
					out.WriteString(stmt)
					out.WriteString(" {\n")
				} else {
					out.WriteString("{\n")
				}
				depth++
				i++
				continue

			case ';':
				stmt := strings.TrimSpace(lineBuf.String())
				lineBuf.Reset()
				if stmt != "" {
					writeIndentStr(depth)
					if depth > 0 && !strings.HasPrefix(stmt, "@") {
						out.WriteString(formatCSSDeclaration(stmt))
					} else {
						out.WriteString(normalizeCSSSelectorWhitespace(stmt))
					}
					out.WriteString(";\n")
				}
				i++
				continue

			case '}':
				// Flush any trailing declaration that omitted its final semicolon.
				if strings.TrimSpace(lineBuf.String()) != "" {
					flushLine(depth, depth > 0)
					out.WriteByte('\n')
				} else {
					lineBuf.Reset()
				}
				if depth > 0 {
					depth--
				}
				writeIndentStr(depth)
				out.WriteString("}\n")
				if depth == 0 {
					out.WriteByte('\n')
				}
				i++
				continue
			}
		}

		// Collapse runs of whitespace into a single space inside the statement buffer.
		if isASCIIWSByte(c) {
			if lineBuf.Len() > 0 {
				s := lineBuf.String()
				if s[len(s)-1] != ' ' {
					lineBuf.WriteByte(' ')
				}
			}
			i++
			continue
		}

		lineBuf.WriteByte(c)
		i++
	}

	if strings.TrimSpace(lineBuf.String()) != "" {
		flushLine(depth, false)
		out.WriteByte('\n')
	}

	return strings.TrimRight(out.String(), "\n") + "\n"
}

// FormatCSSFile reads, pretty-prints, and atomically overwrites a CSS file on disk.
func FormatCSSFile(path string) (int64, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read CSS file %q: %w", path, err)
	}
	formatted := FormatCSS(string(raw))
	tmpPath := path + ".fmt.tmp"
	if err := os.WriteFile(tmpPath, []byte(formatted), 0o644); err != nil {
		return 0, fmt.Errorf("write temp CSS file %q: %w", tmpPath, err)
	}
	if err := replaceFile(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return 0, err
	}
	return int64(len(formatted)), nil
}

func formatCSSDeclaration(decl string) string {
	colonIdx := findTopLevelColon(decl)
	if colonIdx < 0 {
		return decl
	}
	prop := strings.TrimSpace(decl[:colonIdx])
	val := strings.TrimSpace(decl[colonIdx+1:])
	if prop == "" {
		return decl
	}
	return prop + ": " + val
}

func findTopLevelColon(s string) int {
	parenDepth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\'' {
			i = scanCSSString(s, i) - 1
			continue
		}
		switch c {
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case ':':
			if parenDepth == 0 {
				return i
			}
		}
	}
	return -1
}

func normalizeCSSSelectorWhitespace(sel string) string {
	var b strings.Builder
	b.Grow(len(sel))
	n := len(sel)
	for i := 0; i < n; i++ {
		c := sel[i]
		if c == '"' || c == '\'' {
			end := scanCSSString(sel, i)
			b.WriteString(sel[i:end])
			i = end - 1
			continue
		}
		if c == ',' {
			// Trim trailing space before comma, ensure single space after comma.
			cur := b.String()
			if len(cur) > 0 && cur[len(cur)-1] == ' ' {
				b.Reset()
				b.WriteString(strings.TrimRight(cur, " "))
			}
			b.WriteString(", ")
			for i+1 < n && isASCIIWSByte(sel[i+1]) {
				i++
			}
			continue
		}
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}

func scanCSSString(s string, quotePos int) int {
	quote := s[quotePos]
	for i := quotePos + 1; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == quote {
			return i + 1
		}
	}
	return len(s)
}

func scanCSSParen(s string, openPos int) int {
	depth := 0
	for i := openPos; i < len(s); i++ {
		c := s[i]
		if c == '"' || c == '\'' {
			i = scanCSSString(s, i) - 1
			continue
		}
		if c == '(' {
			depth++
		} else if c == ')' {
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

func isCSSIdentChar(c byte) bool {
	return unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c)) || c == '-' || c == '_'
}

func isASCIIWSByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func replaceFile(tmpPath, targetPath string) error {
	if err := os.Rename(tmpPath, targetPath); err == nil {
		return nil
	}
	// Fallback for Windows locks where destination already exists.
	if err := os.Remove(targetPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("replace %s: %w", filepath.Base(targetPath), err)
	}
	return os.Rename(tmpPath, targetPath)
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}