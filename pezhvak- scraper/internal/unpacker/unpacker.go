package unpacker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"pezhvak-scraper/internal/model"
)

const (
	ioReadBufferSize  = 512 * 1024 // 512KB streaming buffer for 150MB+ HTML files
	ioWriteBufferSize = 256 * 1024
)

// PageResult contains metadata produced after unpacking a single SingleFile HTML page.
type PageResult struct {
	Entry         model.PageManifestEntry
	UsedFontsCSS  bool
	OutputAbsPath string
}

// FinalizeResult contains the aggregated project-wide asset summary and file listing.
type FinalizeResult struct {
	Summary         model.AssetSummary
	FilesByCategory map[string][]string
	Skipped         []model.SkippedAsset
	HasFontsCSS     bool
}

// Unpacker maintains shared SHA-256 deduplication, semantic naming, and @font-face aggregation
// across one or multiple SingleFile HTML pages belonging to a project.
type Unpacker struct {
	outputDir string
	opts      model.BuildOptions

	mu              sync.Mutex
	hashToRel       map[string]string
	usedPaths       map[string]struct{}
	counters        map[string]int
	fontFaceSeen    map[string]struct{}
	fontFaceBlocks  []string
	filesByCategory map[string][]string
	summary         model.AssetSummary
	skipped         []model.SkippedAsset
	finalized       bool
}

// New creates an Unpacker session targeting outputDir and initializes the standard asset directory tree.
func New(outputDir string, opts model.BuildOptions) (*Unpacker, error) {
	subdirs := []string{
		"assets/css",
		"assets/fonts",
		"assets/images",
		"assets/icons",
		"assets/js",
	}
	for _, sub := range subdirs {
		full := filepath.Join(outputDir, filepath.FromSlash(sub))
		if err := os.MkdirAll(full, 0o755); err != nil {
			return nil, fmt.Errorf("create directory %s: %w", full, err)
		}
	}

	return &Unpacker{
		outputDir:       outputDir,
		opts:            opts,
		hashToRel:       make(map[string]string),
		usedPaths:       make(map[string]struct{}),
		counters:        make(map[string]int),
		fontFaceSeen:    make(map[string]struct{}),
		fontFaceBlocks:  make([]string, 0),
		filesByCategory: map[string][]string{"css": {}, "fonts": {}, "images": {}, "icons": {}, "js": {}},
		skipped:         make([]model.SkippedAsset, 0),
	}, nil
}

// ProcessPage streams, parses, extracts assets from, cleans, and renders a single SingleFile HTML export.
func (u *Unpacker) ProcessPage(ctx context.Context, page model.PageInput) (PageResult, error) {
	if err := ctx.Err(); err != nil {
		return PageResult{}, err
	}

	inFile, err := os.Open(page.SourcePath)
	if err != nil {
		return PageResult{}, fmt.Errorf("open input HTML %q: %w", page.SourcePath, err)
	}
	defer inFile.Close()

	stat, err := inFile.Stat()
	if err != nil {
		return PageResult{}, fmt.Errorf("stat input HTML %q: %w", page.SourcePath, err)
	}

	// Stream directly into golang.org/x/net/html (no 64KB bufio.Scanner limit; safe for 200MB+ single lines).
	reader := bufio.NewReaderSize(inFile, ioReadBufferSize)
	doc, err := html.Parse(reader)
	if err != nil {
		return PageResult{}, fmt.Errorf("parse HTML %q: %w", page.SourcePath, err)
	}

	if err := ctx.Err(); err != nil {
		return PageResult{}, err
	}

	outName := sanitizeOutputHTMLName(page.OutputName, page.SourcePath)
	state := &pageWalkState{
		ctx:      ctx,
		pageName: outName,
	}

	if err := u.walkNode(doc, state); err != nil {
		return PageResult{}, err
	}

	if state.usedFonts && state.headNode != nil {
		injectFontsStylesheetLink(state.headNode)
	}

	outputAbsPath := filepath.Join(u.outputDir, outName)
	outFile, err := os.Create(outputAbsPath)
	if err != nil {
		return PageResult{}, fmt.Errorf("create output HTML %q: %w", outputAbsPath, err)
	}

	cw := &countingWriter{w: outFile}
	bw := bufio.NewWriterSize(cw, ioWriteBufferSize)
	renderErr := html.Render(bw, doc)
	flushErr := bw.Flush()
	closeErr := outFile.Close()

	if renderErr != nil {
		return PageResult{}, fmt.Errorf("render HTML %q: %w", outputAbsPath, renderErr)
	}
	if flushErr != nil {
		return PageResult{}, fmt.Errorf("flush HTML %q: %w", outputAbsPath, flushErr)
	}
	if closeErr != nil {
		return PageResult{}, fmt.Errorf("close HTML %q: %w", outputAbsPath, closeErr)
	}

	return PageResult{
		Entry: model.PageManifestEntry{
			SourceFile:      filepath.Base(page.SourcePath),
			OutputFile:      outName,
			Title:           state.title,
			InputSizeBytes:  stat.Size(),
			OutputSizeBytes: cw.n,
		},
		UsedFontsCSS:  state.usedFonts,
		OutputAbsPath: outputAbsPath,
	}, nil
}

