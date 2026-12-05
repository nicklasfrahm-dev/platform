package configuration

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	fileMode = 0o444
	dirMode  = fs.ModeDir | 0o555
)

var errIsDirectory = errors.New("is a directory")

// memFS is an immutable, in-memory file system. It is safe for concurrent use
// because it is never modified after construction.
type memFS struct {
	files map[string][]byte
	infos map[string]fileInfo
	dirs  map[string][]fs.DirEntry
}

// newMemFS builds a file system from a map of slash-separated file paths to
// their content. Directories are derived from the file paths.
func newMemFS(files map[string][]byte, modTime time.Time) *memFS {
	fsys := &memFS{
		files: files,
		infos: map[string]fileInfo{".": {name: ".", mode: dirMode, modTime: modTime}},
		dirs:  map[string][]fs.DirEntry{".": nil},
	}

	for name, data := range files {
		fsys.add(name, fileInfo{name: path.Base(name), size: int64(len(data)), mode: fileMode, modTime: modTime})

		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if _, ok := fsys.infos[dir]; ok {
				break
			}

			fsys.add(dir, fileInfo{name: path.Base(dir), mode: dirMode, modTime: modTime})
		}
	}

	for _, entries := range fsys.dirs {
		slices.SortFunc(entries, func(a, b fs.DirEntry) int {
			return strings.Compare(a.Name(), b.Name())
		})
	}

	return fsys
}

// Open implements fs.FS.
func (m *memFS) Open(name string) (fs.File, error) {
	info, err := m.stat("open", name)
	if err != nil {
		return nil, err
	}

	if info.IsDir() {
		return &openDir{info: info, entries: m.dirs[name]}, nil
	}

	return &openFile{info: info, reader: bytes.NewReader(m.files[name])}, nil
}

// ReadFile implements fs.ReadFileFS.
func (m *memFS) ReadFile(name string) ([]byte, error) {
	info, err := m.stat("read", name)
	if err != nil {
		return nil, err
	}

	if info.IsDir() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: errIsDirectory}
	}

	return bytes.Clone(m.files[name]), nil
}

// ReadDir implements fs.ReadDirFS.
func (m *memFS) ReadDir(name string) ([]fs.DirEntry, error) {
	info, err := m.stat("readdir", name)
	if err != nil {
		return nil, err
	}

	if !info.IsDir() {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}

	return slices.Clone(m.dirs[name]), nil
}

// Stat implements fs.StatFS.
func (m *memFS) Stat(name string) (fs.FileInfo, error) {
	return m.stat("stat", name)
}

func (m *memFS) add(name string, info fileInfo) {
	m.infos[name] = info
	parent := path.Dir(name)
	m.dirs[parent] = append(m.dirs[parent], info)
}

func (m *memFS) stat(operation, name string) (fileInfo, error) {
	if !fs.ValidPath(name) {
		return fileInfo{}, &fs.PathError{Op: operation, Path: name, Err: fs.ErrInvalid}
	}

	info, ok := m.infos[name]
	if !ok {
		return fileInfo{}, &fs.PathError{Op: operation, Path: name, Err: fs.ErrNotExist}
	}

	return info, nil
}

// fileInfo implements fs.FileInfo and fs.DirEntry.
type fileInfo struct {
	name    string
	size    int64
	mode    fs.FileMode
	modTime time.Time
}

func (i fileInfo) Name() string               { return i.name }
func (i fileInfo) Size() int64                { return i.size }
func (i fileInfo) Mode() fs.FileMode          { return i.mode }
func (i fileInfo) ModTime() time.Time         { return i.modTime }
func (i fileInfo) IsDir() bool                { return i.mode.IsDir() }
func (i fileInfo) Sys() any                   { return nil }
func (i fileInfo) Type() fs.FileMode          { return i.mode.Type() }
func (i fileInfo) Info() (fs.FileInfo, error) { return i, nil }

// openFile is an open regular file.
type openFile struct {
	info   fileInfo
	reader *bytes.Reader
}

func (f *openFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *openFile) Close() error               { return nil }

func (f *openFile) Read(p []byte) (int, error) {
	n, err := f.reader.Read(p)
	if err != nil {
		return n, err //nolint:wrapcheck // io.EOF must be returned unwrapped.
	}

	return n, nil
}

// openDir is an open directory.
type openDir struct {
	info    fileInfo
	entries []fs.DirEntry
	offset  int
}

func (d *openDir) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *openDir) Close() error               { return nil }

func (d *openDir) Read(_ []byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.name, Err: errIsDirectory}
}

// ReadDir implements fs.ReadDirFile.
func (d *openDir) ReadDir(count int) ([]fs.DirEntry, error) {
	remaining := d.entries[d.offset:]

	if count <= 0 {
		d.offset = len(d.entries)

		return slices.Clone(remaining), nil
	}

	if len(remaining) == 0 {
		return nil, io.EOF
	}

	count = min(count, len(remaining))
	d.offset += count

	return slices.Clone(remaining[:count]), nil
}
