package web

import (
	"encoding/xml"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"time"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web/views"
)

// exclamations start the way home from a missing page, like on the previous
// website.
//
//nolint:gochecknoglobals // A fixed list of words.
var exclamations = []string{"Oh no", "Oops", "Yikes", "Uh oh", "Oh dear", "Whoops", "Oh my", "My oh my"}

// home serves the landing page.
func (s *Server) home(writer http.ResponseWriter, req *http.Request) {
	site, ok := s.site(writer, req)
	if !ok {
		return
	}

	latest := site.Published()
	latest = latest[:min(len(latest), latestPosts)]

	s.render(writer, req, http.StatusOK, views.HomePage(s.chrome(site), site, latest))
}

// blog lists the published posts, or those with the tag of the path.
func (s *Server) blog(writer http.ResponseWriter, req *http.Request) {
	site, ok := s.site(writer, req)
	if !ok {
		return
	}

	published := site.Published()
	tag := req.PathValue("tag")
	posts := published

	if tag != "" {
		posts = site.Tagged(tag)
		if len(posts) == 0 {
			s.notFound(writer, req)

			return
		}
	}

	var tags []string

	for _, post := range published {
		tags = append(tags, post.Tags...)
	}

	slices.Sort(tags)

	s.render(writer, req, http.StatusOK, views.BlogPage(s.chrome(site), posts, slices.Compact(tags), tag))
}

// post serves a published post. Drafts are only shown in the editor.
func (s *Server) post(writer http.ResponseWriter, req *http.Request) {
	site, ok := s.site(writer, req)
	if !ok {
		return
	}

	post, found := site.Post(req.PathValue("slug"))
	if !found || post.Draft {
		s.notFound(writer, req)

		return
	}

	s.render(writer, req, http.StatusOK, views.PostPage(s.chrome(site), post))
}

// notFound answers missing pages.
func (s *Server) notFound(writer http.ResponseWriter, req *http.Request) {
	exclamation := exclamations[rand.IntN(len(exclamations))] //nolint:gosec // Not used for security.

	s.render(writer, req, http.StatusNotFound, views.ErrorPage(http.StatusNotFound,
		"Page not found", "This page does not exist, or it moved somewhere else.", exclamation))
}

// atomFeed is an Atom feed (RFC 4287).
type atomFeed struct {
	XMLName  xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Title    string      `xml:"title"`
	Subtitle string      `xml:"subtitle,omitempty"`
	ID       string      `xml:"id"`
	Updated  string      `xml:"updated"`
	Links    []atomLink  `xml:"link"`
	Author   *atomPerson `xml:"author,omitempty"`
	Entries  []atomEntry `xml:"entry"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

type atomPerson struct {
	Name string `xml:"name"`
}

type atomEntry struct {
	Title      string         `xml:"title"`
	ID         string         `xml:"id"`
	Published  string         `xml:"published"`
	Updated    string         `xml:"updated"`
	Link       atomLink       `xml:"link"`
	Summary    string         `xml:"summary,omitempty"`
	Content    atomContent    `xml:"content"`
	Categories []atomCategory `xml:"category"`
}

type atomContent struct {
	Type string `xml:"type,attr"`
	Body string `xml:",chardata"`
}

type atomCategory struct {
	Term string `xml:"term,attr"`
}

// feed serves the published posts as an Atom feed.
func (s *Server) feed(writer http.ResponseWriter, req *http.Request) {
	site, ok := s.site(writer, req)
	if !ok {
		return
	}

	posts := site.Published()

	updated := time.Unix(0, 0).UTC()
	if len(posts) > 0 {
		updated = posts[0].Date.UTC()
	}

	feed := atomFeed{
		Title:    s.brand,
		Subtitle: views.BlogDescription,
		ID:       s.baseURL + views.BlogPath,
		Updated:  updated.Format(time.RFC3339),
		Links: []atomLink{
			{Href: s.baseURL + views.FeedPath, Rel: "self", Type: "application/atom+xml"},
			{Href: s.baseURL + views.BlogPath, Rel: "alternate", Type: "text/html"},
		},
	}

	if site.Home.Name != "" {
		feed.Author = &atomPerson{Name: site.Home.Name}
	}

	for _, post := range posts {
		link := s.baseURL + string(views.PostURL(post.Slug))
		date := post.Date.UTC().Format(time.RFC3339)
		entry := atomEntry{
			Title:     post.Title,
			ID:        link,
			Published: date,
			Updated:   date,
			Link:      atomLink{Href: link, Rel: "alternate", Type: "text/html"},
			Summary:   post.Description,
			Content:   atomContent{Type: "html", Body: post.HTML},
		}

		for _, tag := range post.Tags {
			entry.Categories = append(entry.Categories, atomCategory{Term: tag})
		}

		feed.Entries = append(feed.Entries, entry)
	}

	writer.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	_, _ = writer.Write([]byte(xml.Header))

	encoder := xml.NewEncoder(writer)
	encoder.Indent("", "  ")

	err := encoder.Encode(feed)
	if err != nil {
		s.logger.ErrorContext(req.Context(), "Failed to write feed", slog.Any("error", err))
	}
}