// Finalize writes the shared assets/css/fonts.css file (if any @font-face rules were extracted)
// and returns the completed project asset summary and categorized file lists.
func (u *Unpacker) Finalize() (FinalizeResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()

	hasFontsCSS := len(u.fontFaceBlocks) > 0
	if !u.finalized && hasFontsCSS {
		fontsCSSContent := strings.Join(u.fontFaceBlocks, "\n\n") + "\n"
		relPath := "assets/css/fonts.css"
		absPath := filepath.Join(u.outputDir, filepath.FromSlash(relPath))
		if err := os.WriteFile(absPath, []byte(fontsCSSContent), 0o644); err != nil {
			return FinalizeResult{}, fmt.Errorf("write %s: %w", absPath, err)
		}

		if _, exists := u.usedPaths[relPath]; !exists {
			u.usedPaths[relPath] = struct{}{}
			u.filesByCategory["css"] = append(u.filesByCategory["css"], relPath)
			u.summary.CSSCount++
			u.summary.TotalAssets++
			u.summary.TotalExtractedBytes += int64(len(fontsCSSContent))
		}
	}
	u.finalized = true

	filesCopy := make(map[string][]string, len(u.filesByCategory))
	for k, list := range u.filesByCategory {
		cp := make([]string, len(list))
		copy(cp, list)
		sort.Strings(cp)
		filesCopy[k] = cp
	}

	skippedCopy := make([]model.SkippedAsset, len(u.skipped))
	copy(skippedCopy, u.skipped)

	return FinalizeResult{
		Summary:         u.summary,
		FilesByCategory: filesCopy,
		Skipped:         skippedCopy,
		HasFontsCSS:     hasFontsCSS,
	}, nil
}

// AssetsCount returns the current number of unique extracted assets (safe for concurrent progress reads).
func (u *Unpacker) AssetsCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.summary.TotalAssets
}

type pageWalkState struct {
	ctx       context.Context
	pageName  string
	headNode  *html.Node
	title     string
	usedFonts bool
	nodeCount int
}

func (u *Unpacker) walkNode(n *html.Node, state *pageWalkState) error {
	state.nodeCount++
	if state.nodeCount&0x3FF == 0 {
		if err := state.ctx.Err(); err != nil {
			return err
		}
	}

	for child := n.FirstChild; child != nil; {
		next := child.NextSibling
		if err := u.processNode(child, state); err != nil {
			return err
		}
		child = next
	}
	return nil
}

func (u *Unpacker) processNode(n *html.Node, state *pageWalkState) error {
	switch n.Type {
	case html.CommentNode:
		if u.opts.CleanupHTML && isSingleFileMetadataComment(n.Data) {
			removeNode(n)
		}
		return nil

	case html.ElementNode:
		tag := strings.ToLower(n.Data)

		if tag == "head" && state.headNode == nil {
			state.headNode = n
		}
		if tag == "title" && state.title == "" {
			state.title = strings.TrimSpace(collectText(n))
		}

		// Cleanup HTML rules: strip <base>, CSP <meta>, integrity, crossorigin.
		if u.opts.CleanupHTML {
			if tag == "base" {
				removeNode(n)
				return nil
			}
			if tag == "meta" && strings.EqualFold(strings.TrimSpace(getAttr(n, "http-equiv")), "content-security-policy") {
				removeNode(n)
				return nil
			}
			removeAttr(n, "integrity")
			removeAttr(n, "crossorigin")
		}

		// Element-specific extraction and rewriting.
		switch tag {
		case "link":
			if removed := u.handleLinkElement(n, state); removed {
				return nil
			}
		case "style":
			if removed := u.handleStyleElement(n, state); removed {
				return nil
			}
		case "script":
			if removed := u.handleScriptElement(n, state); removed {
				return nil
			}
		case "img":
			u.handleImgElement(n, state)
		case "source":
			u.handleSourceElement(n, state)
		case "video", "audio":
			u.handleMediaElement(n, tag, state)
		case "image":
			u.handleSVGImageElement(n, state)
		case "object":
			u.handleAttrDataURI(n, "data", assetHint{
				PageName:    state.pageName,
				Category:    "images",
				DefaultPref: "img",
				Source:      "<object data>",
			})
		case "embed":
			u.handleAttrDataURI(n, "src", assetHint{
				PageName:    state.pageName,
				Category:    "images",
				DefaultPref: "img",
				Source:      "<embed src>",
			})
		}

		// Rewrite inline style="..." url(data:...) and image-set(...) on any element.
		if styleVal := getAttr(n, "style"); styleVal != "" && containsDataURIInsensitive(styleVal) {
			rewritten := RewriteInlineStyle(styleVal, u.makeCSSResolver(state.pageName))
			setAttr(n, "style", rewritten)
		}

		// Traverse children unless node was detached/replaced.
		if n.Parent != nil {
			return u.walkNode(n, state)
		}
	}
	return nil
}

