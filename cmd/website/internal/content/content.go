// Package content reads and writes the content of the website. Like a folder
// collection of Decap CMS, the content is a directory of Markdown and YAML
// files:
//
//	home.md          the introduction on the landing page
//	links.yaml       the profiles and recommended reads on the landing page
//	posts/<slug>.md  the posts of the blog
//
// Markdown files start with YAML front matter between two lines of three
// dashes. A Store provides the files, such as a local directory or a Git
// repository, and saves the changes made in the editor.
package content

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v4"
)

const (
	// HomeFile holds the introduction on the landing page.
	HomeFile = "home.md"
	// LinksFile holds the profiles and recommended reads.
	LinksFile = "links.yaml"
	// PostsDir holds the posts of the blog, one Markdown file per post named
	// after its slug.
	PostsDir = "posts"
	// HomeEntry identifies the home page in changes.
	HomeEntry = "home"
	// LinksEntry identifies the links in changes.
	LinksEntry = "links"

	// DateLayout is the layout of the dates in the front matter.
	DateLayout = "2006-01-02"

	markdownExt = ".md"
	// frontMatterDelimiter opens and closes the front matter.
	frontMatterDelimiter = "---"
	// maxSlugLength bounds slugs, which become file and branch names.
	maxSlugLength = 80
	// wordsPerMinute is the reading speed of the reading time.
	wordsPerMinute = 220
)

var (
	// ErrInvalid is returned for content that cannot be read, such as front
	// matter with a missing title.
	ErrInvalid = errors.New("invalid content")

	slugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
)

// Icons are the icons that profiles may show.
//
//nolint:gochecknoglobals // A fixed set of icons.
var Icons = []string{"github", "linkedin", "talks", "mail", "rss", "link"}

// Date is a calendar day in the front matter, such as 2026-12-15.
type Date struct {
	time.Time
}

// ParseDate parses a date in DateLayout or RFC 3339.
func ParseDate(value string) (Date, error) {
	value = strings.TrimSpace(value)

	for _, layout := range []string{DateLayout, time.RFC3339} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return Date{Time: parsed}, nil
		}
	}

	return Date{}, fmt.Errorf("%w: date %q is not in the format YYYY-MM-DD", ErrInvalid, value)
}

// String formats the date in DateLayout.
func (d Date) String() string {
	return d.Format(DateLayout)
}

// MarshalYAML writes the date in DateLayout as a timestamp, which is not
// quoted, like the dates written by Decap CMS.
func (d Date) MarshalYAML() (any, error) {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!timestamp", Value: d.String()}, nil
}

// UnmarshalYAML reads a date in DateLayout or RFC 3339.
func (d *Date) UnmarshalYAML(node *yaml.Node) error {
	parsed, err := ParseDate(node.Value)
	if err != nil {
		return err
	}

	*d = parsed

	return nil
}

// HomeMeta is the front matter of the home page.
type HomeMeta struct {
	// Name is the name of the owner of the website.
	Name string `yaml:"name"`
	// Role is the job title shown under the name.
	Role string `yaml:"role"`
	// Description describes the website to search engines.
	Description string `yaml:"description,omitempty"`
	// Avatar is the URL of the portrait.
	Avatar string `yaml:"avatar,omitempty"`
	// AvatarAlt describes the portrait.
	AvatarAlt string `yaml:"avatarAlt,omitempty"`
	// Skills are shown as hashtags.
	Skills []string `yaml:"skills,omitempty"`
}

// Home is the introduction on the landing page.
type Home struct {
	HomeMeta

	// Body is the introduction in Markdown.
	Body string
	// HTML is the rendered body.
	HTML string
}

// PostMeta is the front matter of a post.
type PostMeta struct {
	Title string `yaml:"title"`
	// Date is the day the post was published.
	Date Date `yaml:"date"`
	// Description summarizes the post in the list of posts and the feed.
	Description string   `yaml:"description,omitempty"`
	Tags        []string `yaml:"tags,omitempty"`
	// Draft posts are only shown in the editor.
	Draft bool `yaml:"draft,omitempty"`
}

