package talosrelease

// ReleaseTaskID exports releaseTaskID to the tests.
func ReleaseTaskID(organization, version string) string {
	return releaseTaskID(organization, version)
}
