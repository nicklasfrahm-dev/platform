// Package nix computes the hashes Nix pins fixed-output derivations with.
package nix

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

const (
	// narMagic starts every NAR.
	narMagic = "nix-archive-1"
	// narAlignment is the alignment of every string in a NAR.
	narAlignment = 8
	// executableBits are the permission bits that make a file executable to
	// Nix, which ignores all other bits.
	executableBits = 0o111
)

// ErrUnsupportedFile is returned for files that are neither regular files,
// symlinks nor directories, which a NAR cannot hold.
var ErrUnsupportedFile = errors.New("unsupported file type")

// HashPath returns the SRI hash of the NAR serialization of path, such as
// sha256-GG36PnJ0UENXpsTYsn1BzXBpq8cMi5y2aM5Qcf1XjQ4=, which Nix pins a
// fixed-output derivation that produces path with, such as the vendorHash
// of buildGoModule.
func HashPath(path string) (string, error) {
	hash := sha256.New()

	err := WriteNAR(hash, path)
	if err != nil {
		return "", err
	}

	return "sha256-" + base64.StdEncoding.EncodeToString(hash.Sum(nil)), nil
}

// WriteNAR writes the NAR serialization of path to w, as nix-store --dump
// does.
func WriteNAR(w io.Writer, path string) error {
	buffered := bufio.NewWriter(w)
	nar := &narWriter{w: buffered}

	nar.str(narMagic)
	nar.node(path)

	if nar.err != nil {
		return nar.err
	}

	err := buffered.Flush()
	if err != nil {
		return fmt.Errorf("failed to write NAR of %s: %w", path, err)
	}

	return nil
}

// narWriter writes NAR tokens and keeps the first error, so that a
// serialization reads as a sequence of tokens.
type narWriter struct {
	w   io.Writer
	err error
}

// str writes s as a NAR string: its length, itself and the padding to the
// next alignment.
func (n *narWriter) str(s string) {
	n.bytes([]byte(s))
}

// bytes writes data as a NAR string.
func (n *narWriter) bytes(data []byte) {
	if n.err != nil {
		return
	}

	var length [narAlignment]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(data)))

	padding := make([]byte, (narAlignment-len(data)%narAlignment)%narAlignment)

	for _, part := range [][]byte{length[:], data, padding} {
		_, err := n.w.Write(part)
		if err != nil {
			n.err = fmt.Errorf("failed to write NAR: %w", err)

			return
		}
	}
}

// node writes the file, symlink or directory at path, without following
// symlinks.
func (n *narWriter) node(path string) {
	if n.err != nil {
		return
	}

	info, err := os.Lstat(path)
	if err != nil {
		n.err = fmt.Errorf("failed to stat %s: %w", path, err)

		return
	}

	n.str("(")
	n.str("type")

	switch mode := info.Mode(); {
	case mode.IsRegular():
		n.regular(path, mode)
	case mode&os.ModeSymlink != 0:
		n.symlink(path)
	case mode.IsDir():
		n.directory(path)
	default:
		n.err = fmt.Errorf("%w: %s has mode %s", ErrUnsupportedFile, path, mode)

		return
	}

	n.str(")")
}

// regular writes the contents of the regular file at path.
func (n *narWriter) regular(path string, mode os.FileMode) {
	n.str("regular")

	if mode.Perm()&executableBits != 0 {
		n.str("executable")
		n.str("")
	}

	contents, err := os.ReadFile(path) //nolint:gosec // Serializing the files below a path is the point.
	if err != nil {
		n.err = fmt.Errorf("failed to read %s: %w", path, err)

		return
	}

	n.str("contents")
	n.bytes(contents)
}

// symlink writes the target of the symlink at path.
func (n *narWriter) symlink(path string) {
	target, err := os.Readlink(path)
	if err != nil {
		n.err = fmt.Errorf("failed to read symlink %s: %w", path, err)

		return
	}

	n.str("symlink")
	n.str("target")
	n.str(target)
}

// directory writes the entries of the directory at path, ordered by the
// bytes of their names.
func (n *narWriter) directory(path string) {
	entries, err := os.ReadDir(path)
	if err != nil {
		n.err = fmt.Errorf("failed to read directory %s: %w", path, err)

		return
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	slices.Sort(names)

	n.str("directory")

	for _, name := range names {
		n.str("entry")
		n.str("(")
		n.str("name")
		n.str(name)
		n.str("node")
		n.node(filepath.Join(path, name))
		n.str(")")
	}
}
