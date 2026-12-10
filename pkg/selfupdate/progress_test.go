package selfupdate_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/selfupdate"
)

const mebibyte = 1 << 20

// clock is a fake clock that only advances when told to.
type clock struct {
	now time.Time
}

func (c *clock) Now() time.Time {
	return c.now
}

// chunk is a write to a progress bar after some time.
type chunk struct {
	after time.Duration
	size  int
}

// bar returns a drawn bar with filled cells.
func bar(filled int) string {
	if filled == 30 {
		return "[" + strings.Repeat("=", filled) + "]"
	}

	return "[" + strings.Repeat("=", filled) + ">" + strings.Repeat(" ", 30-filled-1) + "]"
}

func TestProgressBar(t *testing.T) {
	t.Parallel()

	second := chunk{after: time.Second, size: mebibyte}

	tests := []struct {
		name      string
		total     int64
		chunks    []chunk
		wantLines []string
	}{
		{
			name:   "steady transfer",
			total:  4 * mebibyte,
			chunks: []chunk{second, second, second, second},
			wantLines: []string{
				bar(7) + "  25%  1.0/4.0 MiB  1.0 MiB/s  ETA 3s\x1b[K",
				bar(15) + "  50%  2.0/4.0 MiB  1.0 MiB/s  ETA 2s\x1b[K",
				bar(22) + "  75%  3.0/4.0 MiB  1.0 MiB/s  ETA 1s\x1b[K",
				bar(30) + " 100%  4.0/4.0 MiB  1.0 MiB/s  ETA 0s\x1b[K\n",
			},
		},
		{
			name:   "unknown speed",
			total:  4 * mebibyte,
			chunks: []chunk{{after: 0, size: mebibyte}},
			wantLines: []string{
				bar(7) + "  25%  1.0/4.0 MiB  0.0 MiB/s  ETA --\x1b[K\n",
			},
		},
		{
			// The second chunk is within the redraw interval and the
			// percentage does not change, so only the third one redraws.
			name:  "outdated bar",
			total: 100 * mebibyte,
			chunks: []chunk{
				{after: time.Second, size: mebibyte},
				{after: 100 * time.Millisecond, size: mebibyte / 4},
				{after: 150 * time.Millisecond, size: mebibyte / 4},
			},
			wantLines: []string{
				bar(0) + "   1%  1.0/100.0 MiB  1.0 MiB/s  ETA 1m39s\x1b[K",
				bar(0) + "   1%  1.5/100.0 MiB  1.2 MiB/s  ETA 1m22s\x1b[K\n",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			want := "\r" + strings.Join(test.wantLines, "\r")
			if got := transfer(t, test.total, test.chunks); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

// transfer writes the chunks to a progress bar of a transfer of total bytes
// and returns what it drew.
func transfer(t *testing.T, total int64, chunks []chunk) string {
	t.Helper()

	var out bytes.Buffer

	fake := &clock{now: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)}
	progress := selfupdate.NewProgressBarWithClock(&out, total, fake.Now)

	for _, chunk := range chunks {
		fake.now = fake.now.Add(chunk.after)

		_, err := progress.Write(make([]byte, chunk.size))
		if err != nil {
			t.Fatal(err)
		}
	}

	progress.Finish()

	return out.String()
}
