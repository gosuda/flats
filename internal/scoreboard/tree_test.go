package scoreboard

import (
	"archive/tar"
	"bytes"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestCommit(t *testing.T) {
	files := fixtureFiles()
	r := pullRequest(t, files, func(map[string]string) {})
	tree, err := Commit(r.root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		b, err := tree.Read(name)
		if err != nil || string(b) != files[name] {
			t.Errorf("%s = %q, %v; want %q", name, b, err, files[name])
		}
	}
	if _, err := Commit(r.root, "no-such-ref"); err == nil || !strings.Contains(err.Error(), "no-such-ref") {
		t.Errorf("Commit of an unknown ref = %v; want an error that names it", err)
	}
}

func TestReadTarOfABrokenArchive(t *testing.T) {
	var whole bytes.Buffer
	w := tar.NewWriter(&whole)
	content := strings.Repeat("a", 2000)
	if err := w.WriteHeader(&tar.Header{Name: "a.txt", Mode: 0o644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := readTar(bytes.NewReader(whole.Bytes()))
	if err != nil || string(files["a.txt"]) != content {
		t.Fatalf("readTar = %d bytes, %v; want %d", len(files["a.txt"]), err, len(content))
	}
	if _, err := readTar(bytes.NewReader(whole.Bytes()[:1000])); err == nil {
		t.Error("readTar took an archive that breaks off for a whole one")
	}
}
