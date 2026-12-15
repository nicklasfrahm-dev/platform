// Package views contains the templ components of the website and the editor,
// and the routes they link to. Like the pages of up, they are kept apart
// from the handlers, which render them.
package views

import (
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

//go:generate go tool templ generate

// Routes of the website and the editor.
const (
	BlogPath      = "/blog/"
	FeedPath      = "/feed.xml"
	StaticPath    = "/static/"
	HighlightPath = StaticPath + "highlight.css"

	AdminPath        = "/admin/"
	AdminLoginPath   = AdminPath + "login"
	AdminLogoutPath  = AdminPath + "logout"
	AdminSigninPath  = AdminPath + "signin"
	AdminPostsPath   = AdminPath + "posts/"
	AdminNewPostPath = AdminPostsPath + "new"
	AdminHomePath    = AdminPath + "home"
	AdminLinksPath   = AdminPath + "links"
	AdminPreviewPath = AdminPath + "preview"
)

// Navigation items, which mark the active one.
const (
	NavAbout    = "about"
	NavBlog     = "blog"
	NavOverview = "overview"
	NavPosts    = "posts"
	NavHome     = "home"
	NavLinks    = "links"
)

const (
	// BlogDescription describes the blog.
	BlogDescription = "Notes on platform engineering, Kubernetes, networking and the things I build."

	// storeGitHub is the name of the driver that proposes changes.
	storeGitHub = "github"
	// displayDate is the layout of dates on the pages.
	displayDate = "January 2, 2006"
	// revisionLength is the number of hex digits of revisions in the editor.
	revisionLength = 7
)

// Page describes a public page.
type Page struct {
	// Title is the title of the page, which is empty on the landing page.
	Title       string
	Description string
	// Path is the path of the canonical URL.
	Path string
	// Active is the navigation item of the page.
	Active string
	// Article marks posts.
	Article bool
}

func (p Page) ogType() string {
	if p.Article {
		return "article"
	}

	return "website"
}

// Chrome is what the public pages show around their content.
type Chrome struct {
	BaseURL string
	Brand   string
	// Owner is the name of the owner of the website.
	Owner string
	Year  int
}

// title returns the title of a page in the browser.
func (c Chrome) title(page Page) string {
	switch {
	case page.Title == "" && c.Owner != "":
		return c.Owner + " · " + c.Brand
	case page.Title == "":
		return c.Brand
	default:
		return page.Title + " · " + c.Brand
	}
}

// Crumb is a breadcrumb of a page of the editor.
type Crumb struct {
	Label string
	Href  string
}

// EditorState is the state of a page of the editor beyond its content.
type EditorState struct {
	// Error explains why an action failed.
	Error string
	// Notice confirms what the last action did.
	Notice string
	// Proposal holds the pending changes of the entry, if any.
	Proposal *content.Proposal
	// PendingDelete means that the proposal deletes the entry.
	PendingDelete bool
}

// AdminChrome is what the pages of the editor show around their content.
type AdminChrome struct {
	Brand    string
	Identity auth.Identity
	// Store is the name of the driver of the content store.
	Store    string
	Writable bool
	// Posts is the number of posts.
	Posts int
}

func (a AdminChrome) storeLabel() string {
	switch {
	case !a.Writable:
		return "Read-only"
	case a.Store == storeGitHub:
		return "GitHub · pull requests"
	default:
		return "Local · " + a.Store
	}
}

func (a AdminChrome) storeDescription() string {
	switch {
	case !a.Writable:
		return "Changes cannot be saved."
	case a.Store == storeGitHub:
		return "Changes are proposed as pull requests."
	default:
		return "Changes are published right away."
	}
}

// PostRow is a post in the list of posts.
type PostRow struct {
	Slug  string
	Title string
	Date  string
	Draft bool
	// Published means that the post exists in the published content, even if
	// it is a draft.
	Published bool
	Proposal  *content.Proposal
}

// PostForm is the form of the editor of a post.
type PostForm struct {
	EditorState

	// New means that the post is created.
	New bool
	// Published means that the post exists in the published content.
	Published   bool
	Slug        string
	Title       string
	Date        string
	Description string
	Tags        string
	Draft       bool
	Body        string
}

// Fill sets the fields of the form from a post.
func (f *PostForm) Fill(post content.Post) {
	f.Title = post.Title
	f.Date = post.Date.String()
	f.Description = post.Description
	f.Tags = strings.Join(post.Tags, ", ")
	f.Draft = post.Draft
	f.Body = post.Body
}

// Meta returns the front matter of the form, or an error wrapping
// content.ErrInvalid.
func (f *PostForm) Meta() (content.PostMeta, error) {
	date, err := content.ParseDate(f.Date)
	if err != nil {
		return content.PostMeta{}, err //nolint:wrapcheck // Describes the field for the editor.
	}

	meta := content.PostMeta{
		Title:       strings.TrimSpace(f.Title),
		Date:        date,
		Description: strings.TrimSpace(f.Description),
		Tags:        splitList(strings.ToLower(f.Tags)),
		Draft:       f.Draft,
	}

	return meta, meta.Validate() //nolint:wrapcheck // Describes the field for the editor.
}

func (f *PostForm) pageTitle() string {
	switch {
	case f.Title != "":
		return f.Title
	case f.New:
		return "New post"
	default:
		return f.Slug
	}
}

func (f *PostForm) action() templ.SafeURL {
	if f.New {
		return templ.SafeURL(AdminPostsPath)
	}

	return AdminPostURL(f.Slug)
}

// HomeForm is the form of the editor of the home page.
type HomeForm struct {
	EditorState

	Name        string
	Role        string
	Description string
	Avatar      string
	AvatarAlt   string
	Skills      string
	Body        string
}

// Fill sets the fields of the form from the home page.
func (f *HomeForm) Fill(home content.Home) {
	f.Name = home.Name
	f.Role = home.Role
	f.Description = home.Description
	f.Avatar = home.Avatar
	f.AvatarAlt = home.AvatarAlt
	f.Skills = strings.Join(home.Skills, ", ")
	f.Body = home.Body
}

// Meta returns the front matter of the form.
func (f *HomeForm) Meta() content.HomeMeta {
	return content.HomeMeta{
		Name:        strings.TrimSpace(f.Name),
		Role:        strings.TrimSpace(f.Role),
		Description: strings.TrimSpace(f.Description),
		Avatar:      strings.TrimSpace(f.Avatar),
		AvatarAlt:   strings.TrimSpace(f.AvatarAlt),
		Skills:      splitList(f.Skills),
	}
}

// LinksForm is the form of the editor of the links.
type LinksForm struct {
	EditorState

	YAML string
}

// PostURL returns the path of a post.
func PostURL(slug string) templ.SafeURL {
	return templ.SafeURL(BlogPath + url.PathEscape(slug))
}

// TagURL returns the path of the posts with a tag.
func TagURL(tag string) templ.SafeURL {
	return templ.SafeURL(BlogPath + "tags/" + url.PathEscape(tag))
}

// AdminPostURL returns the path of the editor of a post.
func AdminPostURL(slug string) templ.SafeURL {
	return templ.SafeURL(AdminPostsPath + url.PathEscape(slug))
}

// entryURL returns the path of the editor of an entry.
func entryURL(entry string) templ.SafeURL {
	switch entry {
	case content.HomeEntry:
		return templ.SafeURL(AdminHomePath)
	case content.LinksEntry:
		return templ.SafeURL(AdminLinksPath)
	default:
		return AdminPostURL(path.Base(entry))
	}
}

// blogMeta describes the list of posts.
func blogMeta(tag string) Page {
	if tag == "" {
		return Page{Title: "Blog", Description: BlogDescription, Path: BlogPath, Active: NavBlog}
	}

	return Page{
		Title:       "Posts tagged #" + tag,
		Description: BlogDescription,
		Path:        string(TagURL(tag)),
		Active:      NavBlog,
	}
}

// signInError explains why a sign in failed, or returns an empty string.
func signInError(reason string) string {
	switch reason {
	case auth.ReasonFailed:
		return "The identity provider did not sign you in. Try again or check the logs of the website."
	case auth.ReasonDenied:
		return "Your account is not a member of a group that may edit the website."
	default:
		return ""
	}
}

// formatDate formats a date for readers.
func formatDate(date content.Date) string {
	return date.Format(displayDate)
}

// plural counts things, such as 1 draft or 2 drafts.
func plural(count int, singular string) string {
	if count == 1 {
		return "1 " + singular
	}

	return strconv.Itoa(count) + " " + singular + "s"
}

// shortRevision abbreviates a revision.
func shortRevision(revision string) string {
	return revision[:min(len(revision), revisionLength)]
}

// splitList splits a comma-separated list and drops empty and duplicate
// items.
func splitList(value string) []string {
	var items []string

	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" && !slices.Contains(items, item) {
			items = append(items, item)
		}
	}

	return items
}