func (u *Unpacker) handleLinkElement(n *html.Node, state *pageWalkState) (removed bool) {
	href := getAttr(n, "href")
	if !IsDataURI(href) {
		return false
	}

	rel := strings.ToLower(getAttr(n, "rel"))
	relTokens := strings.Fields(rel)
	hasRel := func(target string) bool {
		for _, tok := range relTokens {
			if tok == target {
				return true
			}
		}
		return false
	}
	hasRelContains := func(sub string) bool {
		for _, tok := range relTokens {
			if strings.Contains(tok, sub) {
				return true
			}
		}
		return false
	}

	switch {
	case hasRel("stylesheet"):
		parsed, ok := ParseDataURIHeader(href)
		if !ok {
			return false
		}
		rawBytes, err := DecodeDataURI(parsed)
		if err != nil {
			u.recordSkipped(model.SkippedAsset{
				Page:      state.pageName,
				Source:    `<link rel="stylesheet">`,
				MimeType:  parsed.MimeType,
				SizeBytes: parsed.EstimatedSize,
				Reason:    "invalid_data_uri",
			})
			removeNode(n)
			return true
		}

		cleanedCSS, ffCount := ProcessCSS(string(rawBytes), RelFromCSS, u.makeCSSResolver(state.pageName), u.addFontFaceRule)
		if ffCount > 0 {
			state.usedFonts = true
		}

		if strings.TrimSpace(cleanedCSS) == "" {
			// All content was @font-face rules moved into fonts.css.
			removeNode(n)
			return true
		}

		relPath, saved := u.storeBytes([]byte(cleanedCSS), "text/css", ".css", assetHint{
			PageName:    state.pageName,
			Category:    "css",
			DefaultPref: "style",
			Source:      `<link rel="stylesheet">`,
		})
		if saved {
			setAttr(n, "href", FormatRelativePath(RelFromHTML, relPath))
		} else {
			removeNode(n)
			return true
		}

	case hasRelContains("icon"):
		semantic := "favicon"
		if hasRel("apple-touch-icon") || hasRel("apple-touch-icon-precomposed") {
			semantic = "apple-touch-icon"
		} else if hasRel("mask-icon") {
			semantic = "mask-icon"
		}
		relPath, ok := u.extractDataURI(href, assetHint{
			PageName:     state.pageName,
			Category:     "icons",
			SemanticName: semantic,
			DefaultPref:  "icon",
			Source:       `<link rel="icon">`,
		})
		if ok {
			setAttr(n, "href", FormatRelativePath(RelFromHTML, relPath))
		} else {
			setAttr(n, "href", "")
		}

	case hasRel("preload"):
		asAttr := strings.ToLower(strings.TrimSpace(getAttr(n, "as")))
		cat := "images"
		pref := "img"
		switch asAttr {
		case "font":
			cat, pref = "fonts", "font"
		case "style":
			cat, pref = "css", "style"
		case "script":
			cat, pref = "js", "script"
		}
		relPath, ok := u.extractDataURI(href, assetHint{
			PageName:    state.pageName,
			Category:    cat,
			DefaultPref: pref,
			Source:      `<link rel="preload">`,
		})
		if ok {
			setAttr(n, "href", FormatRelativePath(RelFromHTML, relPath))
		} else {
			setAttr(n, "href", "")
		}
	}

	return false
}

func (u *Unpacker) handleStyleElement(n *html.Node, state *pageWalkState) (removed bool) {
	rawCSS := collectText(n)
	if strings.TrimSpace(rawCSS) == "" {
		return false
	}

	relMode := RelFromHTML
	if u.opts.ExtractInlineCSS {
		relMode = RelFromCSS
	}

	cleanedCSS, ffCount := ProcessCSS(rawCSS, relMode, u.makeCSSResolver(state.pageName), u.addFontFaceRule)
	if ffCount > 0 {
		state.usedFonts = true
	}

	trimmed := strings.TrimSpace(cleanedCSS)
	if u.opts.ExtractInlineCSS {
		if trimmed == "" {
			removeNode(n)
			return true
		}

		relPath, ok := u.storeBytes([]byte(cleanedCSS), "text/css", ".css", assetHint{
			PageName:    state.pageName,
			Category:    "css",
			DefaultPref: "style",
			Source:      "<style>",
		})
		if !ok {
			removeNode(n)
			return true
		}

		linkNode := &html.Node{
			Type:     html.ElementNode,
			DataAtom: atom.Link,
			Data:     "link",
			Attr: []html.Attribute{
				{Key: "rel", Val: "stylesheet"},
				{Key: "href", Val: FormatRelativePath(RelFromHTML, relPath)},
			},
		}
		if media := strings.TrimSpace(getAttr(n, "media")); media != "" {
			linkNode.Attr = append(linkNode.Attr, html.Attribute{Key: "media", Val: media})
		}
		replaceNode(n, linkNode)
		return true
	}

	// Keep inline <style> updated with rewritten URLs (or remove if emptied by @font-face extraction).
	if trimmed == "" {
		removeNode(n)
		return true
	}
	setNodeText(n, cleanedCSS)
	return false
}

