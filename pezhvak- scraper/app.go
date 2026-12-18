package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"pezhvak-scraper/internal/model"
	"pezhvak-scraper/internal/pipeline"
	"pezhvak-scraper/internal/preview"
	"pezhvak-scraper/internal/store"
)

// App exposes backend services to the Wails v2 frontend.
type App struct {
	ctx        context.Context
	store      *store.Store
	pipeline   *pipeline.Pipeline
	previewSrv *preview.Server

	buildMu     sync.Mutex
	buildCancel context.CancelFunc
	isBuilding  bool
}

// NewApp constructs the desktop application controller with portable storage, pipeline, and preview server.
func NewApp() *App {
	st, err := store.NewPortable()
	if err != nil {
		cwd, _ := os.Getwd()
		st, _ = store.NewAtDir(cwd)
	}

	return &App{
		store:      st,
		pipeline:   pipeline.NewDefaultPipeline(),
		previewSrv: preview.NewServer(),
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	// Listen for native Windows Explorer file drops and emit validated HTML items to the UI.
	wailsRuntime.OnFileDrop(ctx, func(x, y int, paths []string) {
		if len(paths) == 0 {
			return
		}
		items, err := a.InspectFilePaths(paths)
		if err != nil || len(items) == 0 {
			return
		}
		wailsRuntime.EventsEmit(ctx, "files:dropped", items)
	})
}

func (a *App) shutdown(ctx context.Context) {
	a.CancelBuild()
	if a.previewSrv != nil {
		_ = a.previewSrv.Stop()
	}
}

// SelectHTMLFiles opens a native Windows multi-file dialog for SingleFile .html/.htm exports
// and returns validated PageInput items with real OS paths, formatted file sizes, and clean slugs.
func (a *App) SelectHTMLFiles() ([]model.PageInput, error) {
	paths, err := wailsRuntime.OpenMultipleFilesDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title: "Select SingleFile HTML Export(s)",
		Filters: []wailsRuntime.FileFilter{
			{
				DisplayName: "HTML Files (*.html;*.htm)",
				Pattern:     "*.html;*.htm",
			},
		},
	})
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return []model.PageInput{}, nil
	}
	return a.InspectFilePaths(paths)
}

// InspectFilePaths validates OS file paths (from file dialog or native drag-and-drop),
// filters for readable .html/.htm files, attaches human-readable sizes, and suggests clean output slugs.
func (a *App) InspectFilePaths(paths []string) ([]model.PageInput, error) {
	results := make([]model.PageInput, 0, len(paths))
	seenPaths := make(map[string]struct{}, len(paths))
	usedSlugs := make(map[string]int, len(paths))

	for _, raw := range paths {
		cleaned := strings.TrimSpace(raw)
		if cleaned == "" {
			continue
		}
		absPath, err := filepath.Abs(cleaned)
		if err != nil {
			continue
		}
		pathKey := strings.ToLower(absPath)
		if _, dup := seenPaths[pathKey]; dup {
			continue
		}

		info, err := os.Stat(absPath)
		if err != nil || info.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(absPath))
		if ext != ".html" && ext != ".htm" {
			continue
		}

		seenPaths[pathKey] = struct{}{}

		slug := suggestCleanPageSlug(absPath, len(results))
		slugKey := strings.ToLower(slug)
		if count, exists := usedSlugs[slugKey]; exists {
			usedSlugs[slugKey] = count + 1
			base := strings.TrimSuffix(slug, ".html")
			slug = fmt.Sprintf("%s-%d.html", base, count+1)
		} else {
			usedSlugs[slugKey] = 1
		}

		results = append(results, model.PageInput{
			SourcePath: absPath,
			OutputName: slug,
			Label:      fmt.Sprintf("%s (%s)", filepath.Base(absPath), formatFileSize(info.Size())),
		})
	}

	return results, nil
}

// GetFileSizes returns exact byte sizes on disk for a list of file paths so the UI can show totals.
func (a *App) GetFileSizes(paths []string) map[string]int64 {
	sizes := make(map[string]int64, len(paths))
	for _, p := range paths {
		if info, err := os.Stat(strings.TrimSpace(p)); err == nil && !info.IsDir() {
			sizes[p] = info.Size()
		}
	}
	return sizes
}

