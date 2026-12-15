---
title: Rebuilding this website in Go
date: 2026-12-15
description: How this website moved from SvelteKit on GitHub Pages to a Go service with templ, htmx and a Git-backed editor.
tags:
  - go
  - htmx
  - gitops
draft: true
---

This website used to be a SvelteKit app on GitHub Pages. It now runs as a Go
service in the same monorepo as the rest of my platform, built with the same
stack as `up`, its control plane: [templ](https://templ.guide) for the HTML and
[htmx](https://htmx.org) for the little interactivity it needs.

## Content as files

Everything you read here is Markdown or YAML in the repository:

```text
cmd/website/content/
├── home.md       # the introduction on the landing page
├── links.yaml    # profiles and recommended reads
└── posts/        # one Markdown file per post
```

Posts start with front matter, just like a folder collection of Decap CMS:

```yaml
title: Rebuilding this website in Go
date: 2026-12-15
tags: [go, htmx, gitops]
draft: true
```

## Editing through pull requests

The editor signs in with Dex. Saving a post does not write to `main`, which
is protected, but opens a pull request with the change. Once it is merged, the
website picks up the new commit within a minute.
