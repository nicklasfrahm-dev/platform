package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/content"
	"github.com/nicklasfrahm-dev/platform/cmd/website/internal/web/views"
	"github.com/nicklasfrahm-dev/platform/pkg/auth"
)

const (
	// maxFormSize bounds the forms of the editor.
	maxFormSize = 1 << 20
	// doneParam tells the editor what the last action did, one of the done*
	// values.
	doneParam          = "done"
	doneSaved          = "saved"
	doneProposed       = "proposed"
	doneDeleted        = "deleted"
	doneProposedDelete = "proposed-deletion"
	// commitScope prefixes the conventional commits of changes. Content
	// changes are chores, so that merging them does not cut a release.
	commitScope = "chore(website): "
)

var (
	// errSave and errReadOnly describe changes that could not be saved for
	// the editor, without the details of the store.
	errSave     = errors.New("the changes could not be saved, see the logs of the website")
	errReadOnly = errors.New("the content is read-only")
)

// AdminHandler returns the editor, which requires signing in with
// authenticator, except for the sign in page. Forms are protected against
// cross-origin requests, and pages are not cached.
func (s *Server) AdminHandler(authenticator *auth.Authenticator) http.Handler {
	mux := s.adminMux()
	authenticator.Register(mux)

	protected := http.NewCrossOriginProtection().Handler(authenticator.Require(mux, PublicAdminRoutes...))

	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("X-Frame-Options", "DENY")
		req.Body = http.MaxBytesReader(writer, req.Body, maxFormSize)

		protected.ServeHTTP(writer, req)
	})
}

// adminMux registers the pages of the editor, which expect the identity of
// the editor in the context of their requests.
func (s *Server) adminMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+views.AdminSigninPath, s.signin)
	mux.HandleFunc("GET "+views.AdminPath+"{$}", s.dashboard)
	mux.HandleFunc("GET "+views.AdminPostsPath+"{$}", s.posts)
	mux.HandleFunc("POST "+views.AdminPostsPath+"{$}", s.createPost)
	mux.HandleFunc("GET "+views.AdminNewPostPath, s.newPost)
	mux.HandleFunc("GET "+views.AdminPostsPath+"{slug}", s.editPost)
	mux.HandleFunc("POST "+views.AdminPostsPath+"{slug}", s.savePost)
	mux.HandleFunc("POST "+views.AdminPostsPath+"{slug}/delete", s.deletePost)
	mux.HandleFunc("GET "+views.AdminHomePath, s.editHome)
	mux.HandleFunc("POST "+views.AdminHomePath, s.saveHome)
	mux.HandleFunc("GET "+views.AdminLinksPath, s.editLinks)
	mux.HandleFunc("POST "+views.AdminLinksPath, s.saveLinks)
	mux.HandleFunc("POST "+views.AdminPreviewPath, s.preview)
	mux.HandleFunc(views.AdminPath, s.notFound)

	return mux
}

// signin asks editors to sign in, unless they are signed in.
func (s *Server) signin(writer http.ResponseWriter, req *http.Request) {
	if _, ok := auth.FromContext(req.Context()); ok {
		http.Redirect(writer, req, views.AdminPath, http.StatusFound)

		return
	}

	s.render(writer, req, http.StatusOK, views.SigninPage(req.URL.Query().Get(auth.ReasonParam)))
}

// adminContent returns the content, the proposals and the chrome of the
// editor, or answers that the content is unavailable. Proposals that cannot
// be listed are reported in the state instead.
func (s *Server) adminContent(
	writer http.ResponseWriter,
	req *http.Request,
) (*content.Site, []content.Proposal, views.AdminChrome, views.EditorState, bool) {
	site, ok := s.site(writer, req)
	if !ok {
		return nil, nil, views.AdminChrome{}, views.EditorState{}, false
	}

	state := views.EditorState{Notice: doneNotice(req.URL.Query().Get(doneParam))}

	proposals, err := s.content.Store().Proposals(req.Context())
	if err != nil {
		s.logger.WarnContext(req.Context(), "Failed to list proposals", slog.Any("error", err))
		state.Error = "The pending changes cannot be listed: " + err.Error()
	}

	identity, _ := auth.FromContext(req.Context())
	store := s.content.Store()

	return site, proposals, views.AdminChrome{
		Brand:    s.brand,
		Identity: identity,
		Store:    store.Name(),
		Writable: store.Writable(),
		Posts:    len(site.Posts),
	}, state, true
}