func (u *Unpacker) handleScriptElement(n *html.Node, state *pageWalkState) (removed bool) {
	scriptType := strings.ToLower(strings.TrimSpace(getAttr(n, "type")))
	if semi := strings.IndexByte(scriptType, ';'); semi >= 0 {
		scriptType = strings.TrimSpace(scriptType[:semi])
	}

	// Always preserve structured data JSON-LD.
	if scriptType == "application/ld+json" {
		return false
	}

	// Pure static mode strips all non-JSON-LD scripts.
	if u.opts.StripScripts {
		removeNode(n)
		return true
	}

	if !u.opts.ExtractScripts {
		return false
	}

	// Only extract executable JavaScript scripts (leave custom data templates like text/template intact).
	isJS := scriptType == "" ||
		scriptType == "text/javascript" ||
		scriptType == "application/javascript" ||
		scriptType == "application/x-javascript" ||
		scriptType == "module"
	if !isJS {
		return false
	}

	src := getAttr(n, "src")
	if IsDataURI(src) {
		relPath, ok := u.extractDataURI(src, assetHint{
			PageName:    state.pageName,
			Category:    "js",
			DefaultPref: "script",
			Source:      "<script src>",
		})
		if ok {
			setAttr(n, "src", FormatRelativePath(RelFromHTML, relPath))
		} else {
			removeNode(n)
			return true
		}
		return false
	}

	if src == "" {
		body := collectText(n)
		if strings.TrimSpace(body) != "" {
			relPath, ok := u.storeBytes([]byte(body), "application/javascript", ".js", assetHint{
				PageName:    state.pageName,
				Category:    "js",
				DefaultPref: "script",
				Source:      "<script>",
			})
			if ok {
				clearChildren(n)
				setAttr(n, "src", FormatRelativePath(RelFromHTML, relPath))
			}
		}
	}
	return false
}

func (u *Unpacker) handleImgElement(n *html.Node, state *pageWalkState) {
	semantic, isIcon := deriveImageHint(n)
	category := "images"
	defaultPref := "img"
	if isIcon {
		category = "icons"
		defaultPref = "icon"
	}

	if src := getAttr(n, "src"); IsDataURI(src) {
		relPath, ok := u.extractDataURI(src, assetHint{
			PageName:     state.pageName,
			Category:     category,
			SemanticName: semantic,
			DefaultPref:  defaultPref,
			Source:       "<img src>",
		})
		if ok {
			setAttr(n, "src", FormatRelativePath(RelFromHTML, relPath))
		} else {
			setAttr(n, "src", "")
		}
	}

	if srcset := getAttr(n, "srcset"); srcset != "" && containsDataURIInsensitive(srcset) {
		rewritten := u.rewriteSrcset(srcset, assetHint{
			PageName:     state.pageName,
			Category:     category,
			SemanticName: semantic,
			DefaultPref:  defaultPref,
			Source:       "<img srcset>",
		})
		setAttr(n, "srcset", rewritten)
	}
}

func (u *Unpacker) handleSourceElement(n *html.Node, state *pageWalkState) {
	if srcset := getAttr(n, "srcset"); srcset != "" && containsDataURIInsensitive(srcset) {
		rewritten := u.rewriteSrcset(srcset, assetHint{
			PageName:    state.pageName,
			Category:    "images",
			DefaultPref: "img",
			Source:      "<source srcset>",
		})
		setAttr(n, "srcset", rewritten)
	}

	if src := getAttr(n, "src"); IsDataURI(src) {
		relPath, ok := u.extractDataURI(src, assetHint{
			PageName:    state.pageName,
			Category:    "images",
			DefaultPref: "img",
			Source:      "<source src>",
		})
		if ok {
			setAttr(n, "src", FormatRelativePath(RelFromHTML, relPath))
		} else {
			setAttr(n, "src", "")
		}
	}
}

func (u *Unpacker) handleMediaElement(n *html.Node, tag string, state *pageWalkState) {
	if tag == "video" {
		if poster := getAttr(n, "poster"); IsDataURI(poster) {
			relPath, ok := u.extractDataURI(poster, assetHint{
				PageName:     state.pageName,
				Category:     "images",
				SemanticName: "poster",
				DefaultPref:  "img",
				Source:       "<video poster>",
			})
			if ok {
				setAttr(n, "poster", FormatRelativePath(RelFromHTML, relPath))
			} else {
				setAttr(n, "poster", "")
			}
		}
	}

	if src := getAttr(n, "src"); IsDataURI(src) {
		relPath, ok := u.extractDataURI(src, assetHint{
			PageName:    state.pageName,
			Category:    "images",
			DefaultPref: tag,
			Source:      "<" + tag + " src>",
		})
		if ok {
			setAttr(n, "src", FormatRelativePath(RelFromHTML, relPath))
		} else {
			setAttr(n, "src", "")
		}
	}
}

func (u *Unpacker) handleSVGImageElement(n *html.Node, state *pageWalkState) {
	semantic, isIcon := deriveImageHint(n)
	category := "images"
	defaultPref := "img"
	if isIcon {
		category = "icons"
		defaultPref = "icon"
	}

	for i := range n.Attr {
		key := strings.ToLower(n.Attr[i].Key)
		if (key == "href" || key == "xlink:href") && IsDataURI(n.Attr[i].Val) {
			relPath, ok := u.extractDataURI(n.Attr[i].Val, assetHint{
				PageName:     state.pageName,
				Category:     category,
				SemanticName: semantic,
				DefaultPref:  defaultPref,
				Source:       "<svg><image>",
			})
			if ok {
				n.Attr[i].Val = FormatRelativePath(RelFromHTML, relPath)
			} else {
				n.Attr[i].Val = ""
			}
		}
	}
}

