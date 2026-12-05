package configuration_test

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
)

func TestMemFS(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		readmeFile:                []byte("# platform"),
		chartFile:                 []byte("name: dex"),
		"charts/dex/values.yaml":  []byte(""),
		"deploy/services/a/x.yml": []byte("a: b"),
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}

	err := fstest.TestFS(configuration.NewMemFS(files, time.Unix(0, 0)), names...)
	if err != nil {
		t.Fatal(err)
	}
}

func TestMemFSErrors(t *testing.T) {
	t.Parallel()

	fsys := configuration.NewMemFS(map[string][]byte{"a/b.txt": []byte("b")}, time.Unix(0, 0))

	_, openMissing := fsys.Open("missing")
	_, openInvalid := fsys.Open("../a")
	_, readDirOfFile := fs.ReadDir(fsys, "a/b.txt")

	tests := []struct {
		name string
		err  error
		want error
	}{
		{name: "open missing", err: openMissing, want: fs.ErrNotExist},
		{name: "open invalid", err: openInvalid, want: fs.ErrInvalid},
		{name: "read dir of file", err: readDirOfFile, want: fs.ErrInvalid},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			if !errors.Is(testCase.err, testCase.want) {
				t.Fatalf("got error %v, want %v", testCase.err, testCase.want)
			}
		})
	}
}