// doneNotice confirms what the last action did.
func doneNotice(done string) string {
	switch done {
	case doneSaved:
		return "Saved and published."
	case doneProposed:
		return "Proposed. The changes are published once the pull request is merged."
	case doneDeleted:
		return "Deleted the post."
	case doneProposedDelete:
		return "Proposed to delete the post. It is deleted once the pull request is merged."
	default:
		return ""
	}
}

func (s *Server) dashboard(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, state, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	s.render(writer, req, http.StatusOK, views.DashboardPage(chrome, site, proposals, state))
}

func (s *Server) posts(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, state, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	s.render(writer, req, http.StatusOK, views.PostsPage(chrome, postRows(site, proposals), state))
}

// postRows lists the published posts, newest first, after the new posts that
// are pending review.
func postRows(site *content.Site, proposals []content.Proposal) []views.PostRow {
	rows := make([]views.PostRow, 0, len(site.Posts)+len(proposals))

	for _, proposal := range proposals {
		dir, slug := path.Split(proposal.Entry)
		if dir != content.PostsDir+"/" {
			continue
		}

		if _, published := site.Post(slug); !published {
			rows = append(rows, views.PostRow{Slug: slug, Title: slug, Proposal: &proposal})
		}
	}

	for _, post := range site.Posts {
		row := views.PostRow{Slug: post.Slug, Title: post.Title, Date: post.Date.String(), Draft: post.Draft, Published: true}
		if proposal, ok := content.ProposalOf(proposals, content.PostEntry(post.Slug)); ok {
			row.Proposal = &proposal
		}

		rows = append(rows, row)
	}

	return rows
}

func (s *Server) newPost(writer http.ResponseWriter, req *http.Request) {
	_, _, chrome, state, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	form := views.PostForm{EditorState: state, New: true, Date: s.now().Format(content.DateLayout), Draft: true}

	s.render(writer, req, http.StatusOK, views.PostEditorPage(chrome, form, ""))
}

func (s *Server) editPost(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, state, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	form, found := s.loadPost(req.Context(), site, proposals, req.PathValue("slug"))
	if !found {
		s.notFound(writer, req)

		return
	}

	form.Notice = state.Notice
	form.Error = firstError(form.Error, state.Error)

	s.render(writer, req, http.StatusOK, views.PostEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))
}

// loadPost fills the form of a post from its pending changes or, without
// any, from the published content. It reports false if the post exists in
// neither.
func (s *Server) loadPost(
	ctx context.Context,
	site *content.Site,
	proposals []content.Proposal,
	slug string,
) (views.PostForm, bool) {
	post, published := site.Post(slug)
	form := views.PostForm{Slug: slug, Published: published}

	data, state := s.readProposal(ctx, proposals, content.PostEntry(slug), content.PostFile(slug))
	form.EditorState = state

	if data == nil {
		if !published {
			return views.PostForm{}, false
		}

		form.Fill(post)

		return form, true
	}

	pending, err := content.ParsePost(slug, data)
	if err != nil {
		form.Error = "The pending changes cannot be read: " + validationMessage(err)
		form.Body = string(data)

		return form, true
	}

	form.Fill(pending)

	return form, true
}

// readProposal returns a file of the pending changes of an entry, or nil if
// there are none or they delete the file. The state describes the proposal.
func (s *Server) readProposal(
	ctx context.Context,
	proposals []content.Proposal,
	entry string,
	file string,
) ([]byte, views.EditorState) {
	proposal, ok := content.ProposalOf(proposals, entry)
	if !ok {
		return nil, views.EditorState{}
	}

	state := views.EditorState{Proposal: &proposal}

	data, err := s.content.Store().ReadProposal(ctx, proposal, file)

	switch {
	case errors.Is(err, content.ErrNotFound):
		state.PendingDelete = true
	case err != nil:
		s.logger.WarnContext(ctx, "Failed to read proposal", slog.String("entry", entry), slog.Any("error", err))
		state.Error = "The pending changes cannot be read, the published content is shown: " + err.Error()
	}

	return data, state
}

// postFormOf reads the submitted form of a post.
func postFormOf(req *http.Request) views.PostForm {
	return views.PostForm{
		Slug:        strings.TrimSpace(req.PostFormValue("slug")),
		Title:       req.PostFormValue("title"),
		Date:        req.PostFormValue("date"),
		Description: req.PostFormValue("description"),
		Tags:        req.PostFormValue("tags"),
		Draft:       req.PostFormValue("draft") == "true",
		Body:        req.PostFormValue("body"),
	}
}

