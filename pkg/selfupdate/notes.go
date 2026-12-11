package selfupdate

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

// Notes are the changes of one or more releases, categorized like the
// release notes of semantic-release.
type Notes struct {
	// Features are the new features.
	Features []Change
	// Fixes are the bug fixes.
	Fixes []Change
}

// Empty reports whether the notes contain no changes.
func (n Notes) Empty() bool {
	return len(n.Features) == 0 && len(n.Fixes) == 0
}

// Scoped returns the changes of the notes with the given scope, such as up.
func (n Notes) Scoped(scope string) Notes {
	outOfScope := func(change Change) bool { return change.Scope != scope }

	return Notes{
		Features: slices.DeleteFunc(slices.Clone(n.Features), outOfScope),
		Fixes:    slices.DeleteFunc(slices.Clone(n.Fixes), outOfScope),
	}
}

// Change is an entry of the release notes, which is a commit.
type Change struct {
	// Scope is the scope of the commit, such as up. It is empty if the commit
	// has none.
	Scope string
	// Description is the description of the commit in Markdown.
	Description string
	// PullRequest is the reference to the pull request of the commit, such
	// as #541. It is empty if the release notes do not link one.
	PullRequest string
	// PullRequestURL is the web page of the pull request.
	PullRequestURL string
}

// sectionFeatures and sectionFixes are the headings of the sections of the
// release notes of semantic-release that are parsed.
const (
	sectionFeatures = "Features"
	sectionFixes    = "Bug Fixes"
)

// changeScope matches the scope at the start of an entry, such as
// "**up:** ".
var changeScope = regexp.MustCompile(`^\*\*([^*]+):\*\*\s+`)

// changeLink matches a link in parentheses at the end of an entry, such as
// "([#541](https://github.com/owner/repo/issues/541))".
var changeLink = regexp.MustCompile(`\s*\(\[([^\]]+)\]\(([^)]+)\)\)$`)

// ParseNotes parses the features and bug fixes of release notes in the
// Markdown of semantic-release. Other sections and lines are ignored.
func ParseNotes(markdown string) Notes {
	var (
		notes   Notes
		section *[]Change
	)

	for line := range strings.Lines(markdown) {
		line = strings.TrimSpace(line)

		if heading, ok := strings.CutPrefix(line, "#"); ok {
			switch strings.TrimSpace(strings.TrimLeft(heading, "#")) {
			case sectionFeatures:
				section = &notes.Features
			case sectionFixes:
				section = &notes.Fixes
			default:
				section = nil
			}

			continue
		}

		entry, ok := strings.CutPrefix(line, "* ")
		if !ok || section == nil {
			continue
		}

		*section = append(*section, parseChange(entry))
	}

	return notes
}

// parseChange parses an entry of the release notes without its bullet, such
// as "**up:** add secrets ([#541](…)) ([198c6c9](…))".
func parseChange(entry string) Change {
	var change Change

	if match := changeScope.FindStringSubmatch(entry); match != nil {
		change.Scope = match[1]
		entry = entry[len(match[0]):]
	}

	// The links to the pull request and the commit trail the description.
	for {
		match := changeLink.FindStringSubmatchIndex(entry)
		if match == nil {
			break
		}

		text, url := entry[match[2]:match[3]], entry[match[4]:match[5]]
		if strings.HasPrefix(text, "#") {
			change.PullRequest, change.PullRequestURL = text, url
		}

		entry = entry[:match[0]]
	}

	change.Description = strings.TrimSpace(entry)

	return change
}

// NotesSince merges the notes of the releases that are newer than current,
// the highest version first. releases must be sorted like the result of
// Client.Releases. If current is no semantic version, such as dev, only the
// notes of the latest release are returned.
func NotesSince(releases []Release, current string) Notes {
	var notes Notes

	for _, release := range releases {
		if !semver.IsValid(current) {
			return release.Notes
		}

		if !Newer(current, release.Tag) {
			break
		}

		notes.Features = append(notes.Features, release.Notes.Features...)
		notes.Fixes = append(notes.Fixes, release.Notes.Fixes...)
	}

	return notes
}