func (u *Unpacker) handleAttrDataURI(n *html.Node, attrName string, hint assetHint) {
	val := getAttr(n, attrName)
	if !IsDataURI(val) {
		return
	}
	relPath, ok := u.extractDataURI(val, hint)
	if ok {
		setAttr(n, attrName, FormatRelativePath(RelFromHTML, relPath))
	} else {
		setAttr(n, attrName, "")
	}
}

// srcsetCandidate represents a single URL + optional descriptor entry inside an HTML srcset attribute.
type srcsetCandidate struct {
	URL        string
	Descriptor string
}

// parseSrcset safely parses an HTML srcset value without ever splitting on the comma
// inside a data:<mime>;base64,... URI.
func parseSrcset(srcset string) []srcsetCandidate {
	var out []srcsetCandidate
	n := len(srcset)
	pos := 0

	skipWS := func() {
		for pos < n && isASCIIWhitespace(srcset[pos]) {
			pos++
		}
	}

	for pos < n {
		for pos < n && (isASCIIWhitespace(srcset[pos]) || srcset[pos] == ',') {
			pos++
		}
		if pos >= n {
			break
		}

		urlStart := pos
		var urlVal string

		if matchFoldAt(srcset, pos, "data:") {
			// Consume data URI header through its first comma (e.g. "data:image/webp;base64,").
			headerComma := strings.IndexByte(srcset[pos:], ',')
			if headerComma < 0 {
				// Malformed data URI; read to end or whitespace.
				for pos < n && !isASCIIWhitespace(srcset[pos]) {
					pos++
				}
				urlVal = srcset[urlStart:pos]
			} else {
				metaPart := strings.ToLower(srcset[pos : pos+headerComma])
				isBase64 := strings.Contains(metaPart, ";base64")
				pos += headerComma + 1

				// Consume payload until whitespace or a candidate-separating comma.
				for pos < n {
					c := srcset[pos]
					if isASCIIWhitespace(c) {
						break
					}
					if c == ',' {
						if isBase64 {
							// ',' is never valid inside base64, so it unambiguously ends the candidate.
							break
						}
						// For non-base64 data URIs (e.g., UTF-8/percent-encoded SVG), treat comma as
						// candidate separator when followed by whitespace, EOL, or another URL scheme.
						if isCandidateCommaBoundary(srcset, pos+1) {
							break
						}
					}
					pos++
				}
				urlVal = srcset[urlStart:pos]
			}
		} else {
			// Standard URL token: ends at whitespace or trailing comma.
			for pos < n && !isASCIIWhitespace(srcset[pos]) {
				pos++
			}
			urlVal = srcset[urlStart:pos]
			if strings.HasSuffix(urlVal, ",") {
				urlVal = strings.TrimRight(urlVal, ",")
				if urlVal != "" {
					out = append(out, srcsetCandidate{URL: urlVal})
				}
				continue
			}
		}

		skipWS()
		if pos < n && srcset[pos] == ',' {
			pos++
			if urlVal != "" {
				out = append(out, srcsetCandidate{URL: urlVal})
			}
			continue
		}

		// Read optional descriptor (e.g., "480w", "2x") until top-level comma or end.
		descStart := pos
		parenDepth := 0
		for pos < n {
			c := srcset[pos]
			if c == '(' {
				parenDepth++
			} else if c == ')' && parenDepth > 0 {
				parenDepth--
			} else if c == ',' && parenDepth == 0 {
				break
			}
			pos++
		}
		desc := strings.TrimSpace(srcset[descStart:pos])
		if pos < n && srcset[pos] == ',' {
			pos++
		}

		if urlVal != "" {
			out = append(out, srcsetCandidate{URL: urlVal, Descriptor: desc})
		}
	}

	return out
}

func isCandidateCommaBoundary(s string, afterComma int) bool {
	if afterComma >= len(s) {
		return true
	}
	if isASCIIWhitespace(s[afterComma]) {
		return true
	}
	rest := s[afterComma:]
	return matchFoldAt(rest, 0, "data:") ||
		matchFoldAt(rest, 0, "http://") ||
		matchFoldAt(rest, 0, "https://") ||
		strings.HasPrefix(rest, "/") ||
		strings.HasPrefix(rest, "./") ||
		strings.HasPrefix(rest, "../")
}

func (u *Unpacker) rewriteSrcset(srcset string, hint assetHint) string {
	candidates := parseSrcset(srcset)
	if len(candidates) == 0 {
		return srcset
	}

	var parts []string
	for _, cand := range candidates {
		finalURL := cand.URL
		if IsDataURI(cand.URL) {
			entryHint := hint
			if cand.Descriptor != "" && entryHint.SemanticName != "" {
				descSlug := slugifyASCII(cand.Descriptor, 10)
				if descSlug != "" {
					entryHint.SemanticName = entryHint.SemanticName + "-" + descSlug
				}
			}
			relPath, ok := u.extractDataURI(cand.URL, entryHint)
			if !ok {
				continue
			}
			finalURL = FormatRelativePath(RelFromHTML, relPath)
		}
		if cand.Descriptor != "" {
			parts = append(parts, finalURL+" "+cand.Descriptor)
		} else {
			parts = append(parts, finalURL)
		}
	}
	return strings.Join(parts, ", ")
}

