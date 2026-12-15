# website

`website` serves [nicklasfrahm.dev](https://nicklasfrahm.dev): a landing page,
a technical blog with an [Atom feed](https://nicklasfrahm.dev/feed.xml) and an
editor for both. It replaces the SvelteKit app of
[nicklasfrahm/website](https://github.com/nicklasfrahm/website) and is built
like [`up`](../up/README.md): Go, [templ](https://templ.guide) and
[htmx](https://htmx.org), with the same colors, fonts and Game of Life board.

## Content

The content lives in [`content/`](content/) as Markdown and YAML files, laid
out like a folder collection of [Decap CMS](https://decapcms.org):

| File              | Content                                                         |
| ----------------- | --------------------------------------------------------------- |
| `home.md`         | The introduction on the landing page, with name, role, skills.  |
| `links.yaml`      | The profiles next to the introduction and the recommended reads. |
| `posts/<slug>.md` | The posts of the blog, whose slug is their URL.                 |

Markdown files start with YAML front matter:

```markdown
---
title: Rebuilding this website in Go
date: 2026-12-15
description: Shown in the list of posts, the feed and search results.
tags: [go, htmx]
draft: true
---

The post in GitHub Flavored Markdown, with footnotes and highlighted code.
```

Drafts are only shown in the editor. Raw HTML in Markdown is left out. Files
that cannot be read are left out of the website and listed in the editor; the
tests of the website fail for them, too.

## Editor

The editor is served at `/admin/`, which the website does not link to. It
requires signing in with Dex, like `up`, as a member of one of
`WEBSITE_OIDC_ALLOWED_GROUPS`. It edits posts, the home page and the links,
with a live preview of the Markdown. <kbd>Ctrl</kbd>+<kbd>S</kbd> saves.

Where changes go depends on the content store, which
`WEBSITE_CONTENT_STORE` selects:

- `dir` reads and writes a directory, `cmd/website/content` of the checkout
  by default. Changes are published right away. This is the default for
  local development.
- `github` reads the content from a branch of a GitHub repository, which is
  fetched into memory and revalidated every minute. Changes are proposed as
  pull requests from `website/content/<entry>` branches, one per post, so
  that branch protection and reviews apply. Saving an entry again adds to its
  pull request. Merging it publishes the change. Without a GitHub App, the
  content is read anonymously and cannot be changed. The image uses this
  store.

## Development

Run the website with hot reload from the root of the repository, which serves
it at <http://localhost:8080>:

```bash
make watch/website
```

Signing in to the editor needs a client `website` in Dex that allows the
redirect URL `http://localhost:8080/admin/`.

## Configuration

| Variable                              | Description                                                   | Default                                           |
| ------------------------------------- | ------------------------------------------------------------- | ------------------------------------------------- |
| `WEBSITE_ADDR`                        | Address to listen on.                                         | `:8080`                                           |
| `WEBSITE_URL`                         | Public URL, which names the website in its header and feed.   | `https://nicklasfrahm.dev`                        |
| `WEBSITE_LOG_LEVEL`                   | Minimum level of logs.                                        | `info`                                            |
| `WEBSITE_CONTENT_STORE`               | Content store, `dir` or `github`.                             | `dir`, `github` in the image                      |
| `WEBSITE_CONTENT_DIR`                 | Directory of the `dir` store.                                 | `cmd/website/content`                             |
| `WEBSITE_GIT_URL`                     | Repository of the `github` store.                             | `https://github.com/nicklasfrahm-dev/platform.git` |
| `WEBSITE_GIT_BRANCH`                  | Branch with the published content.                            | `main`                                            |
| `WEBSITE_GIT_PATH`                    | Content directory in the repository.                          | `cmd/website/content`                             |
| `WEBSITE_GIT_MAX_AGE`                 | How long the content is served before it is revalidated.      | `1m`                                              |
| `WEBSITE_GITHUB_APP_ID`               | ID of the GitHub App that proposes changes.                   |                                                   |
| `WEBSITE_GITHUB_APP_INSTALLATION_ID`  | ID of its installation.                                       |                                                   |
| `WEBSITE_GITHUB_APP_PRIVATE_KEY`      | Its private key, or `WEBSITE_GITHUB_APP_PRIVATE_KEY_FILE`.    |                                                   |
| `WEBSITE_GITHUB_API_URL`              | Base URL of the GitHub API.                                   | `https://api.github.com`                          |
| `WEBSITE_OIDC_ISSUER_URL`             | Issuer of the sign in.                                        | `https://auth.nicklasfrahm.dev`                   |
| `WEBSITE_OIDC_CLIENT_ID`              | Client of the website at the issuer.                          | `website`                                         |
| `WEBSITE_OIDC_REDIRECT_URL`           | Redirect URL of the sign in, which must end in `/admin/`.     | `http://localhost:8080/admin/`                    |
| `WEBSITE_OIDC_ALLOWED_GROUPS`         | Comma-separated groups that may edit, anyone if empty.        |                                                   |

The website is served even while the issuer is unavailable; the editor then
answers with `503 Service Unavailable` until the issuer is discovered. Tracing
is configured with the standard `OTEL_*` variables, like `up`.
