package pipeline

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"pezhvak-scraper/internal/formatter"
	"pezhvak-scraper/internal/model"
	"pezhvak-scraper/internal/unpacker"
)

const (
	ManifestSchemaVersion = "1.0.0"
	GeneratorSignature    = "Pezhvak Scraper v1.0"
)

// BuildRequest defines the inputs required to execute an unpacking pipeline run.
type BuildRequest struct {
	JobID       string
	ProjectID   string
	ProjectName string
	OutputDir   string
	Pages       []model.PageInput
	Options     model.BuildOptions
}

// PipelineState carries shared artifacts and progress context across all pipeline stages.
type PipelineState struct {
	JobID       string
	ProjectID   string
	ProjectName string
	OutputDir   string
	Options     model.BuildOptions
	Pages       []model.PageInput
	StartedAt   time.Time
	OnProgress  func(model.ProgressEvent)

	// Populated during pipeline execution:
	TotalInputBytes  int64
	Unpacker         *unpacker.Unpacker
	PageResults      []unpacker.PageResult
	FinalizeResult   unpacker.FinalizeResult
	FontFamilies     []string
	TotalOutputBytes int64
	SavedPercent     float64
	ManifestPath     string
	Result           model.BuildResult
}

// Emit sends a progress event to the registered UI callback if present.
func (s *PipelineState) Emit(stage string, percent float64, currentPage string, pageIndex int, message string) {
	if s.OnProgress == nil {
		return
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	assetsCount := 0
	if s.Unpacker != nil {
		assetsCount = s.Unpacker.AssetsCount()
	}
	s.OnProgress(model.ProgressEvent{
		JobID:       s.JobID,
		Stage:       stage,
		Percent:     math.Round(percent*10) / 10,
		CurrentPage: currentPage,
		PageIndex:   pageIndex,
		TotalPages:  len(s.Pages),
		Message:     message,
		AssetsCount: assetsCount,
	})
}

// Stage is the extensible contract implemented by every processing step in the build pipeline.
// Future Phase 2 stages (DOM cleanup, WordPress conversion, etc.) can plug directly into Pipeline.
type Stage interface {
	Name() string
	Execute(ctx context.Context, state *PipelineState) error
}

// Pipeline executes an ordered chain of Stage implementations.
type Pipeline struct {
	stages []Stage
}

// NewPipeline constructs a pipeline from an explicit slice of stages.
func NewPipeline(stages ...Stage) *Pipeline {
	cp := make([]Stage, len(stages))
	copy(cp, stages)
	return &Pipeline{stages: cp}
}

// NewDefaultPipeline builds the standard Phase 1 chain:
// ReadStage -> UnpackStage -> FormatStage -> WriteStage.
func NewDefaultPipeline() *Pipeline {
	return NewPipeline(
		&ReadStage{},
		&UnpackStage{},
		&FormatStage{},
		&WriteStage{},
	)
}

// AddStage appends a new stage to the end of the pipeline.
func (p *Pipeline) AddStage(stage Stage) {
	if stage != nil {
		p.stages = append(p.stages, stage)
	}
}

// InsertStageBefore inserts stage immediately before the named target stage.
// If targetName is not found, stage is appended to the end.
func (p *Pipeline) InsertStageBefore(targetName string, stage Stage) {
	if stage == nil {
		return
	}
	for i, existing := range p.stages {
		if existing.Name() == targetName {
			updated := make([]Stage, 0, len(p.stages)+1)
			updated = append(updated, p.stages[:i]...)
			updated = append(updated, stage)
			updated = append(updated, p.stages[i:]...)
			p.stages = updated
			return
		}
	}
	p.stages = append(p.stages, stage)
}

// Run executes all configured stages sequentially and returns a populated BuildResult.
func (p *Pipeline) Run(ctx context.Context, req BuildRequest, onProgress func(model.ProgressEvent)) model.BuildResult {
	started := time.Now()
	jobID := strings.TrimSpace(req.JobID)
	if jobID == "" {
		jobID = generateID("job")
	}
	projectID := strings.TrimSpace(req.ProjectID)
	if projectID == "" {
		projectID = generateID("prj")
	}

	pagesCopy := make([]model.PageInput, len(req.Pages))
	copy(pagesCopy, req.Pages)

	state := &PipelineState{
		JobID:       jobID,
		ProjectID:   projectID,
		ProjectName: strings.TrimSpace(req.ProjectName),
		OutputDir:   strings.TrimSpace(req.OutputDir),
		Options:     req.Options,
		Pages:       pagesCopy,
		StartedAt:   started,
		OnProgress:  onProgress,
	}

	state.Emit("init", 0, "", 0, "Initializing Pezhvak Scraper pipeline...")

	for _, stage := range p.stages {
		if err := ctx.Err(); err != nil {
			return failBuild(state, err, "cancelled")
		}
		if err := stage.Execute(ctx, state); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return failBuild(state, err, "cancelled")
			}
			return failBuild(state, fmt.Errorf("stage %s failed: %w", stage.Name(), err), "error")
		}
	}

	return state.Result
}