func (u *Unpacker) makeCSSResolver(pageName string) CSSAssetResolver {
	return func(req CSSAssetRequest) (string, bool) {
		parsed, ok := ParseDataURIHeader(req.DataURI)
		if !ok {
			return "", false
		}

		// Handle nested CSS @import data:text/css... recursively.
		if parsed.MimeType == "text/css" {
			rawBytes, err := DecodeDataURI(parsed)
			if err != nil {
				u.recordSkipped(model.SkippedAsset{
					Page:      pageName,
					Source:    req.Source,
					MimeType:  parsed.MimeType,
					SizeBytes: parsed.EstimatedSize,
					Reason:    "invalid_data_uri",
				})
				return "", false
			}
			nestedCSS, _ := ProcessCSS(string(rawBytes), RelFromCSS, u.makeCSSResolver(pageName), u.addFontFaceRule)
			relPath, saved := u.storeBytes([]byte(nestedCSS), "text/css", ".css", assetHint{
				PageName:    pageName,
				Category:    "css",
				DefaultPref: "style",
				Source:      req.Source,
			})
			if !saved {
				return "", false
			}
			return FormatRelativePath(req.RelMode, relPath), true
		}

		relPath, saved := u.extractDataURI(req.DataURI, assetHint{
			PageName:     pageName,
			Category:     req.CategoryHint,
			SemanticName: req.SemanticName,
			DefaultPref:  req.DefaultPref,
			Source:       req.Source,
		})
		if !saved {
			return "", false
		}
		return FormatRelativePath(req.RelMode, relPath), true
	}
}

func (u *Unpacker) addFontFaceRule(rule string) {
	trimmed := strings.TrimSpace(rule)
	if trimmed == "" {
		return
	}
	sum := sha256.Sum256([]byte(trimmed))
	key := hex.EncodeToString(sum[:])

	u.mu.Lock()
	defer u.mu.Unlock()
	if _, exists := u.fontFaceSeen[key]; exists {
		return
	}
	u.fontFaceSeen[key] = struct{}{}
	u.fontFaceBlocks = append(u.fontFaceBlocks, trimmed)
}

type assetHint struct {
	PageName     string
	Category     string
	SemanticName string
	DefaultPref  string
	Source       string
}

func (u *Unpacker) extractDataURI(rawURI string, hint assetHint) (canonicalRelPath string, ok bool) {
	parsed, valid := ParseDataURIHeader(rawURI)
	if !valid {
		return "", false
	}

	// Filter 1: Skip embedded video/* and audio/* before decoding payload.
	if u.opts.SkipMedia && IsMediaMime(parsed.MimeType) {
		u.recordSkipped(model.SkippedAsset{
			Page:      hint.PageName,
			Source:    hint.Source,
			MimeType:  parsed.MimeType,
			SizeBytes: parsed.EstimatedSize,
			Reason:    "media_skipped",
		})
		return "", false
	}

	// Fast pre-decode rejection when payload grossly exceeds MaxAssetSizeMB (prevents huge allocations).
	maxBytes := u.maxAssetSizeBytes()
	if maxBytes > 0 && parsed.EstimatedSize > maxBytes*2 {
		u.recordSkipped(model.SkippedAsset{
			Page:      hint.PageName,
			Source:    hint.Source,
			MimeType:  parsed.MimeType,
			SizeBytes: parsed.EstimatedSize,
			Reason:    "exceeds_max_size",
		})
		return "", false
	}

	data, err := DecodeDataURI(parsed)
	if err != nil {
		u.recordSkipped(model.SkippedAsset{
			Page:      hint.PageName,
			Source:    hint.Source,
			MimeType:  parsed.MimeType,
			SizeBytes: parsed.EstimatedSize,
			Reason:    "invalid_data_uri",
		})
		return "", false
	}

	resolvedMime, ext := DetectMimeAndExt(parsed.MimeType, data)

	// Re-check media filter after magic-byte sniffing in case MIME was omitted.
	if u.opts.SkipMedia && IsMediaMime(resolvedMime) {
		u.recordSkipped(model.SkippedAsset{
			Page:      hint.PageName,
			Source:    hint.Source,
			MimeType:  resolvedMime,
			SizeBytes: int64(len(data)),
			Reason:    "media_skipped",
		})
		return "", false
	}

	return u.storeBytes(data, resolvedMime, ext, hint)
}

