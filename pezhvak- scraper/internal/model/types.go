package model

import "time"

// AppConfig stores persistent desktop application preferences.
type AppConfig struct {
	OutputRoot     string       `json:"outputRoot"`
	DefaultOptions BuildOptions `json:"defaultOptions"`
	Theme          string       `json:"theme"`
	Language       string       `json:"language"`
	MaxConcurrency int          `json:"maxConcurrency"`
}

// BuildOptions controls how SingleFile HTML exports are unpacked and cleaned.
type BuildOptions struct {
	SkipMedia        bool    `json:"skipMedia"`
	MaxAssetSizeMB   float64 `json:"maxAssetSizeMB"`
	StripScripts     bool    `json:"stripScripts"`
	ExtractScripts   bool    `json:"extractScripts"`
	ExtractInlineCSS bool    `json:"extractInlineCSS"`
	CleanupHTML      bool    `json:"cleanupHTML"`
	FormatHTML       bool    `json:"formatHTML"`
	FormatCSS        bool    `json:"formatCSS"`
	DedupAssets      bool    `json:"dedupAssets"`
}

// DefaultBuildOptions returns safe, high-quality defaults for unpacking SingleFile exports.
func DefaultBuildOptions() BuildOptions {
	return BuildOptions{
		SkipMedia:        true,
		MaxAssetSizeMB:   25,
		StripScripts:     true,
		ExtractScripts:   false,
		ExtractInlineCSS: true,
		CleanupHTML:      true,
		FormatHTML:       true,
		FormatCSS:        true,
		DedupAssets:      true,
	}
}

// PageInput represents a single SingleFile .html export queued for unpacking.
type PageInput struct {
	SourcePath string `json:"sourcePath"`
	OutputName string `json:"outputName"`
	Label      string `json:"label"`
}

// AssetSummary aggregates extracted asset counts, deduplication savings, and total sizes.
type AssetSummary struct {
	CSSCount            int   `json:"cssCount"`
	FontCount           int   `json:"fontCount"`
	ImageCount          int   `json:"imageCount"`
	IconCount           int   `json:"iconCount"`
	JSCount             int   `json:"jsCount"`
	TotalAssets         int   `json:"totalAssets"`
	DeduplicatedCount   int   `json:"deduplicatedCount"`
	SavedByDedupBytes   int64 `json:"savedByDedupBytes"`
	TotalExtractedBytes int64 `json:"totalExtractedBytes"`
	SkippedCount        int   `json:"skippedCount"`
}

// SkippedAsset records any embedded Data URI omitted due to media filters, size limits, or decoding errors.
type SkippedAsset struct {
	Page      string `json:"page"`
	Source    string `json:"source"`
	MimeType  string `json:"mimeType"`
	SizeBytes int64  `json:"sizeBytes"`
	Reason    string `json:"reason"`
}

// PageManifestEntry holds metadata for one unpacked HTML page in the project manifest.
type PageManifestEntry struct {
	SourceFile      string `json:"sourceFile"`
	OutputFile      string `json:"outputFile"`
	Title           string `json:"title"`
	InputSizeBytes  int64  `json:"inputSizeBytes"`
	OutputSizeBytes int64  `json:"outputSizeBytes"`
}

// ProjectManifest is written to manifest.json inside every unpacked project folder.
type ProjectManifest struct {
	SchemaVersion string              `json:"schemaVersion"`
	ProjectID     string              `json:"projectId"`
	ProjectName   string              `json:"projectName"`
	CreatedAt     time.Time           `json:"createdAt"`
	Generator     string              `json:"generator"`
	Options       BuildOptions        `json:"options"`
	Pages         []PageManifestEntry `json:"pages"`
	Assets        AssetSummary        `json:"assets"`
	Files         map[string][]string `json:"files"`
	Skipped       []SkippedAsset      `json:"skipped"`
}

// ProjectRecord is a compact history item persisted by the app for browsing past unpacks.
type ProjectRecord struct {
	ID              string       `json:"id"`
	Name            string       `json:"name"`
	OutputDir       string       `json:"outputDir"`
	CreatedAt       time.Time    `json:"createdAt"`
	PageCount       int          `json:"pageCount"`
	InputSizeBytes  int64        `json:"inputSizeBytes"`
	OutputSizeBytes int64        `json:"outputSizeBytes"`
	Assets          AssetSummary `json:"assets"`
	DurationMs      int64        `json:"durationMs"`
}

// ProgressEvent is emitted during build execution to update the desktop UI in real time.
type ProgressEvent struct {
	JobID       string  `json:"jobId"`
	Stage       string  `json:"stage"`
	Percent     float64 `json:"percent"`
	CurrentPage string  `json:"currentPage"`
	PageIndex   int     `json:"pageIndex"`
	TotalPages  int     `json:"totalPages"`
	Message     string  `json:"message"`
	AssetsCount int     `json:"assetsCount"`
}

// BuildResult is returned to the UI when a build pipeline finishes or fails.
type BuildResult struct {
	Success         bool                `json:"success"`
	ProjectID       string              `json:"projectId"`
	ProjectName     string              `json:"projectName"`
	OutputDir       string              `json:"outputDir"`
	ManifestPath    string              `json:"manifestPath"`
	DurationMs      int64               `json:"durationMs"`
	InputSizeBytes  int64               `json:"inputSizeBytes"`
	OutputSizeBytes int64               `json:"outputSizeBytes"`
	Summary         AssetSummary        `json:"summary"`
	Skipped         []SkippedAsset      `json:"skipped"`
	Pages           []PageManifestEntry `json:"pages"`
	Error           string              `json:"error,omitempty"`
}