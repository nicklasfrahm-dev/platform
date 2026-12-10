package version

// SetTag sets the injected tag for a test and returns a function that
// restores the previous one.
func SetTag(value string) func() {
	previous := tag
	tag = value

	return func() { tag = previous }
}