// Post is a post of the blog.
type Post struct {
	PostMeta

	// Slug names the post in its URL and file name.
	Slug string
	// Body is the post in Markdown.
	Body string
	// HTML is the rendered body.
	HTML string
	// ReadingTime is the estimated time to read the post, in minutes.
	ReadingTime int
}

// Links are the links on the landing page.
type Links struct {
	// Profiles are shown as icons next to the introduction.
	Profiles []Profile `yaml:"profiles"`
	// References are recommended reads, shown as cards.
	References []Reference `yaml:"references"`
}

// Profile is a profile of the owner on another website.
type Profile struct {
	Name string `yaml:"name"`
	URL  string `yaml:"url"`
	// Icon is one of Icons, link by default.
	Icon string `yaml:"icon,omitempty"`
}

// Reference is a recommended read.
type Reference struct {
	Title       string `yaml:"title"`
	URL         string `yaml:"url"`
	Description string `yaml:"description,omitempty"`
}

// PostFile returns the path of the file of the post with the slug.
func PostFile(slug string) string {
	return path.Join(PostsDir, slug+markdownExt)
}

// PostEntry returns the entry of the post with the slug in changes.
func PostEntry(slug string) string {
	return path.Join(PostsDir, slug)
}

// ValidSlug reports whether slug may name a post: lowercase letters and
// digits, separated by single dashes.
func ValidSlug(slug string) bool {
	return len(slug) <= maxSlugLength && slugPattern.MatchString(slug)
}

// Slugify derives a slug from a title, such as hello-world from "Hello,
// World!". Letters outside of ASCII are dropped.
func Slugify(title string) string {
	var builder strings.Builder

	dash := false

	for _, char := range strings.ToLower(title) {
		switch {
		case char < unicode.MaxASCII && (unicode.IsLetter(char) || unicode.IsDigit(char)):
			if dash && builder.Len() > 0 {
				builder.WriteByte('-')
			}

			builder.WriteRune(char)

			dash = false
		default:
			dash = true
		}

		if builder.Len() >= maxSlugLength {
			break
		}
	}

	return strings.Trim(builder.String()[:min(builder.Len(), maxSlugLength)], "-")
}

// ParseHome reads the home page.
func ParseHome(data []byte) (Home, error) {
	var home Home

	body, err := parseFrontMatter(data, &home.HomeMeta)
	if err != nil {
		return Home{}, err
	}

	if strings.TrimSpace(home.Name) == "" {
		return Home{}, fmt.Errorf("%w: name is required", ErrInvalid)
	}

	if home.Avatar != "" && !validURL(home.Avatar) {
		return Home{}, fmt.Errorf("%w: avatar %q is not an http or https URL", ErrInvalid, home.Avatar)
	}

	home.Body = body

	return home, nil
}

// ParsePost reads the post with the slug.
func ParsePost(slug string, data []byte) (Post, error) {
	if !ValidSlug(slug) {
		return Post{}, fmt.Errorf("%w: slug %q may only contain lowercase letters, digits and dashes", ErrInvalid, slug)
	}

	post := Post{Slug: slug}

	body, err := parseFrontMatter(data, &post.PostMeta)
	if err != nil {
		return Post{}, err
	}

	err = post.Validate()
	if err != nil {
		return Post{}, err
	}

	post.Body = body
	post.ReadingTime = readingTime(body)

	return post, nil
}

// Validate checks the front matter of a post.
func (m PostMeta) Validate() error {
	if strings.TrimSpace(m.Title) == "" {
		return fmt.Errorf("%w: title is required", ErrInvalid)
	}

	if m.Date.IsZero() {
		return fmt.Errorf("%w: date is required", ErrInvalid)
	}

	return nil
}

