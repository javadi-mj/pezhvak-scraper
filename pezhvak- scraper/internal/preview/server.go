package preview

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var mimeInitOnce sync.Once

// registerStandardWebMIMEs guarantees modern frontend MIME types work reliably on Windows
// regardless of local Windows Registry entries.
func registerStandardWebMIMEs() {
	mimeInitOnce.Do(func() {
		types := map[string]string{
			".html":  "text/html; charset=utf-8",
			".htm":   "text/html; charset=utf-8",
			".css":   "text/css; charset=utf-8",
			".js":    "application/javascript; charset=utf-8",
			".mjs":   "application/javascript; charset=utf-8",
			".json":  "application/json; charset=utf-8",
			".svg":   "image/svg+xml",
			".png":   "image/png",
			".jpg":   "image/jpeg",
			".jpeg":  "image/jpeg",
			".gif":   "image/gif",
			".webp":  "image/webp",
			".avif":  "image/avif",
			".ico":   "image/x-icon",
			".woff2": "font/woff2",
			".woff":  "font/woff",
			".ttf":   "font/ttf",
			".otf":   "font/otf",
			".eot":   "application/vnd.ms-fontobject",
		}
		for ext, typ := range types {
			_ = mime.AddExtensionType(ext, typ)
		}
	})
}

// Server manages an embedded localhost-only HTTP static file server for previewing unpacked projects.
type Server struct {
	mu       sync.Mutex
	httpSrv  *http.Server
	listener net.Listener
	baseURL  string
	rootDir  string
}

// NewServer creates a new preview server instance.
func NewServer() *Server {
	registerStandardWebMIMEs()
	return &Server{}
}

// Start binds to 127.0.0.1:0 (random free port) and serves dir.
// If another project is already being served, it cleanly shuts down the previous server first.
func (s *Server) Start(dir string) (string, error) {
	absDir, err := filepath.Abs(strings.TrimSpace(dir))
	if err != nil {
		return "", fmt.Errorf("resolve preview directory: %w", err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return "", fmt.Errorf("preview directory not accessible: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("preview path is not a directory: %s", absDir)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// If already serving this exact directory, reuse the running server.
	if s.httpSrv != nil && s.rootDir == absDir && s.baseURL != "" {
		return s.baseURL, nil
	}

	// Gracefully stop any existing preview server before binding a fresh port.
	s.stopLocked()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("bind local preview port: %w", err)
	}

	fileServer := http.FileServer(http.Dir(absDir))
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Prevent browser caching so freshly unpacked projects always render immediately.
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")

		ext := strings.ToLower(filepath.Ext(r.URL.Path))
		if ext != "" {
			if ct := mime.TypeByExtension(ext); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
		}

		fileServer.ServeHTTP(w, r)
	})

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	addr := ln.Addr().String()
	baseURL := "http://" + addr

	s.httpSrv = srv
	s.listener = ln
	s.rootDir = absDir
	s.baseURL = baseURL

	go func(server *http.Server, listener net.Listener) {
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.mu.Lock()
			if s.httpSrv == server {
				s.httpSrv = nil
				s.listener = nil
				s.baseURL = ""
				s.rootDir = ""
			}
			s.mu.Unlock()
		}
	}(srv, ln)

	return baseURL, nil
}

// Stop gracefully shuts down the active preview HTTP server if running.
func (s *Server) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopLocked()
}

func (s *Server) stopLocked() error {
	if s.httpSrv == nil {
		return nil
	}
	srv := s.httpSrv
	ln := s.listener
	s.httpSrv = nil
	s.listener = nil
	s.baseURL = ""
	s.rootDir = ""

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := srv.Shutdown(ctx)
	if err != nil {
		_ = srv.Close()
		if ln != nil {
			_ = ln.Close()
		}
		return err
	}
	return nil
}

// URL returns the active base URL (e.g. "http://127.0.0.1:54321") or empty string if stopped.
func (s *Server) URL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseURL
}

// PageURL builds a full preview URL for a relative HTML filename inside the served project.
func (s *Server) PageURL(pageFile string) string {
	s.mu.Lock()
	base := s.baseURL
	s.mu.Unlock()

	if base == "" {
		return ""
	}
	clean := strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(pageFile)), "/")
	if clean == "" {
		return base + "/"
	}
	segments := strings.Split(clean, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}
	return base + "/" + strings.Join(segments, "/")
}

// CurrentDir returns the directory currently being served, or empty string if stopped.
func (s *Server) CurrentDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rootDir
}

// IsRunning reports whether the preview server is currently active.
func (s *Server) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.httpSrv != nil
}