func (u *Unpacker) storeBytes(data []byte, resolvedMime, ext string, hint assetHint) (string, bool) {
	maxBytes := u.maxAssetSizeBytes()
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		u.recordSkipped(model.SkippedAsset{
			Page:      hint.PageName,
			Source:    hint.Source,
			MimeType:  resolvedMime,
			SizeBytes: int64(len(data)),
			Reason:    "exceeds_max_size",
		})
		return "", false
	}

	sum := sha256.Sum256(data)
	hashHex := hex.EncodeToString(sum[:])

	category := ResolveCategory(resolvedMime, ext, hint.Category)
	folder := "assets/" + category

	u.mu.Lock()
	defer u.mu.Unlock()

	if u.opts.DedupAssets {
		if existing, exists := u.hashToRel[hashHex]; exists {
			u.summary.DeduplicatedCount++
			u.summary.SavedByDedupBytes += int64(len(data))
			return existing, true
		}
	}

	relPath := u.allocateFilenameLocked(folder, category, ext, hint.SemanticName, hint.DefaultPref)
	absPath := filepath.Join(u.outputDir, filepath.FromSlash(relPath))

	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		u.skipped = append(u.skipped, model.SkippedAsset{
			Page:      hint.PageName,
			Source:    hint.Source,
			MimeType:  resolvedMime,
			SizeBytes: int64(len(data)),
			Reason:    "write_error: " + err.Error(),
		})
		u.summary.SkippedCount++
		return "", false
	}

	u.usedPaths[relPath] = struct{}{}
	if u.opts.DedupAssets {
		u.hashToRel[hashHex] = relPath
	}
	u.filesByCategory[category] = append(u.filesByCategory[category], relPath)

	switch category {
	case "css":
		u.summary.CSSCount++
	case "fonts":
		u.summary.FontCount++
	case "images":
		u.summary.ImageCount++
	case "icons":
		u.summary.IconCount++
	case "js":
		u.summary.JSCount++
	}
	u.summary.TotalAssets++
	u.summary.TotalExtractedBytes += int64(len(data))

	return relPath, true
}

func (u *Unpacker) allocateFilenameLocked(folder, category, ext, semanticName, defaultPref string) string {
	if semanticName != "" {
		base := slugifyASCII(semanticName, 40)
		if base != "" {
			candidate := folder + "/" + base + ext
			if _, used := u.usedPaths[candidate]; !used {
				return candidate
			}
			for n := 2; ; n++ {
				candidate = fmt.Sprintf("%s/%s-%d%s", folder, base, n, ext)
				if _, used := u.usedPaths[candidate]; !used {
					return candidate
				}
			}
		}
	}

	prefix := defaultPref
	if prefix == "" {
		switch category {
		case "fonts":
			prefix = "font"
		case "icons":
			prefix = "icon"
		case "css":
			prefix = "style"
		case "js":
			prefix = "script"
		default:
			prefix = "img"
		}
	}

	for {
		u.counters[prefix]++
		candidate := fmt.Sprintf("%s/%s-%03d%s", folder, prefix, u.counters[prefix], ext)
		if _, used := u.usedPaths[candidate]; !used {
			return candidate
		}
	}
}

func (u *Unpacker) maxAssetSizeBytes() int64 {
	if u.opts.MaxAssetSizeMB <= 0 {
		return 0
	}
	return int64(u.opts.MaxAssetSizeMB * 1024 * 1024)
}

func (u *Unpacker) recordSkipped(item model.SkippedAsset) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.skipped = append(u.skipped, item)
	u.summary.SkippedCount++
}

// deriveImageHint inspects alt, aria-label, id, and non-utility CSS classes to build a clean semantic prefix.
func deriveImageHint(n *html.Node) (semantic string, isIcon bool) {
	classAttr := strings.ToLower(getAttr(n, "class"))
	idAttr := strings.ToLower(getAttr(n, "id"))
	altAttr := strings.TrimSpace(getAttr(n, "alt"))
	ariaAttr := strings.TrimSpace(getAttr(n, "aria-label"))

	if strings.Contains(classAttr, "icon") || strings.Contains(idAttr, "icon") {
		isIcon = true
	}

	if altAttr != "" {
		slug := slugifyText(altAttr, 26)
		if len(slug) >= 3 && !isAllDigits(slug) {
			return slug, isIcon
		}
	}

	if ariaAttr != "" {
		slug := slugifyText(ariaAttr, 26)
		if len(slug) >= 3 && !isAllDigits(slug) {
			return slug, isIcon
		}
	}

	if idAttr != "" {
		slug := slugifyText(idAttr, 26)
		if len(slug) >= 3 && !isAllDigits(slug) && !isUtilityToken(slug) {
			return slug, isIcon
		}
	}

	for _, tok := range strings.Fields(classAttr) {
		clean := slugifyASCII(tok, 24)
		if len(clean) < 3 || isAllDigits(clean) || isUtilityToken(clean) {
			continue
		}
		return clean, isIcon
	}

	return "", isIcon
}

var utilityPrefixes = []string{
	"w-", "h-", "min-", "max-", "p-", "px-", "py-", "pt-", "pb-", "pl-", "pr-",
	"m-", "mx-", "my-", "mt-", "mb-", "ml-", "mr-", "bg-", "text-", "font-",
	"border", "rounded", "shadow", "object-", "flex", "grid", "col-", "row-",
	"gap-", "space-", "items-", "justify-", "self-", "order-", "z-", "opacity-",
	"scale-", "rotate-", "translate-", "transition", "duration-", "ease-",
	"hover-", "focus-", "sm-", "md-", "lg-", "xl-", "2xl-", "sf-", "wp-image-",
	"attachment-", "size-", "align", "d-", "ms-", "me-", "ps-", "pe-", "fs-", "fw-",
}