func (s *Server) createPost(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, _, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	form := postFormOf(req)
	form.New = true

	_, published := site.Post(form.Slug)
	_, proposed := content.ProposalOf(proposals, content.PostEntry(form.Slug))

	switch {
	case !content.ValidSlug(form.Slug):
		form.Error = "The slug may only contain lowercase letters, digits and single dashes."
	case published || proposed:
		form.Error = "A post with the slug " + form.Slug + " already exists."
	}

	s.storePost(writer, req, chrome, form, "add")
}

func (s *Server) savePost(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, _, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	slug := req.PathValue("slug")

	current, found := s.loadPost(req.Context(), site, proposals, slug)
	if !found {
		s.notFound(writer, req)

		return
	}

	form := postFormOf(req)
	form.Slug = slug
	form.Published = current.Published
	form.Proposal = current.Proposal

	s.storePost(writer, req, chrome, form, "update")
}

// storePost validates and saves the form of a post, unless it already holds
// an error. The verb describes the change in its message.
func (s *Server) storePost(
	writer http.ResponseWriter,
	req *http.Request,
	chrome views.AdminChrome,
	form views.PostForm,
	verb string,
) {
	var data []byte

	if form.Error == "" {
		meta, err := form.Meta()
		if err == nil {
			data, err = content.EncodeMarkdown(meta, form.Body)
		}

		if err != nil {
			form.Error = validationMessage(err)
		}
	}

	if form.Error != "" {
		s.render(writer, req, http.StatusUnprocessableEntity,
			views.PostEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))

		return
	}

	proposal, err := s.save(req, content.Change{
		Entry:   content.PostEntry(form.Slug),
		Message: commitScope + verb + " post " + form.Slug,
		Files:   map[string][]byte{content.PostFile(form.Slug): data},
	})
	if err != nil {
		form.Error = err.Error()
		s.render(writer, req, http.StatusInternalServerError,
			views.PostEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))

		return
	}

	redirectDone(writer, req, string(views.AdminPostURL(form.Slug)), proposal, doneSaved, doneProposed)
}

func (s *Server) deletePost(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, _, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	slug := req.PathValue("slug")

	form, found := s.loadPost(req.Context(), site, proposals, slug)
	if !found {
		s.notFound(writer, req)

		return
	}

	proposal, err := s.save(req, content.Change{
		Entry:   content.PostEntry(slug),
		Message: commitScope + "delete post " + slug,
		Files:   map[string][]byte{content.PostFile(slug): nil},
	})
	if err != nil {
		form.Error = err.Error()
		s.render(writer, req, http.StatusInternalServerError,
			views.PostEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))

		return
	}

	redirectDone(writer, req, views.AdminPostsPath, proposal, doneDeleted, doneProposedDelete)
}

func (s *Server) editHome(writer http.ResponseWriter, req *http.Request) {
	site, proposals, chrome, state, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	data, proposalState := s.readProposal(req.Context(), proposals, content.HomeEntry, content.HomeFile)
	form := views.HomeForm{EditorState: proposalState}
	form.Notice = state.Notice
	form.Error = firstError(form.Error, state.Error)
	form.Fill(site.Home)

	if data != nil {
		home, err := content.ParseHome(data)
		if err != nil {
			form.Error = "The pending changes cannot be read: " + validationMessage(err)
		} else {
			form.Fill(home)
		}
	}

	s.render(writer, req, http.StatusOK, views.HomeEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))
}

func (s *Server) saveHome(writer http.ResponseWriter, req *http.Request) {
	_, proposals, chrome, _, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	form := views.HomeForm{
		Name:        req.PostFormValue("name"),
		Role:        req.PostFormValue("role"),
		Description: req.PostFormValue("description"),
		Avatar:      req.PostFormValue("avatar"),
		AvatarAlt:   req.PostFormValue("avatarAlt"),
		Skills:      req.PostFormValue("skills"),
		Body:        req.PostFormValue("body"),
	}

	if proposal, open := content.ProposalOf(proposals, content.HomeEntry); open {
		form.Proposal = &proposal
	}

	data, err := content.EncodeMarkdown(form.Meta(), form.Body)
	if err == nil {
		// The home page is checked like it is read.
		_, err = content.ParseHome(data)
	}

	if err != nil {
		form.Error = validationMessage(err)
		s.render(writer, req, http.StatusUnprocessableEntity,
			views.HomeEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))

		return
	}

	proposal, err := s.save(req, content.Change{
		Entry:   content.HomeEntry,
		Message: commitScope + "update home page",
		Files:   map[string][]byte{content.HomeFile: data},
	})
	if err != nil {
		form.Error = err.Error()
		s.render(writer, req, http.StatusInternalServerError,
			views.HomeEditorPage(chrome, form, s.renderPreview(req.Context(), form.Body)))

		return
	}

	redirectDone(writer, req, views.AdminHomePath, proposal, doneSaved, doneProposed)
}

