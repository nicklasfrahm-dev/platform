// Package web serves the website and its editor. The public pages are
// rendered from the content on every request, which is parsed once per
// revision. The editor at /admin/ is not linked from the website and
// requires signing in.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/a-h/templ"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web/views"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

const (
	// AdminPath is the root of the editor, which AdminHandler serves.
	AdminPath = views.AdminPath
	// CookiePrefix prefixes the cookies of the sign in, which keeps them apart
	// from those of up, as both may run on localhost during development.
	CookiePrefix = "website_"

	// latestPosts is the number of posts on the landing page.
	latestPosts = 3

	vendorDir       = "vendor/"
	cacheVendor     = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"
	etagLength      = 16
)

var errInvalidBaseURL = errors.New("invalid base URL")

// staticFiles are served at /static/. The fonts and htmx are copied from up
// (pkg/ui/static), see pkg/ui/static.go for their origin and checksums.
// life.js is copied from up, too, but tuned to be calmer.
//
//go:embed static
var staticFiles embed.FS

// Paths are the routes of the sign in of the editor.
//
//nolint:gochecknoglobals // A fixed set of routes.
var Paths = auth.Paths{
	Login:  views.AdminLoginPath,
	Logout: views.AdminLogoutPath,
	Home:   views.AdminSigninPath,
	Target: views.AdminPath,
}

// PublicAdminRoutes are the routes of the editor that do not require signing
// in, as ServeMux patterns.
//
//nolint:gochecknoglobals // A fixed set of routes.
var PublicAdminRoutes = []string{"GET " + views.AdminSigninPath}

// Server serves the website and the editor.
type Server struct {
	content *content.Service
	logger  *slog.Logger
	baseURL string
	brand   string
	now     func() time.Time
}

// New creates a server for the content. baseURL is the public URL of the
// website, such as https://nicklasfrahm.dev, whose host names the website.
func New(service *content.Service, baseURL string, logger *slog.Logger) (*Server, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("%w %q: %w", errInvalidBaseURL, baseURL, err)
	}

	if parsed.Host == "" {
		return nil, fmt.Errorf("%w %q: missing host", errInvalidBaseURL, baseURL)
	}

	return &Server{
		content: service,
		logger:  logger,
		baseURL: strings.TrimSuffix(baseURL, "/"),
		brand:   parsed.Host,
		now:     time.Now,
	}, nil
}

// Register registers the public pages, the static files and the probes on
// mux. Every other path is answered with the page for missing pages.
func (s *Server) Register(mux *http.ServeMux) error {
	static, err := s.staticHandler()
	if err != nil {
		return err
	}

	mux.Handle("GET "+views.StaticPath, http.StripPrefix(views.StaticPath, static))
	mux.Handle("GET /favicon.ico", http.RedirectHandler(views.StaticPath+"favicon.svg", http.StatusMovedPermanently))
	mux.HandleFunc("GET /{$}", s.home)
	mux.Handle("GET /blog", http.RedirectHandler(views.BlogPath, http.StatusMovedPermanently))
	mux.HandleFunc("GET "+views.BlogPath+"{$}", s.blog)
	mux.HandleFunc("GET "+views.BlogPath+"tags/{tag}", s.blog)
	mux.HandleFunc("GET "+views.BlogPath+"{slug}", s.post)
	mux.HandleFunc("GET "+views.FeedPath, s.feed)
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(writer http.ResponseWriter, _ *http.Request) {
		if !s.content.Store().Ready() {
			writer.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		writer.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", s.notFound)

	return nil
}

func (s *Server) chrome(site *content.Site) views.Chrome {
	return views.Chrome{BaseURL: s.baseURL, Brand: s.brand, Owner: site.Home.Name, Year: s.now().Year()}
}

// render writes a component with a status.
func (s *Server) render(writer http.ResponseWriter, req *http.Request, status int, component templ.Component) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(status)

	err := component.Render(req.Context(), writer)
	if err != nil {
		s.logger.ErrorContext(req.Context(), "Failed to render page", slog.Any("error", err))
	}
}

// site returns the content, or answers that the website is unavailable.
func (s *Server) site(writer http.ResponseWriter, req *http.Request) (*content.Site, bool) {
	site, err := s.content.Site(req.Context())
	if err != nil {
		s.logger.ErrorContext(req.Context(), "Failed to load content", slog.Any("error", err))
		s.render(writer, req, http.StatusServiceUnavailable, views.ErrorPage(http.StatusServiceUnavailable,
			"Unavailable", "The content of the website cannot be loaded right now. Try again in a minute.", "Oh dear"))

		return nil, false
	}

	return site, true
}

// staticHandler serves the static files with caching headers, like up:
// vendored files are cached for good, all others are revalidated by an ETag
// of their content. The stylesheet of highlighted code is generated.
func (s *Server) staticHandler() (http.Handler, error) {
	files, err := fs.Sub(staticFiles, "static")
	if err != nil {
		return nil, fmt.Errorf("failed to open static files: %w", err)
	}

	highlight, err := content.HighlightCSS()
	if err != nil {
		return nil, fmt.Errorf("failed to generate highlighting: %w", err)
	}

	etags := make(map[string]string)

	err = fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}

		data, err := fs.ReadFile(files, name)
		if err != nil {
			return fmt.Errorf("failed to read %s: %w", name, err)
		}

		etags[name] = etag(data)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to hash static files: %w", err)
	}

	highlightName := strings.TrimPrefix(views.HighlightPath, views.StaticPath)
	highlightETag := etag(highlight)
	server := http.FileServerFS(files)

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(req.URL.Path, "/")

		if name == highlightName {
			writer.Header().Set("Cache-Control", cacheRevalidate)
			writer.Header().Set("ETag", highlightETag)
			http.ServeContent(writer, req, name, time.Time{}, strings.NewReader(string(highlight)))

			return
		}

		if tag, ok := etags[name]; ok {
			cache := cacheRevalidate
			if strings.HasPrefix(name, vendorDir) {
				cache = cacheVendor
			}

			writer.Header().Set("Cache-Control", cache)
			writer.Header().Set("ETag", tag)
		}

		server.ServeHTTP(writer, req)
	}), nil
}

// etag returns a strong ETag of data.
func etag(data []byte) string {
	sum := sha256.Sum256(data)

	return `"` + hex.EncodeToString(sum[:])[:etagLength] + `"`
}

// Warm loads the content ahead of the first request, if the store needs it.
func Warm(ctx context.Context, store content.Store, logger *slog.Logger) {
	warmer, ok := store.(interface {
		Warm(ctx context.Context) error
	})
	if !ok {
		return
	}

	err := warmer.Warm(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "Failed to pre-warm content", slog.Any("error", err))
	}
}
