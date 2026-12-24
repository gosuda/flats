package scoreboard

import (
	"bytes"
	"fmt"
	"go/build"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/gosuda/flats/internal/doccheck"
)

// platforms are the release platforms of scripts/build-release.sh.
var platforms = []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64"}

// mainPackages are the commands of the release binaries.
var mainPackages = []string{"cmd/flats", "netbird/cmd/flats"}

// Generated is an entry of generated.json: a generated shipped file, what it
// is made from, and the features that stand for it.
type Generated struct {
	Files     string   `json:"files"`
	Sources   []string `json:"sources"`
	Pins      []string `json:"pins"`
	Records   []string `json:"records"`
	StandsFor []string `json:"stands_for"`
}

// isSource reports whether the entry's files are made from the named file.
// Unit tests beside the sources are not.
func (g *Generated) isSource(name string) bool {
	return !strings.Contains(path.Base(name), ".test.") && matchesAny(g.Sources, name)
}

func (g *Generated) isPin(name string) bool    { return slices.Contains(g.Pins, name) }
func (g *Generated) isRecord(name string) bool { return slices.Contains(g.Records, name) }

func matchesAny(patterns []string, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { return matchPattern(p, name) })
}

// shippedFiles lists the files that are compiled into or embedded in a
// release binary, and the sources and pins of the generated ones.
func shippedFiles(t *Tree, generated []Generated) ([]string, error) {
	w := &packageWalker{tree: t, shipped: map[string]bool{}, embeds: map[[2]string]bool{}}
	if err := w.modules(); err != nil {
		return nil, err
	}
	for _, platform := range platforms {
		if err := w.walk(platform); err != nil {
			return nil, err
		}
	}
	for _, f := range t.files {
		if w.embedded(f) || slices.ContainsFunc(generated, func(g Generated) bool {
			return matchPattern(g.Files, f) || g.isSource(f) || g.isPin(f)
		}) {
			w.shipped[f] = true
		}
	}
	return slices.Sorted(maps.Keys(w.shipped)), nil
}

// packageWalker follows the imports of the main packages through the
// repository without a build.
type packageWalker struct {
	tree    *Tree
	module  map[string]string // module path to its directory
	shipped map[string]bool
	embeds  map[[2]string]bool // package directory and embed pattern
}

func (w *packageWalker) embedded(name string) bool {
	for e := range w.embeds {
		if doccheck.EmbedMatches(e[0], e[1], name) {
			return true
		}
	}
	return false
}

// modules reads the module paths of the repository.
func (w *packageWalker) modules() error {
	w.module = map[string]string{}
	for _, f := range w.tree.files {
		if path.Base(f) != "go.mod" {
			continue
		}
		name, err := modulePath(w.tree, f)
		if err != nil {
			return err
		}
		w.module[name] = path.Dir(f)
	}
	return nil
}

func modulePath(t *Tree, goMod string) (string, error) {
	b, err := t.Read(goMod)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(name), nil
		}
	}
	return "", fmt.Errorf("%s names no module", goMod)
}

// importPath is the import path of a package directory.
func importPath(t *Tree, dir string) (string, error) {
	for d := dir; ; d = path.Dir(d) {
		if goMod := path.Join(d, "go.mod"); t.Has(goMod) {
			name, err := modulePath(t, goMod)
			if err != nil {
				return "", err
			}
			return path.Join(name, strings.TrimPrefix(strings.TrimPrefix(dir, d), "/")), nil
		}
		if d == "." {
			return "", fmt.Errorf("no go.mod above %s", dir)
		}
	}
}

// dir is the directory of an import path, if the package is of this
// repository.
func (w *packageWalker) dir(importPath string) (string, bool) {
	best := ""
	for name := range w.module {
		if (importPath == name || strings.HasPrefix(importPath, name+"/")) && len(name) > len(best) {
			best = name
		}
	}
	if best == "" {
		return "", false
	}
	return path.Join(w.module[best], strings.TrimPrefix(importPath, best)), true
}

func (w *packageWalker) walk(platform string) error {
	ctx := treeContext(w.tree)
	ctx.GOOS, ctx.GOARCH, _ = strings.Cut(platform, "/")
	seen := map[string]bool{}
	var todo []string
	for _, m := range mainPackages {
		if len(w.tree.dirs[m]) > 0 {
			todo = append(todo, m)
		}
	}
	if len(todo) == 0 {
		return fmt.Errorf("none of the main packages exists: %s", strings.Join(mainPackages, ", "))
	}
	for len(todo) > 0 {
		dir := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		pkg, err := ctx.ImportDir(dir, 0)
		if err != nil {
			return fmt.Errorf("%s for %s: %w", dir, platform, err)
		}
		for _, f := range slices.Concat(pkg.GoFiles, pkg.SFiles) {
			w.shipped[path.Join(dir, f)] = true
		}
		for _, e := range pkg.EmbedPatterns {
			w.embeds[[2]string{dir, e}] = true
		}
		for _, i := range pkg.Imports {
			if d, ok := w.dir(i); ok {
				todo = append(todo, d)
			}
		}
	}
	return nil
}

// treeContext reads packages from the tree instead of the disk, without cgo
// as in the release builds.
func treeContext(t *Tree) *build.Context {
	ctx := build.Default
	ctx.CgoEnabled = false
	ctx.GOROOT, ctx.GOPATH = "", ""
	ctx.BuildTags, ctx.ToolTags = nil, nil
	ctx.JoinPath = path.Join
	ctx.IsAbsPath = path.IsAbs
	ctx.HasSubdir = func(string, string) (string, bool) { return "", false }
	ctx.IsDir = func(name string) bool { return len(t.dirs[path.Clean(name)]) > 0 }
	ctx.ReadDir = func(name string) ([]fs.FileInfo, error) {
		var out []fs.FileInfo
		for _, f := range t.dirs[path.Clean(name)] {
			out = append(out, treeFile(f))
		}
		return out, nil
	}
	ctx.OpenFile = func(name string) (io.ReadCloser, error) {
		b, err := t.Read(path.Clean(name))
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(b)), nil
	}
	return &ctx
}

// treeFile is the information go/build asks for about a regular file.
type treeFile string

func (f treeFile) Name() string     { return string(f) }
func (treeFile) Size() int64        { return 0 }
func (treeFile) Mode() fs.FileMode  { return 0o644 }
func (treeFile) ModTime() time.Time { return time.Time{} }
func (treeFile) IsDir() bool        { return false }
func (treeFile) Sys() any           { return nil }