func failBuild(state *PipelineState, err error, eventStage string) model.BuildResult {
	durationMs := time.Since(state.StartedAt).Milliseconds()
	state.Emit(eventStage, 100, "", len(state.Pages), err.Error())
	return model.BuildResult{
		Success:         false,
		ProjectID:       state.ProjectID,
		ProjectName:     state.ProjectName,
		OutputDir:       state.OutputDir,
		DurationMs:      durationMs,
		InputSizeBytes:  state.TotalInputBytes,
		OutputSizeBytes: state.TotalOutputBytes,
		Summary:         state.FinalizeResult.Summary,
		Skipped:         state.FinalizeResult.Skipped,
		Error:           err.Error(),
	}
}

// ReadStage validates build inputs, verifies all source HTML files exist, measures total input bytes,
// and ensures every queued page has a unique, clean output filename.
type ReadStage struct{}

func (s *ReadStage) Name() string { return "read" }

func (s *ReadStage) Execute(ctx context.Context, state *PipelineState) error {
	if len(state.Pages) == 0 {
		return errors.New("no input HTML files provided")
	}
	if state.OutputDir == "" {
		return errors.New("output directory is required")
	}
	if state.ProjectName == "" {
		state.ProjectName = filepath.Base(state.OutputDir)
	}

	state.Emit("read", 2, "", 0, fmt.Sprintf("Validating %d input HTML file(s)...", len(state.Pages)))

	usedNames := make(map[string]int, len(state.Pages))
	var totalInput int64

	for i := range state.Pages {
		if err := ctx.Err(); err != nil {
			return err
		}

		src := strings.TrimSpace(state.Pages[i].SourcePath)
		if src == "" {
			return fmt.Errorf("page #%d has empty source path", i+1)
		}

		info, err := os.Stat(src)
		if err != nil {
			return fmt.Errorf("cannot access input file %q: %w", src, err)
		}
		if info.IsDir() {
			return fmt.Errorf("input path %q is a directory, expected .html file", src)
		}
		totalInput += info.Size()

		// Normalize and disambiguate output HTML filenames across multi-page projects.
		outName := normalizePageOutputName(state.Pages[i].OutputName, src, i)
		lowerKey := strings.ToLower(outName)
		if count, exists := usedNames[lowerKey]; exists {
			usedNames[lowerKey] = count + 1
			ext := filepath.Ext(outName)
			base := strings.TrimSuffix(outName, ext)
			outName = fmt.Sprintf("%s-%d%s", base, count+1, ext)
		} else {
			usedNames[lowerKey] = 1
		}
		state.Pages[i].OutputName = outName
		if strings.TrimSpace(state.Pages[i].Label) == "" {
			state.Pages[i].Label = strings.TrimSuffix(outName, filepath.Ext(outName))
		}

		pct := 2 + (8.0 * float64(i+1) / float64(len(state.Pages)))
		state.Emit("read", pct, outName, i+1, fmt.Sprintf("Verified %s (%s)", filepath.Base(src), formatBytesHuman(info.Size())))
	}

	state.TotalInputBytes = totalInput
	return nil
}

