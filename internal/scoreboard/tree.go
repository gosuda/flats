package scoreboard

import (
	"archive/tar"
	"crypto/sha1" // Git names blobs by SHA-1
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/gosuda/flats/internal/doccheck"
)

// Tree is the content of the repository at one point: the work tree or a
// commit. Names are slash-separated and relative to the root.
type Tree struct {
	files []string // sorted
	dirs  map[string][]string
	data  map[string][]byte
	read  func(name string) ([]byte, error)
}

func newTree(files []string, read func(string) ([]byte, error)) *Tree {
	slices.Sort(files)
	t := &Tree{files: files, dirs: map[string][]string{}, data: map[string][]byte{}, read: read}
	for _, f := range files {
		t.dirs[path.Dir(f)] = append(t.dirs[path.Dir(f)], path.Base(f))
	}
	return t
}

// WorkTree is the work tree at root: tracked files, and new files that are
// not ignored.
func WorkTree(root string) (*Tree, error) {
	files, err := doccheck.GitFiles(root)
	if err != nil {
		return nil, err
	}
	return newTree(files, func(name string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	}), nil
}

// Commit is the tree of a commit of the repository at root.
func Commit(root, ref string) (*Tree, error) {
	cmd := exec.Command("git", "-C", root, "archive", "--format=tar", ref, "--")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, err := readTar(out)
	out.Close() // git ends when nobody reads the rest
	if err := errors.Join(cmd.Wait(), err); err != nil {
		return nil, fmt.Errorf("git archive %s: %w: %s", ref, err, strings.TrimSpace(stderr.String()))
	}
	t := newTree(slices.Collect(maps.Keys(data)), nil)
	t.data = data
	return t, nil
}

// readTar returns the regular files of an archive, up to its end.
func readTar(in io.Reader) (map[string][]byte, error) {
	data := map[string][]byte{}
	for r := tar.NewReader(in); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			_, err := io.Copy(io.Discard, in) // the padding
			return data, err
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if data[h.Name], err = io.ReadAll(r); err != nil {
			return nil, err
		}
	}
}

// Has reports whether the tree holds the file.
func (t *Tree) Has(name string) bool {
	_, ok := slices.BinarySearch(t.files, name)
	return ok
}

// Read returns the content of a file of the tree.
func (t *Tree) Read(name string) ([]byte, error) {
	if b, ok := t.data[name]; ok {
		return b, nil
	}
	if t.read == nil || !t.Has(name) {
		return nil, fmt.Errorf("%s: %w", name, fs.ErrNotExist)
	}
	b, err := t.read(name)
	if err != nil {
		return nil, err
	}
	t.data[name] = b
	return b, nil
}

// match lists the files that a pattern of a row matches.
func (t *Tree) match(pattern string) []string {
	re := patternRE(pattern)
	var out []string
	for _, f := range t.files {
		if re.MatchString(f) {
			out = append(out, f)
		}
	}
	return out
}

// blob is the name Git gives the content of a file, or "" when the tree does
// not hold it.
func (t *Tree) blob(name string) (string, error) {
	if !t.Has(name) {
		return "", nil
	}
	b, err := t.Read(name)
	if err != nil {
		return "", err
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil)), nil
}

var patterns sync.Map // compiled patterns by text

// patternRE compiles a file pattern: "*" matches within a directory, "**"
// matches any number of them.
func patternRE(pattern string) *regexp.Regexp {
	if re, ok := patterns.Load(pattern); ok {
		return re.(*regexp.Regexp)
	}
	s := regexp.QuoteMeta(pattern)
	s = strings.NewReplacer(`\*\*/`, `(?:.*/)?`, `\*\*`, `.*`, `\*`, `[^/]*`).Replace(s)
	re := regexp.MustCompile(`^` + s + `$`)
	patterns.Store(pattern, re)
	return re
}

func matchPattern(pattern, name string) bool { return patternRE(pattern).MatchString(name) }