// SelectOutputFolder opens a native Windows directory chooser dialog.
func (a *App) SelectOutputFolder() (string, error) {
	cfg := a.GetConfig()
	defaultDir := ""
	if cfg.OutputRoot != "" {
		if info, err := os.Stat(cfg.OutputRoot); err == nil && info.IsDir() {
			defaultDir = cfg.OutputRoot
		}
	}

	selected, err := wailsRuntime.OpenDirectoryDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title:            "Select Output Folder",
		DefaultDirectory: defaultDir,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(selected), nil
}

// GetConfig returns the persisted portable application config (or defaults if none saved yet).
func (a *App) GetConfig() model.AppConfig {
	if a.store == nil {
		return model.AppConfig{
			DefaultOptions: model.DefaultBuildOptions(),
			Theme:          "light",
			Language:       "fa",
			MaxConcurrency: 2,
		}
	}
	cfg, err := a.store.LoadConfig()
	if err != nil {
		return a.store.DefaultConfig()
	}
	return cfg
}

// SaveConfig persists the portable configuration next to the executable.
func (a *App) SaveConfig(cfg model.AppConfig) error {
	if a.store == nil {
		return errors.New("storage backend is not initialized")
	}
	return a.store.SaveConfig(cfg)
}

// StartBuild executes the full unpacking pipeline for the queued SingleFile HTML pages
// and streams real-time "build:progress" events to the frontend.
func (a *App) StartBuild(projectName string, outputDir string, pages []model.PageInput, opts model.BuildOptions) (model.BuildResult, error) {
	if len(pages) == 0 {
		return model.BuildResult{Success: false, Error: "No HTML files queued for unpacking"}, errors.New("no HTML files queued for unpacking")
	}

	a.buildMu.Lock()
	if a.isBuilding {
		a.buildMu.Unlock()
		return model.BuildResult{Success: false, Error: "A build is already in progress"}, errors.New("a build is already in progress")
	}
	parentCtx := a.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	buildCtx, cancel := context.WithCancel(parentCtx)
	a.buildCancel = cancel
	a.isBuilding = true
	a.buildMu.Unlock()

	defer func() {
		cancel()
		a.buildMu.Lock()
		a.buildCancel = nil
		a.isBuilding = false
		a.buildMu.Unlock()
	}()

	cfg := a.GetConfig()
	rootDir := strings.TrimSpace(outputDir)
	if rootDir == "" {
		rootDir = cfg.OutputRoot
	}
	if rootDir == "" && a.store != nil {
		rootDir = filepath.Join(a.store.BaseDir(), "projects")
	}

	cleanProjectName := strings.TrimSpace(projectName)
	if cleanProjectName == "" {
		cleanProjectName = deriveProjectName(pages[0].SourcePath)
	}

	folderName := sanitizeFolderName(cleanProjectName)
	targetDir := rootDir
	if !strings.EqualFold(filepath.Base(filepath.Clean(rootDir)), folderName) {
		targetDir = filepath.Join(rootDir, folderName)
	}

	req := pipeline.BuildRequest{
		ProjectName: cleanProjectName,
		OutputDir:   targetDir,
		Pages:       pages,
		Options:     opts,
	}

	result := a.pipeline.Run(buildCtx, req, func(ev model.ProgressEvent) {
		if a.ctx != nil {
			wailsRuntime.EventsEmit(a.ctx, "build:progress", ev)
		}
	})

	if result.Success && a.store != nil {
		rec := model.ProjectRecord{
			ID:              result.ProjectID,
			Name:            result.ProjectName,
			OutputDir:       result.OutputDir,
			CreatedAt:       time.Now().UTC(),
			PageCount:       len(result.Pages),
			InputSizeBytes:  result.InputSizeBytes,
			OutputSizeBytes: result.OutputSizeBytes,
			Assets:          result.Summary,
			DurationMs:      result.DurationMs,
		}
		_ = a.store.UpsertProject(rec)

		cfg.OutputRoot = rootDir
		cfg.DefaultOptions = opts
		_ = a.store.SaveConfig(cfg)
	}

	if !result.Success {
		return result, errors.New(result.Error)
	}
	return result, nil
}