var utilityExact = map[string]struct{}{
	"img": {}, "image": {}, "img-fluid": {}, "img-responsive": {}, "lazyload": {},
	"lazyloaded": {}, "loaded": {}, "loading": {}, "block": {}, "inline": {},
	"inline-block": {}, "hidden": {}, "visible": {}, "relative": {}, "absolute": {},
	"fixed": {}, "sticky": {}, "static": {}, "active": {}, "disabled": {},
	"container": {}, "wrapper": {}, "inner": {}, "outer": {}, "item": {},
	"element": {}, "auto": {}, "full": {}, "none": {}, "center": {},
	"left": {}, "right": {}, "top": {}, "bottom": {}, "cover": {}, "contain": {},
}

func isUtilityToken(tok string) bool {
	if _, ok := utilityExact[tok]; ok {
		return true
	}
	for _, pref := range utilityPrefixes {
		if strings.HasPrefix(tok, pref) {
			return true
		}
	}
	return false
}

// slugifyText transliterates Persian/Arabic letters to clean Latin equivalents and builds a safe filename slug.
func slugifyText(input string, maxLen int) string {
	if input == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(input))

	for _, r := range input {
		if mapped, ok := persianTranslit[r]; ok {
			b.WriteString(mapped)
			continue
		}
		if r >= '۰' && r <= '۹' {
			b.WriteByte(byte('0' + (r - '۰')))
			continue
		}
		if r >= '٠' && r <= '٩' {
			b.WriteByte(byte('0' + (r - '٠')))
			continue
		}
		b.WriteRune(r)
	}
	return slugifyASCII(b.String(), maxLen)
}

var persianTranslit = map[rune]string{
	'ا': "a", 'آ': "a", 'أ': "a", 'إ': "e", 'ب': "b", 'پ': "p", 'ت': "t", 'ث': "s",
	'ج': "j", 'چ': "ch", 'ح': "h", 'خ': "kh", 'د': "d", 'ذ': "z", 'ر': "r", 'ز': "z",
	'ژ': "zh", 'س': "s", 'ش': "sh", 'ص': "s", 'ض': "z", 'ط': "t", 'ظ': "z", 'ع': "a",
	'غ': "gh", 'ف': "f", 'ق': "gh", 'ک': "k", 'ك': "k", 'گ': "g", 'ل': "l", 'م': "m",
	'ن': "n", 'و': "v", 'ه': "h", 'ة': "h", 'ی': "y", 'ي': "y", 'ئ': "y", 'ؤ': "o",
	'\u200c': "-",
}

func slugifyASCII(s string, maxLen int) string {
	var b strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || unicode.IsSpace(r) || r == '/' || r == '.':
			if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
		}
		if maxLen > 0 && b.Len() >= maxLen {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isSingleFileMetadataComment(comment string) bool {
	lower := strings.ToLower(comment)
	return strings.Contains(lower, "page saved with singlefile") ||
		strings.Contains(lower, "singlefile") && (strings.Contains(lower, "url:") || strings.Contains(lower, "saved date:"))
}

func sanitizeOutputHTMLName(outputName, sourcePath string) string {
	name := strings.TrimSpace(outputName)
	if name == "" {
		name = filepath.Base(sourcePath)
	}
	name = filepath.Base(name)
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".html" && ext != ".htm" {
		name += ".html"
	}
	if name == ".html" || name == "" {
		return "index.html"
	}
	return name
}

func injectFontsStylesheetLink(head *html.Node) {
	// Avoid duplicate injection if already present.
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "link") &&
			getAttr(c, "href") == "./assets/css/fonts.css" {
			return
		}
	}

	linkNode := &html.Node{
		Type:     html.ElementNode,
		DataAtom: atom.Link,
		Data:     "link",
		Attr: []html.Attribute{
			{Key: "rel", Val: "stylesheet"},
			{Key: "href", Val: "./assets/css/fonts.css"},
		},
	}

	// Insert right before the first stylesheet or <style> so fonts declare early.
	var insertBefore *html.Node
	for c := head.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			tag := strings.ToLower(c.Data)
			if tag == "style" || (tag == "link" && strings.Contains(strings.ToLower(getAttr(c, "rel")), "stylesheet")) {
				insertBefore = c
				break
			}
		}
	}

	if insertBefore != nil {
		head.InsertBefore(linkNode, insertBefore)
	} else {
		head.AppendChild(linkNode)
	}
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, val string) {
	for i := range n.Attr {
		if strings.EqualFold(n.Attr[i].Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func removeAttr(n *html.Node, key string) {
	dst := n.Attr[:0]
	for _, a := range n.Attr {
		if !strings.EqualFold(a.Key, key) {
			dst = append(dst, a)
		}
	}
	n.Attr = dst
}

func removeNode(n *html.Node) {
	if n.Parent != nil {
		n.Parent.RemoveChild(n)
	}
}

func replaceNode(oldNode, newNode *html.Node) {
	if oldNode.Parent == nil {
		return
	}
	oldNode.Parent.InsertBefore(newNode, oldNode)
	oldNode.Parent.RemoveChild(oldNode)
}

func clearChildren(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		n.RemoveChild(c)
		c = next
	}
}

func setNodeText(n *html.Node, text string) {
	clearChildren(n)
	n.AppendChild(&html.Node{
		Type: html.TextNode,
		Data: text,
	})
}

func collectText(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
	}
	return b.String()
}

func isASCIIWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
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