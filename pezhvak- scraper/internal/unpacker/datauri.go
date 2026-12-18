package unpacker

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
)

// ParsedDataURI holds the parsed header and zero-copy payload view of a data: URI.
type ParsedDataURI struct {
	MimeType      string
	Charset       string
	IsBase64      bool
	EstimatedSize int64
	RawPayload    string
}

// IsDataURI reports whether raw begins with the "data:" scheme (case-insensitive, ignoring leading space).
func IsDataURI(raw string) bool {
	s := strings.TrimSpace(raw)
	return len(s) >= 5 && strings.EqualFold(s[:5], "data:")
}

// ParseDataURIHeader parses metadata of a data: URI without allocating or decoding its payload.
// This allows media/size filters to reject huge payloads before decoding.
func ParseDataURIHeader(raw string) (ParsedDataURI, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 5 || !strings.EqualFold(s[:5], "data:") {
		return ParsedDataURI{}, false
	}

	commaIdx := strings.IndexByte(s, ',')
	if commaIdx < 0 {
		return ParsedDataURI{}, false
	}

	meta := s[5:commaIdx]
	payload := s[commaIdx+1:]

	res := ParsedDataURI{
		MimeType:   "text/plain",
		RawPayload: payload,
	}

	if meta != "" {
		parts := strings.Split(meta, ";")
		for idx, rawPart := range parts {
			part := strings.TrimSpace(rawPart)
			if part == "" {
				continue
			}
			lower := strings.ToLower(part)
			if idx == 0 && strings.Contains(lower, "/") && !strings.Contains(lower, "=") {
				res.MimeType = lower
				continue
			}
			if lower == "base64" {
				res.IsBase64 = true
				continue
			}
			if lower == "utf8" || lower == "utf-8" {
				res.Charset = "utf-8"
				continue
			}
			if strings.HasPrefix(lower, "charset=") {
				res.Charset = strings.TrimSpace(lower[len("charset="):])
			}
		}
	}

	if res.IsBase64 {
		res.EstimatedSize = (int64(len(payload)) * 3) / 4
	} else {
		res.EstimatedSize = int64(len(payload))
	}

	return res, true
}

// DecodeDataURI decodes either a Base64 or URL-encoded/UTF-8 Data URI payload.
func DecodeDataURI(parsed ParsedDataURI) ([]byte, error) {
	if parsed.IsBase64 {
		return decodeBase64Flexible(parsed.RawPayload)
	}
	return lenientPercentDecode(parsed.RawPayload), nil
}

func decodeBase64Flexible(raw string) ([]byte, error) {
	src := raw
	if strings.IndexByte(src, '%') >= 0 {
		src = string(lenientPercentDecode(src))
	}

	clean := make([]byte, 0, len(src))
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			continue
		}
		clean = append(clean, c)
	}
	for len(clean) > 0 && clean[len(clean)-1] == '=' {
		clean = clean[:len(clean)-1]
	}
	if len(clean) == 0 {
		return []byte{}, nil
	}

	dst := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
	n, err := base64.RawStdEncoding.Decode(dst, clean)
	if err == nil {
		return dst[:n], nil
	}

	n, urlErr := base64.RawURLEncoding.Decode(dst, clean)
	if urlErr == nil {
		return dst[:n], nil
	}
	return nil, errors.New("invalid base64 payload: " + err.Error())
}

