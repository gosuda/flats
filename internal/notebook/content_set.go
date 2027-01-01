package notebook

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// contentSet names content files: single files, and folders ending in "/"
// that stand for every file below them.
type contentSet map[string]bool

func pageFolder(page ID) string { return "pages/" + string(page) + "/" }

func databaseFolder(page, database ID) string {
	return pageFolder(page) + "databases/" + string(database) + "/"
}

func (s contentSet) has(path string) bool {
	if s[path] {
		return true
	}
	for i := range path {
		if path[i] == '/' && s[path[:i+1]] {
			return true
		}
	}
	return false
}

// bodyFiles says which files of a folder of bodies are in the set, by their
// names without ".json".
func (s contentSet) bodyFiles(folder string) map[string]bool {
	files, all := map[string]bool{}, s == nil || s.has(folder)
	for i := range 256 {
		name := hex.EncodeToString([]byte{byte(i)})
		files[name] = all || s[folder+name+".json"]
	}
	return files
}

// owners names the pages and databases that hold the items of the set.
func (s contentSet) owners() (pages, databases []ID) {
	for name := range s {
		parts := strings.Split(name, "/")
		if parts[0] != "pages" {
			continue
		}
		if len(parts) > 4 && parts[2] == "databases" {
			databases = append(databases, ID(parts[3]))
		} else {
			pages = append(pages, ID(parts[1]))
		}
	}
	return pages, databases
}

// storedFile is a row of files.
type storedFile struct {
	File
	page  ID
	dirty bool
}

// storedFiles reads the rows of the set, or all rows, and always the images.
func storedFiles(ctx context.Context, tx *sql.Tx, set contentSet) (map[string]storedFile, error) {
	files := map[string]storedFile{}
	read := func(where string, args ...any) error {
		rows, err := tx.QueryContext(ctx, `SELECT path,coalesce(page,''),bytes,hash,dirty_seq<>'0' FROM files`+where, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var f storedFile
			if err := rows.Scan(&f.Path, &f.page, &f.Size, &f.Hash, &f.dirty); err != nil {
				return err
			}
			files[f.Path] = f
		}
		return rows.Err()
	}
	if set == nil {
		return files, read("")
	}
	folders := []string{"assets/"}
	for name := range set {
		if strings.HasSuffix(name, "/") {
			folders = append(folders, name)
		} else if err := read(` WHERE path=?`, name); err != nil {
			return nil, err
		}
	}
	for _, folder := range folders {
		first, end := folderRange(folder)
		if err := read(` WHERE path>=? AND path<?`, first, end); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// folderRange bounds the paths below a folder: "0" follows "/".
func folderRange(folder string) (first, end string) {
	return folder, strings.TrimSuffix(folder, "/") + "0"
}

// syncContentFiles brings every content file up to date.
func syncContentFiles(ctx context.Context, tx *sql.Tx, seq Sequence) error {
	recorded, err := recordedFiles(ctx, tx)
	if err != nil {
		return err
	}
	_, err = syncContentSet(ctx, tx, seq, nil, recorded)
	return err
}

// recordedFiles are the files of the newest revision by path.
func recordedFiles(ctx context.Context, tx *sql.Tx) (map[string]File, error) {
	newest, err := newestContentFiles(ctx, tx)
	if err != nil {
		return nil, err
	}
	recorded := make(map[string]File, len(newest))
	for _, f := range newest {
		recorded[f.Path] = f
	}
	return recorded, nil
}

// syncContentSet encodes the content files of the set, or all of them for no
// set, and stores what differs. It returns the former size of each file that
// it changed, added or removed, which is 0 for an added one. A file is dirty
// while it differs from the newest recorded revision.
func syncContentSet(ctx context.Context, tx *sql.Tx, seq Sequence, set contentSet, recorded map[string]File) (map[string]int64, error) {
	if seq == 0 {
		return nil, fmt.Errorf("content synchronization requires a positive sequence")
	}
	sources, err := contentSources(ctx, tx, set)
	if err != nil {
		return nil, err
	}
	stored, err := storedFiles(ctx, tx, set)
	if err != nil {
		return nil, err
	}
	replaced := map[string]int64{}
	for _, source := range sources {
		f := storedFile{File: File{Path: source.path}, page: source.page}
		if source.file != nil {
			f.File = *source.file
		} else {
			data, err := encodeContentSource(ctx, tx, source)
			if err != nil {
				return nil, fmt.Errorf("encode %s: %w", source.path, err)
			}
			f.Hash, f.Size = contentHash(data), int64(len(data))
			f.dirty = recorded[f.Path] != f.File
		}
		previous := stored[f.Path]
		delete(stored, f.Path)
		if previous == f {
			continue
		}
		var page any
		if f.page != "" {
			page = f.page
		}
		dirty := Sequence(0)
		if f.dirty {
			dirty = seq
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO files(path,page,bytes,dirty_seq,hash) VALUES(?,?,?,?,?) ON CONFLICT(path) DO UPDATE SET page=excluded.page,bytes=excluded.bytes,dirty_seq=excluded.dirty_seq,hash=excluded.hash`, f.Path, page, f.Size, strconv.FormatUint(uint64(dirty), 10), f.Hash); err != nil {
			return nil, err
		}
		replaced[f.Path] = previous.Size
	}
	for path, f := range stored {
		if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE path=?`, path); err != nil {
			return nil, err
		}
		replaced[path] = f.Size
	}
	return replaced, nil
}
