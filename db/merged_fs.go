package db

import (
	"embed"
	"errors"
	"io"
	"io/fs"
	"sort"
	"strings"
	"time"
)

// subFS strips the subdirectory prefix dari embed.FS sehingga file-file di
// dalamnya bisa diakses langsung dari root. Panics jika dir tidak ditemukan.
func subFS(fsys embed.FS, dir string) fs.ReadDirFS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(err)
	}
	return sub.(fs.ReadDirFS)
}

// mergedMigrationsFS menggabungkan file dari beberapa fs.ReadDirFS ke dalam
// satu virtual "migrations" directory, kompatibel dengan layout yang diharapkan goose.
//
// Setiap source harus sudah di-root ke direktori file-nya (tanpa prefix subdirektori).
// Gunakan subFS() untuk membuat source dari embed.FS.
//
// goose calls:
//   - fs.ReadDir(fsys, "migrations")      → aggregates entries dari semua sources
//   - fsys.Open("migrations/<file>.sql")  → resolves ke source yang tepat
type mergedMigrationsFS struct {
	sources []fs.ReadDirFS
}

func (m mergedMigrationsFS) Open(name string) (fs.File, error) {
	if name == "." || name == "migrations" {
		entries, _ := m.ReadDir("migrations")
		return &virtualDir{name: name, entries: entries}, nil
	}

	if strings.HasPrefix(name, "migrations/") {
		filename := name[len("migrations/"):]
		for _, src := range m.sources {
			if f, err := src.Open(filename); err == nil {
				return f, nil
			}
		}
	}

	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

func (m mergedMigrationsFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." && name != "migrations" {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}

	var entries []fs.DirEntry
	for _, src := range m.sources {
		if e, err := src.ReadDir("."); err == nil {
			entries = append(entries, e...)
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	return entries, nil
}

// virtualDir implements fs.File and fs.ReadDirFile for the merged virtual directory.
type virtualDir struct {
	name    string
	entries []fs.DirEntry
	pos     int
}

func (d *virtualDir) Stat() (fs.FileInfo, error) { return virtualDirInfo{d.name}, nil }
func (d *virtualDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.name, Err: errors.New("is a directory")}
}
func (d *virtualDir) Close() error { return nil }

func (d *virtualDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		result := d.entries[d.pos:]
		d.pos = len(d.entries)
		return result, nil
	}
	if d.pos >= len(d.entries) {
		return nil, io.EOF
	}
	end := d.pos + n
	if end > len(d.entries) {
		end = len(d.entries)
	}
	result := d.entries[d.pos:end]
	d.pos = end
	return result, nil
}

type virtualDirInfo struct{ name string }

func (i virtualDirInfo) Name() string       { return i.name }
func (i virtualDirInfo) Size() int64        { return 0 }
func (i virtualDirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o555 }
func (i virtualDirInfo) ModTime() time.Time { return time.Time{} }
func (i virtualDirInfo) IsDir() bool        { return true }
func (i virtualDirInfo) Sys() interface{}   { return nil }