// lenientPercentDecode decodes valid %XX sequences while preserving literal '+' and unescaped '%'
// (common in inline UTF-8 SVG data URIs such as width="100%").
func lenientPercentDecode(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := fromHexChar(s[i+1])
			lo, ok2 := fromHexChar(s[i+2])
			if ok1 && ok2 {
				out = append(out, (hi<<4)|lo)
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return out
}

func fromHexChar(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// IsMediaMime reports whether a MIME type represents embedded video or audio.
func IsMediaMime(mimeType string) bool {
	m := strings.ToLower(strings.TrimSpace(mimeType))
	return strings.HasPrefix(m, "video/") || strings.HasPrefix(m, "audio/")
}

// DetectMimeAndExt normalizes MIME types and inspects magic bytes when the declared MIME is generic.
func DetectMimeAndExt(declaredMime string, data []byte) (string, string) {
	m := strings.ToLower(strings.TrimSpace(declaredMime))
	if semi := strings.IndexByte(m, ';'); semi >= 0 {
		m = strings.TrimSpace(m[:semi])
	}

	if ext, ok := knownMimeExt[m]; ok {
		return m, ext
	}

	// Inspect binary/text signatures when MIME is unknown, octet-stream, or generic text/plain.
	if sniffedMime, sniffedExt, ok := sniffMagicBytes(data); ok {
		return sniffedMime, sniffedExt
	}

	if len(data) > 0 {
		detected := strings.ToLower(http.DetectContentType(data))
		if semi := strings.IndexByte(detected, ';'); semi >= 0 {
			detected = strings.TrimSpace(detected[:semi])
		}
		if ext, ok := knownMimeExt[detected]; ok {
			return detected, ext
		}
		if m == "" || m == "application/octet-stream" {
			m = detected
		}
	}

	if m == "" {
		m = "application/octet-stream"
	}
	return m, ".bin"
}

var knownMimeExt = map[string]string{
	"image/svg+xml":                 ".svg",
	"image/png":                     ".png",
	"image/apng":                    ".png",
	"image/jpeg":                    ".jpg",
	"image/jpg":                     ".jpg",
	"image/pjpeg":                   ".jpg",
	"image/webp":                    ".webp",
	"image/avif":                    ".avif",
	"image/gif":                     ".gif",
	"image/x-icon":                  ".ico",
	"image/vnd.microsoft.icon":      ".ico",
	"image/ico":                     ".ico",
	"image/bmp":                     ".bmp",
	"image/tiff":                    ".tiff",
	"font/woff2":                    ".woff2",
	"application/font-woff2":        ".woff2",
	"application/x-font-woff2":      ".woff2",
	"font/woff":                     ".woff",
	"application/font-woff":         ".woff",
	"application/x-font-woff":       ".woff",
	"font/ttf":                      ".ttf",
	"font/truetype":                 ".ttf",
	"application/font-ttf":          ".ttf",
	"application/x-font-ttf":        ".ttf",
	"application/x-font-truetype":   ".ttf",
	"font/otf":                      ".otf",
	"font/opentype":                 ".otf",
	"application/font-otf":          ".otf",
	"application/x-font-otf":        ".otf",
	"application/x-font-opentype":   ".otf",
	"application/vnd.ms-fontobject": ".eot",
	"font/eot":                      ".eot",
	"text/css":                      ".css",
	"text/javascript":               ".js",
	"application/javascript":        ".js",
	"application/x-javascript":      ".js",
	"text/ecmascript":               ".js",
	"application/json":              ".json",
	"application/ld+json":           ".json",
	"video/mp4":                     ".mp4",
	"video/webm":                    ".webm",
	"audio/mpeg":                    ".mp3",
	"audio/ogg":                     ".ogg",
	"audio/wav":                     ".wav",
}

func sniffMagicBytes(data []byte) (string, string, bool) {
	if len(data) >= 4 {
		switch {
		case bytes.Equal(data[:4], []byte("wOF2")):
			return "font/woff2", ".woff2", true
		case bytes.Equal(data[:4], []byte("wOFF")):
			return "font/woff", ".woff", true
		case bytes.Equal(data[:4], []byte("OTTO")):
			return "font/otf", ".otf", true
		case bytes.Equal(data[:4], []byte{0x00, 0x01, 0x00, 0x00}) || bytes.Equal(data[:4], []byte("true")):
			return "font/ttf", ".ttf", true
		case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
			return "image/png", ".png", true
		case bytes.Equal(data[:3], []byte{0xFF, 0xD8, 0xFF}):
			return "image/jpeg", ".jpg", true
		case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
			return "image/gif", ".gif", true
		case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
			return "image/webp", ".webp", true
		case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) && (bytes.Equal(data[8:12], []byte("avif")) || bytes.Equal(data[8:12], []byte("avis"))):
			return "image/avif", ".avif", true
		case bytes.Equal(data[:4], []byte{0x00, 0x00, 0x01, 0x00}):
			return "image/x-icon", ".ico", true
		}
	}

	// Check for inline/raw SVG content (ignoring UTF-8 BOM and whitespace).
	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}
	sample = bytes.TrimPrefix(sample, []byte{0xEF, 0xBB, 0xBF})
	trimmed := bytes.TrimSpace(sample)
	lower := bytes.ToLower(trimmed)
	if bytes.HasPrefix(lower, []byte("<svg")) || (bytes.HasPrefix(lower, []byte("<?xml")) && bytes.Contains(lower, []byte("<svg"))) {
		return "image/svg+xml", ".svg", true
	}

	return "", "", false
}

// ResolveCategory maps MIME type, extension, and contextual hint to one of:
// "fonts", "icons", "images", "css", "js".
func ResolveCategory(mimeType, ext, hintCategory string) string {
	switch ext {
	case ".woff2", ".woff", ".ttf", ".otf", ".eot":
		return "fonts"
	case ".css":
		return "css"
	case ".js":
		return "js"
	case ".ico":
		return "icons"
	}

	if strings.HasPrefix(mimeType, "font/") || strings.Contains(mimeType, "font") {
		return "fonts"
	}
	if mimeType == "text/css" {
		return "css"
	}
	if strings.Contains(mimeType, "javascript") || strings.Contains(mimeType, "ecmascript") {
		return "js"
	}
	if hintCategory == "fonts" || hintCategory == "icons" || hintCategory == "css" || hintCategory == "js" {
		return hintCategory
	}
	return "images"
}