// UnpackStage runs the streaming SingleFile unpacker across all queued pages with shared SHA-256 deduplication.
type UnpackStage struct{}

func (s *UnpackStage) Name() string { return "unpack" }

func (s *UnpackStage) Execute(ctx context.Context, state *PipelineState) error {
	if err := os.MkdirAll(state.OutputDir, 0o755); err != nil {
		return fmt.Errorf("create project output dir %q: %w", state.OutputDir, err)
	}

	u, err := unpacker.New(state.OutputDir, state.Options)
	if err != nil {
		return err
	}
	state.Unpacker = u
	state.PageResults = make([]unpacker.PageResult, 0, len(state.Pages))

	total := len(state.Pages)
	for i, page := range state.Pages {
		if err := ctx.Err(); err != nil {
			return err
		}

		startPct := 10.0 + (55.0 * float64(i) / float64(total))
		state.Emit("unpacking", startPct, page.OutputName, i+1, fmt.Sprintf("Unpacking %s (%d/%d)...", page.OutputName, i+1, total))

		res, err := u.ProcessPage(ctx, page)
		if err != nil {
			return fmt.Errorf("unpack page %q: %w", page.SourcePath, err)
		}
		state.PageResults = append(state.PageResults, res)

		donePct := 10.0 + (55.0 * float64(i+1) / float64(total))
		state.Emit("unpacking", donePct, page.OutputName, i+1, fmt.Sprintf("Unpacked %s — %d unique assets", page.OutputName, u.AssetsCount()))
	}

	state.Emit("unpacking", 68, "", total, "Finalizing shared fonts.css and asset registry...")
	finalRes, err := u.Finalize()
	if err != nil {
		return err
	}
	state.FinalizeResult = finalRes

	if finalRes.HasFontsCSS {
		fontsCSSPath := filepath.Join(state.OutputDir, "assets", "css", "fonts.css")
		state.FontFamilies = extractFontFamiliesFromCSSFile(fontsCSSPath)
	} else {
		state.FontFamilies = []string{}
	}

	state.Emit("unpacking", 70, "", total, fmt.Sprintf("Extracted %d assets (%d deduplicated)", finalRes.Summary.TotalAssets, finalRes.Summary.DeduplicatedCount))
	return nil
}

// FormatStage pretty-prints unpacked HTML and CSS files when enabled in BuildOptions.
type FormatStage struct{}

func (s *FormatStage) Name() string { return "format" }

