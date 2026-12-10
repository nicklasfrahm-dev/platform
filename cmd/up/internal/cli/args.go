package cli

// FirstArg returns the first argument, or "" without one.
func FirstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}

	return args[0]
}