func (s *Server) editLinks(writer http.ResponseWriter, req *http.Request) {
	_, proposals, chrome, state, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	data, proposalState := s.readProposal(req.Context(), proposals, content.LinksEntry, content.LinksFile)
	form := views.LinksForm{EditorState: proposalState}
	form.Notice = state.Notice
	form.Error = firstError(form.Error, state.Error)

	if data == nil {
		published, err := s.content.ReadFile(req.Context(), content.LinksFile)
		if err != nil && !errors.Is(err, content.ErrNotFound) {
			form.Error = "The links cannot be read: " + err.Error()
		}

		data = published
	}

	form.YAML = string(data)

	s.render(writer, req, http.StatusOK, views.LinksEditorPage(chrome, form))
}

func (s *Server) saveLinks(writer http.ResponseWriter, req *http.Request) {
	_, proposals, chrome, _, ok := s.adminContent(writer, req)
	if !ok {
		return
	}

	form := views.LinksForm{YAML: strings.ReplaceAll(req.PostFormValue("yaml"), "\r\n", "\n")}

	if proposal, open := content.ProposalOf(proposals, content.LinksEntry); open {
		form.Proposal = &proposal
	}

	_, err := content.ParseLinks([]byte(form.YAML))
	if err != nil {
		form.Error = validationMessage(err)
		s.render(writer, req, http.StatusUnprocessableEntity, views.LinksEditorPage(chrome, form))

		return
	}

	proposal, err := s.save(req, content.Change{
		Entry:   content.LinksEntry,
		Message: commitScope + "update links",
		Files:   map[string][]byte{content.LinksFile: []byte(strings.TrimRight(form.YAML, "\n") + "\n")},
	})
	if err != nil {
		form.Error = err.Error()
		s.render(writer, req, http.StatusInternalServerError, views.LinksEditorPage(chrome, form))

		return
	}

	redirectDone(writer, req, views.AdminLinksPath, proposal, doneSaved, doneProposed)
}

// preview renders the Markdown of the editor.
func (s *Server) preview(writer http.ResponseWriter, req *http.Request) {
	s.render(writer, req, http.StatusOK, views.PreviewFragment(s.renderPreview(req.Context(), req.PostFormValue("body"))))
}

// renderPreview renders Markdown for the preview, or explains why it cannot.
func (s *Server) renderPreview(ctx context.Context, body string) string {
	html, err := s.content.Render(body)
	if err != nil {
		s.logger.WarnContext(ctx, "Failed to render preview", slog.Any("error", err))

		return "<p>The preview cannot be rendered.</p>"
	}

	return html
}

// save saves a change as the signed in editor.
func (s *Server) save(req *http.Request, change content.Change) (*content.Proposal, error) {
	if identity, ok := auth.FromContext(req.Context()); ok {
		change.Author = content.Author{Name: identity.Name, Email: identity.Email}
	}

	proposal, err := s.content.Store().Save(req.Context(), change)
	if errors.Is(err, content.ErrReadOnly) {
		return nil, errReadOnly
	}

	if err != nil {
		s.logger.ErrorContext(req.Context(), "Failed to save content",
			slog.String("entry", change.Entry), slog.Any("error", err))

		return nil, errSave
	}

	s.logger.InfoContext(req.Context(), "Saved content",
		slog.String("entry", change.Entry), slog.String("author", change.Author.Email),
		slog.Bool("proposed", proposal != nil))

	return proposal, nil
}

// redirectDone redirects to target after a change, telling it whether the
// change was published or proposed.
func redirectDone(
	writer http.ResponseWriter,
	req *http.Request,
	target string,
	proposal *content.Proposal,
	published, proposed string,
) {
	done := published
	if proposal != nil {
		done = proposed
	}

	http.Redirect(writer, req, target+"?"+url.Values{doneParam: {done}}.Encode(), http.StatusSeeOther)
}

// validationMessage returns the message of a validation error for editors.
func validationMessage(err error) string {
	message := strings.TrimPrefix(err.Error(), content.ErrInvalid.Error()+": ")
	if message == "" {
		return message
	}

	return strings.ToUpper(message[:1]) + message[1:]
}

// firstError returns the first error that is not empty.
func firstError(errs ...string) string {
	index := slices.IndexFunc(errs, func(err string) bool { return err != "" })
	if index < 0 {
		return ""
	}

	return errs[index]
}