// CancelBuild signals cancellation to an active unpacking build, if any.
func (a *App) CancelBuild() {
	a.buildMu.Lock()
	cancel := a.buildCancel
	a.buildMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// GetProjects returns the persisted unpacked project history sorted newest-first.
func (a *App) GetProjects() []model.ProjectRecord {
	if a.store == nil {
		return []model.ProjectRecord{}
	}
	list, err := a.store.ListProjects()
	if err != nil || list == nil {
		return []model.ProjectRecord{}
	}
	return list
}

// DeleteProjectRecord removes a project entry from projects.json without deleting files on disk.
func (a *App) DeleteProjectRecord(id string) error {
	if a.store == nil {
		return errors.New("storage backend is not initialized")
	}
	return a.store.DeleteProject(strings.TrimSpace(id))
}

// StartPreview launches (or switches) the embedded localhost static file server for projectDir
// and opens the entry page in the user's default browser.
func (a *App) StartPreview(projectDir string) (string, error) {
	dir := strings.TrimSpace(projectDir)
	if dir == "" {
		return "", errors.New("project directory is required")
	}

	baseURL, err := a.previewSrv.Start(dir)
	if err != nil {
		return "", err
	}

	entryPage := findEntryHTMLFile(dir)
	openURL := baseURL + "/"
	if entryPage != "" {
		openURL = a.previewSrv.PageURL(entryPage)
	}

	if a.ctx != nil {
		wailsRuntime.BrowserOpenURL(a.ctx, openURL)
	}
	return openURL, nil
}

// StopPreview stops the embedded preview HTTP server if currently running.
func (a *App) StopPreview() error {
	if a.previewSrv == nil {
		return nil
	}
	return a.previewSrv.Stop()
}

// OpenFolder opens a directory in Windows Explorer without flashing a console window.
func (a *App) OpenFolder(path string) error {
	absPath, err := validateExistingPath(path)
	if err != nil {
		return err
	}
	cmd := exec.Command("explorer.exe", absPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// OpenFile opens a file with its default Windows association using cmd /c start without a console window.
func (a *App) OpenFile(path string) error {
	absPath, err := validateExistingPath(path)
	if err != nil {
		return err
	}
	cmd := exec.Command("cmd.exe", "/c", "start", "", absPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// OpenInVSCode opens projectDir in Visual Studio Code without flashing a console window.
func (a *App) OpenInVSCode(projectDir string) error {
	absDir, err := validateExistingPath(projectDir)
	if err != nil {
		return err
	}

	codeBin := findVSCodeExecutable()
	if codeBin == "" {
		return errors.New("Visual Studio Code ('code') was not found on this system")
	}

	var cmd *exec.Cmd
	if strings.HasSuffix(strings.ToLower(codeBin), ".cmd") {
		cmd = exec.Command("cmd.exe", "/c", codeBin, absDir)
	} else {
		cmd = exec.Command(codeBin, absDir)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

func validateExistingPath(p string) (string, error) {
	cleaned := strings.TrimSpace(p)
	if cleaned == "" {
		return "", errors.New("path is empty")
	}
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	if _, err := os.Stat(absPath); err != nil {
		return "", fmt.Errorf("path does not exist: %w", err)
	}
	return absPath, nil
}

func findVSCodeExecutable() string {
	for _, candidate := range []string{"code.cmd", "code"} {
		if found, err := exec.LookPath(candidate); err == nil && found != "" {
			return found
		}
	}

	// Check standard per-user and system-wide Windows VS Code installation locations.
	localAppData := os.Getenv("LOCALAPPDATA")
	programFiles := os.Getenv("ProgramFiles")
	fallbackPaths := []string{
		filepath.Join(localAppData, "Programs", "Microsoft VS Code", "bin", "code.cmd"),
		filepath.Join(programFiles, "Microsoft VS Code", "bin", "code.cmd"),
		filepath.Join(localAppData, "Programs", "Microsoft VS Code", "Code.exe"),
		filepath.Join(programFiles, "Microsoft VS Code", "Code.exe"),
	}
	for _, p := range fallbackPaths {
		if p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	return ""
}

func findEntryHTMLFile(dir string) string {
	indexPath := filepath.Join(dir, "index.html")
	if info, err := os.Stat(indexPath); err == nil && !info.IsDir() {
		return "index.html"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext == ".html" || ext == ".htm" {
			return e.Name()
		}
	}
	return ""
}

func suggestCleanPageSlug(sourcePath string, index int) string {
	base := strings.TrimSuffix(filepath.Base(sourcePath), filepath.Ext(sourcePath))
	// Strip trailing SingleFile timestamp suffixes such as " (2025_03_12 14_20_00)".
	if parenIdx := strings.LastIndex(base, "("); parenIdx > 0 && strings.HasSuffix(strings.TrimSpace(base), ")") {
		inner := base[parenIdx+1:]
		if strings.Contains(inner, "_") || strings.Contains(inner, ":") {
			base = strings.TrimSpace(base[:parenIdx])
		}
	}

	slug := slugifyFilename(base, 36)
	if index == 0 && (slug == "" || slug == "home" || slug == "index" || slug == "main") {
		return "index.html"
	}
	if slug == "" {
		if index == 0 {
			return "index.html"
		}
		return fmt.Sprintf("page-%d.html", index+1)
	}
	return slug + ".html"
}

func deriveProjectName(firstSourcePath string) string {
	base := strings.TrimSuffix(filepath.Base(firstSourcePath), filepath.Ext(firstSourcePath))
	if parenIdx := strings.LastIndex(base, "("); parenIdx > 0 && strings.HasSuffix(strings.TrimSpace(base), ")") {
		base = strings.TrimSpace(base[:parenIdx])
	}
	slug := slugifyFilename(base, 32)
	if slug != "" {
		return slug
	}
	return "project-" + time.Now().Format("20060102-150405")
}

func sanitizeFolderName(name string) string {
	trimmed := strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range trimmed {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			b.WriteByte('-')
		default:
			if r >= 32 {
				b.WriteRune(r)
			}
		}
	}
	cleaned := strings.Trim(strings.TrimSpace(b.String()), ".-")
	if cleaned == "" {
		return "project-" + time.Now().Format("20060102-150405")
	}
	return cleaned
}

func slugifyFilename(input string, maxLen int) string {
	var translit strings.Builder
	translit.Grow(len(input))
	for _, r := range input {
		if mapped, ok := appPersianMap[r]; ok {
			translit.WriteString(mapped)
			continue
		}
		if r >= '۰' && r <= '۹' {
			translit.WriteByte(byte('0' + (r - '۰')))
			continue
		}
		if r >= '٠' && r <= '٩' {
			translit.WriteByte(byte('0' + (r - '٠')))
			continue
		}
		translit.WriteRune(r)
	}

	var out strings.Builder
	prevDash := true
	for _, r := range strings.ToLower(translit.String()) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			out.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || r == '.' || unicode.IsSpace(r):
			if !prevDash && out.Len() > 0 {
				out.WriteByte('-')
				prevDash = true
			}
		}
		if maxLen > 0 && out.Len() >= maxLen {
			break
		}
	}
	return strings.Trim(out.String(), "-")
}

var appPersianMap = map[rune]string{
	'ا': "a", 'آ': "a", 'أ': "a", 'إ': "e", 'ب': "b", 'پ': "p", 'ت': "t", 'ث': "s",
	'ج': "j", 'چ': "ch", 'ح': "h", 'خ': "kh", 'د': "d", 'ذ': "z", 'ر': "r", 'ز': "z",
	'ژ': "zh", 'س': "s", 'ش': "sh", 'ص': "s", 'ض': "z", 'ط': "t", 'ظ': "z", 'ع': "a",
	'غ': "gh", 'ف': "f", 'ق': "gh", 'ک': "k", 'ك': "k", 'گ': "g", 'ل': "l", 'م': "m",
	'ن': "n", 'و': "v", 'ه': "h", 'ة': "h", 'ی': "y", 'ي': "y", 'ئ': "y", 'ؤ': "o",
	'\u200c': "-",
}

func formatFileSize(n int64) string {
	const (
		kb = 1024.0
		mb = kb * 1024.0
		gb = mb * 1024.0
	)
	f := float64(n)
	switch {
	case f >= gb:
		return fmt.Sprintf("%.2f GB", f/gb)
	case f >= mb:
		return fmt.Sprintf("%.1f MB", f/mb)
	case f >= kb:
		return fmt.Sprintf("%.1f KB", f/kb)
	default:
		return fmt.Sprintf("%d B", n)
	}
}