// ParseLinks reads the links. Unknown fields are rejected, so that typos do
// not silently hide links.
func ParseLinks(data []byte) (Links, error) {
	var links Links

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	err := decoder.Decode(&links)
	if err != nil && !errors.Is(err, io.EOF) {
		return Links{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	err = links.validate()
	if err != nil {
		return Links{}, err
	}

	return links, nil
}

// validate checks that every link has a name and a URL that is safe to link.
func (l Links) validate() error {
	for index, profile := range l.Profiles {
		if profile.Name == "" || !validURL(profile.URL) {
			return fmt.Errorf("%w: profile %d needs a name and an http, https or mailto URL",
				ErrInvalid, index+1)
		}

		if profile.Icon != "" && !slices.Contains(Icons, profile.Icon) {
			return fmt.Errorf("%w: icon %q of profile %s is not one of %s",
				ErrInvalid, profile.Icon, profile.Name, strings.Join(Icons, ", "))
		}
	}

	for index, reference := range l.References {
		if reference.Title == "" || !validURL(reference.URL) {
			return fmt.Errorf("%w: reference %d needs a title and an http, https or mailto URL",
				ErrInvalid, index+1)
		}
	}

	return nil
}

// EncodeMarkdown writes front matter and a Markdown body into one file.
func EncodeMarkdown(meta any, body string) ([]byte, error) {
	var buffer bytes.Buffer

	buffer.WriteString(frontMatterDelimiter + "\n")

	encoder := yaml.NewEncoder(&buffer)
	encoder.SetIndent(2) //nolint:mnd // The indentation of the files.

	err := encoder.Encode(meta)
	if err != nil {
		return nil, fmt.Errorf("failed to encode front matter: %w", err)
	}

	err = encoder.Close()
	if err != nil {
		return nil, fmt.Errorf("failed to encode front matter: %w", err)
	}

	buffer.WriteString(frontMatterDelimiter + "\n\n")
	buffer.WriteString(normalizeBody(body))

	return buffer.Bytes(), nil
}

// parseFrontMatter decodes the front matter of data into meta and returns
// the body after it.
func parseFrontMatter(data []byte, meta any) (string, error) {
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))

	rest, ok := bytes.CutPrefix(data, []byte(frontMatterDelimiter+"\n"))
	if !ok {
		return "", fmt.Errorf("%w: missing front matter", ErrInvalid)
	}

	var frontMatter, body []byte

	switch {
	case bytes.HasPrefix(rest, []byte(frontMatterDelimiter+"\n")):
		body = rest[len(frontMatterDelimiter)+1:]
	case string(rest) == frontMatterDelimiter:
	default:
		closing := []byte("\n---\n")

		var found bool

		frontMatter, body, found = bytes.Cut(rest, closing)
		if !found {
			frontMatter, found = bytes.CutSuffix(rest, []byte("\n---"))
			if !found {
				return "", fmt.Errorf("%w: front matter is not closed with ---", ErrInvalid)
			}
		}
	}

	err := yaml.Unmarshal(frontMatter, meta)
	if err != nil {
		return "", fmt.Errorf("%w: front matter: %w", ErrInvalid, err)
	}

	return normalizeBody(string(body)), nil
}

// normalizeBody trims blank lines around a body and ends it with a newline.
func normalizeBody(body string) string {
	body = strings.Trim(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if body == "" {
		return ""
	}

	return body + "\n"
}

// readingTime estimates the minutes it takes to read body, at least one.
func readingTime(body string) int {
	return max(1, (len(strings.Fields(body))+wordsPerMinute-1)/wordsPerMinute)
}

// validURL reports whether value is an absolute http, https or mailto URL.
func validURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil {
		return false
	}

	switch parsed.Scheme {
	case "http", "https":
		return parsed.Host != ""
	case "mailto":
		return parsed.Opaque != ""
	default:
		return false
	}
}