func (s *FormatStage) Execute(ctx context.Context, state *PipelineState) error {
	if !state.Options.FormatHTML && !state.Options.FormatCSS {
		state.Emit("formatting", 90, "", len(state.Pages), "Formatting disabled; skipping stage")
		return nil
	}

	cssFiles := state.FinalizeResult.FilesByCategory["css"]
	totalWork := 0
	if state.Options.FormatHTML {
		totalWork += len(state.PageResults)
	}
	if state.Options.FormatCSS {
		totalWork += len(cssFiles)
	}
	if totalWork == 0 {
		state.Emit("formatting", 90, "", len(state.Pages), "No HTML or CSS files to format")
		return nil
	}

	completed := 0
	emitProgress := func(current string, pageIdx int, msg string) {
		pct := 70.0 + (20.0 * float64(completed) / float64(totalWork))
		state.Emit("formatting", pct, current, pageIdx, msg)
	}

	if state.Options.FormatHTML {
		for i := range state.PageResults {
			if err := ctx.Err(); err != nil {
				return err
			}
			outName := state.PageResults[i].Entry.OutputFile
			absPath := state.PageResults[i].OutputAbsPath
			emitProgress(outName, i+1, fmt.Sprintf("Formatting %s...", outName))

			newSize, err := formatter.FormatHTMLFile(absPath)
			if err != nil {
				return fmt.Errorf("format HTML %q: %w", outName, err)
			}
			state.PageResults[i].Entry.OutputSizeBytes = newSize
			completed++
			emitProgress(outName, i+1, fmt.Sprintf("Formatted %s", outName))
		}
	}

	if state.Options.FormatCSS {
		for _, relCSS := range cssFiles {
			if err := ctx.Err(); err != nil {
				return err
			}
			absCSS := filepath.Join(state.OutputDir, filepath.FromSlash(relCSS))
			emitProgress(filepath.Base(relCSS), len(state.Pages), fmt.Sprintf("Formatting %s...", relCSS))

			if _, err := formatter.FormatCSSFile(absCSS); err != nil {
				return fmt.Errorf("format CSS %q: %w", relCSS, err)
			}
			completed++
			emitProgress(filepath.Base(relCSS), len(state.Pages), fmt.Sprintf("Formatted %s", relCSS))
		}
	}

	state.Emit("formatting", 90, "", len(state.Pages), "Formatting completed")
	return nil
}

// ManifestDocument extends model.ProjectManifest with build-level size savings and discovered font families.
type ManifestDocument struct {
	model.ProjectManifest
	InputSizeBytes  int64    `json:"inputSizeBytes"`
	OutputSizeBytes int64    `json:"outputSizeBytes"`
	SavedPercent    float64  `json:"savedPercent"`
	FontFamilies    []string `json:"fontFamilies"`
}

// WriteStage verifies output HTML & asset files, calculates final output sizes and percentage saved,
// writes structured manifest.json, and builds the final model.BuildResult.
type WriteStage struct{}

func (s *WriteStage) Name() string { return "write" }

func (s *WriteStage) Execute(ctx context.Context, state *PipelineState) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	state.Emit("manifest", 92, "manifest.json", len(state.Pages), "Calculating output sizes and building manifest.json...")

	pages := make([]model.PageManifestEntry, 0, len(state.PageResults))
	var htmlBytes int64
	for i := range state.PageResults {
		entry := state.PageResults[i].Entry
		if stat, err := os.Stat(state.PageResults[i].OutputAbsPath); err == nil {
			entry.OutputSizeBytes = stat.Size()
		}
		htmlBytes += entry.OutputSizeBytes
		pages = append(pages, entry)
	}

	// Measure actual bytes on disk for all extracted assets (reflecting any CSS formatting changes).
	var assetsBytes int64
	for _, list := range state.FinalizeResult.FilesByCategory {
		for _, relPath := range list {
			absPath := filepath.Join(state.OutputDir, filepath.FromSlash(relPath))
			if stat, err := os.Stat(absPath); err == nil {
				assetsBytes += stat.Size()
			}
		}
	}

	summary := state.FinalizeResult.Summary
	summary.TotalExtractedBytes = assetsBytes
	totalOutputBytes := htmlBytes + assetsBytes
	state.TotalOutputBytes = totalOutputBytes

	savedPct := 0.0
	if state.TotalInputBytes > 0 {
		savedPct = (1.0 - (float64(totalOutputBytes) / float64(state.TotalInputBytes))) * 100.0
		savedPct = math.Round(savedPct*100) / 100
	}
	state.SavedPercent = savedPct

	manifestDoc := ManifestDocument{
		ProjectManifest: model.ProjectManifest{
			SchemaVersion: ManifestSchemaVersion,
			ProjectID:     state.ProjectID,
			ProjectName:   state.ProjectName,
			CreatedAt:     time.Now().UTC(),
			Generator:     GeneratorSignature,
			Options:       state.Options,
			Pages:         pages,
			Assets:        summary,
			Files:         state.FinalizeResult.FilesByCategory,
			Skipped:       state.FinalizeResult.Skipped,
		},
		InputSizeBytes:  state.TotalInputBytes,
		OutputSizeBytes: totalOutputBytes,
		SavedPercent:    savedPct,
		FontFamilies:    state.FontFamilies,
	}

	manifestPath := filepath.Join(state.OutputDir, "manifest.json")
	if err := writeJSONUTF8(manifestPath, manifestDoc); err != nil {
		return fmt.Errorf("write manifest.json: %w", err)
	}
	state.ManifestPath = manifestPath

	durationMs := time.Since(state.StartedAt).Milliseconds()
	state.Result = model.BuildResult{
		Success:         true,
		ProjectID:       state.ProjectID,
		ProjectName:     state.ProjectName,
		OutputDir:       state.OutputDir,
		ManifestPath:    manifestPath,
		DurationMs:      durationMs,
		InputSizeBytes:  state.TotalInputBytes,
		OutputSizeBytes: totalOutputBytes,
		Summary:         summary,
		Skipped:         state.FinalizeResult.Skipped,
		Pages:           pages,
	}

	state.Emit("done", 100, "", len(state.Pages), fmt.Sprintf("Completed in %.2fs — %d assets extracted (%.1f%% saved)", float64(durationMs)/1000.0, summary.TotalAssets, savedPct))
	return nil
}

