package main

import (
	"context"
	"log/slog"
	"unicode"
)

// capitalizingHandler wraps an slog.Handler and capitalizes the first
// letter of every record's message. Messages flowing through the manager's
// logger come from a mix of our own code and libraries (controller-runtime
// among them) that don't agree on a convention; this makes all of them
// consistent without having to audit every call site, ours and theirs.
type capitalizingHandler struct {
	next slog.Handler
}

func (h capitalizingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h capitalizingHandler) Handle(ctx context.Context, record slog.Record) error {
	record.Message = capitalizeFirst(record.Message)

	return h.next.Handle(ctx, record) //nolint:wrapcheck // passthrough to the wrapped handler, nothing new to add
}

func (h capitalizingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return capitalizingHandler{next: h.next.WithAttrs(attrs)}
}

func (h capitalizingHandler) WithGroup(name string) slog.Handler {
	return capitalizingHandler{next: h.next.WithGroup(name)}
}

// capitalizeFirst uppercases s's first rune, leaving the rest untouched.
func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}

	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])

	return string(r)
}
