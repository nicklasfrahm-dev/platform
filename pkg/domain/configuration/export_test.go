package configuration

import (
	"io/fs"
	"time"
)

// NewMemFS exposes newMemFS to tests.
func NewMemFS(files map[string][]byte, modTime time.Time) fs.FS {
	return newMemFS(files, modTime)
}

// SetClock replaces the clock of a service.
func SetClock(s *Service, now func() time.Time) {
	s.now = now
}

// SetGitHubAppClock replaces the clock of a GitHub App authenticator.
func SetGitHubAppClock(a *GitHubApp, now func() time.Time) {
	a.now = now
}