func normalizePageOutputName(explicitName, sourcePath string, index int) string {
	name := strings.TrimSpace(explicitName)
	if name == "" {
		if index == 0 {
			return "index.html"
		}
		name = filepath.Base(sourcePath)
	}
	name = filepath.Base(name)
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".html" && ext != ".htm" {
		name += ".html"
	}
	if name == ".html" || name == "" {
		if index == 0 {
			return "index.html"
		}
		return fmt.Sprintf("page-%d.html", index+1)
	}
	return name
}

func extractFontFamiliesFromCSSFile(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return []string{}
	}
	content := string(data)
	seen := make(map[string]struct{})
	families := make([]string, 0)

	lower := strings.ToLower(content)
	searchPos := 0
	for {
		idx := strings.Index(lower[searchPos:], "font-family")
		if idx < 0 {
			break
		}
		pos := searchPos + idx + len("font-family")
		colonIdx := strings.IndexByte(content[pos:], ':')
		if colonIdx < 0 {
			break
		}
		valStart := pos + colonIdx + 1
		endIdx := strings.IndexAny(content[valStart:], ";}")
		var rawVal string
		if endIdx < 0 {
			rawVal = content[valStart:]
			searchPos = len(content)
		} else {
			rawVal = content[valStart : valStart+endIdx]
			searchPos = valStart + endIdx + 1
		}
		if comma := strings.IndexByte(rawVal, ','); comma >= 0 {
			rawVal = rawVal[:comma]
		}
		fam := strings.Trim(strings.TrimSpace(rawVal), `"'`)
		if fam != "" {
			key := strings.ToLower(fam)
			if _, ok := seen[key]; !ok {
				seen[key] = struct{}{}
				families = append(families, fam)
			}
		}
	}

	sort.Strings(families)
	return families
}

func writeJSONUTF8(path string, v any) error {
	tmpPath := path + ".tmp"
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	encErr := enc.Encode(v)
	closeErr := f.Close()
	if encErr != nil {
		_ = os.Remove(tmpPath)
		return encErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(path)
		if renameErr := os.Rename(tmpPath, path); renameErr != nil {
			_ = os.Remove(tmpPath)
			return renameErr
		}
	}
	return nil
}

func generateID(prefix string) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return fmt.Sprintf("%s-%d-%s", prefix, time.Now().Unix(), hex.EncodeToString(b[:]))
}

func formatBytesHuman(n int64) string {
	const (
		kb = 1024.0
		mb = kb * 1024.0
	)
	f := float64(n)
	switch {
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.1f KB", f/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}