// Package resource supplies immutable, read-only namespace catalogs.
package resource

import (
	"context"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

// FS snapshots path membership while reading source bytes at access time.
// Sources remain application-owned and must support concurrent reads.
type FS struct {
	files   *workspace.FS
	entries map[string]entry
	version uint64
	sealed  bool
}
type entry struct {
	source fs.FS
	name   string
	info   fs.FileInfo
}

var versions atomic.Uint64

// New creates an empty namespace catalog.
func New() *FS { return &FS{entries: make(map[string]entry), version: versions.Add(1)} }

// IsURI reports whether name uses a supported resource namespace.
func IsURI(name string) bool {
	return strings.HasPrefix(name, "skills://") || strings.HasPrefix(name, "docs://")
}

func valid(name string) bool {
	if !IsURI(name) {
		return false
	}
	_, tail, _ := strings.Cut(name, "://")
	return tail == "" || fs.ValidPath(tail)
}

// Mount snapshots source beneath a canonical namespace prefix. Conflicts fail.
func (f *FS) Mount(ctx context.Context, prefix string, source fs.FS) error {
	if f.sealed {
		return fmt.Errorf("resource catalog is sealed")
	}
	if source == nil {
		return nil
	}
	if !valid(prefix) {
		return fmt.Errorf("invalid resource prefix %q", prefix)
	}
	return fs.WalkDir(source, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("resource symlink unsupported: %s", name)
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return fmt.Errorf("resource must be a regular file: %s", name)
		}
		uri := prefix
		if name != "." {
			uri = strings.TrimRight(prefix, "/") + "/" + name
			if strings.HasSuffix(prefix, "://") {
				uri = prefix + name
			}
		}
		info, err := d.Info()
		if err == nil && name == "." && !info.IsDir() {
			return fmt.Errorf("resource source must be a directory")
		}
		if err != nil {
			return err
		}
		if old, ok := f.entries[uri]; ok {
			if old.info.IsDir() && info.IsDir() {
				return nil
			}
			return fmt.Errorf("conflicting resource %s", uri)
		}
		f.entries[uri] = entry{source, name, info}
		return nil
	})
}

// Open opens a snapshotted regular file. The caller owns the returned handle.
func (f *FS) Open(name string) (fs.File, error) {
	if f != nil && !IsURI(name) && f.files != nil {
		return f.files.OpenRead(name)
	}
	if f == nil || !valid(name) {
		return nil, fmt.Errorf("invalid resource path %q", name)
	}
	e, ok := f.entries[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if e.info.IsDir() {
		return nil, fmt.Errorf("resource is a directory: %s", name)
	}
	file, err := e.source.Open(e.name)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("resource is not a regular file")
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// Stat returns snapshotted membership metadata.
func (f *FS) Stat(name string) (fs.FileInfo, error) {
	if f != nil && !IsURI(name) && f.files != nil {
		return f.files.Stat(name)
	}
	if f == nil || !valid(name) {
		return nil, fmt.Errorf("invalid resource path %q", name)
	}
	if name == "skills://" || name == "docs://" {
		return virtualInfo{name: name, dir: true}, nil
	}
	e, ok := f.entries[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return e.info, nil
}

// Paths returns sorted descendants, including directories when requested.
func (f *FS) Paths(root string, directories bool) ([]string, error) {
	if f == nil || !valid(root) {
		return nil, fmt.Errorf("invalid resource path %q", root)
	}
	if _, err := f.Stat(root); err != nil && root != "skills://" && root != "docs://" {
		return nil, err
	}
	var out []string
	prefix := root
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for name, e := range f.entries {
		if strings.HasPrefix(name, prefix) && (directories || !e.info.IsDir()) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Version identifies this catalog for cursor invalidation.
func (f *FS) Version() uint64 {
	if f == nil {
		return 0
	}
	return f.version
}

// ReadText reads bounded UTF-8 bytes from a regular resource.
func (f *FS) ReadText(ctx context.Context, name string, limit int64) (string, error) {
	if limit < 1 || limit == math.MaxInt64 {
		return "", fmt.Errorf("invalid resource read limit")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	file, err := f.Open(name)
	if err != nil {
		return "", err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > limit {
		return "", fmt.Errorf("resource exceeds read limit of %d bytes", limit)
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("resource is not UTF-8")
	}
	return string(b), ctx.Err()
}

// Disk opens each file beneath a retained path using os.Root containment.
// The returned source owns no persistent descriptors.
func Disk(dir string) fs.FS { return diskFS{dir} }

type diskFS struct{ dir string }

func (d diskFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err == nil && !info.IsDir() && !info.Mode().IsRegular() {
		err = fmt.Errorf("resource is not a regular file")
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// CopyNamespace retains another catalog's membership for one namespace.
func (f *FS) CopyNamespace(other *FS, prefix string) {
	if f.sealed {
		panic("resource catalog is sealed")
	}
	if other == nil {
		return
	}
	for name, e := range other.entries {
		if strings.HasPrefix(name, prefix) {
			f.entries[name] = e
		}
	}
}

// HasFiles reports whether a namespace contains any files.
func (f *FS) HasFiles(prefix string) bool {
	if f == nil {
		return false
	}
	for name, e := range f.entries {
		if strings.HasPrefix(name, prefix) && !e.info.IsDir() {
			return true
		}
	}
	return false
}

// Seal prevents further catalog mutation before sharing with tools.
func (f *FS) Seal() { f.sealed = true }

// ReserveFile registers a lazy file whose source need not exist yet.
func (f *FS) ReserveFile(uri string, source fs.FS, name string) error {
	if f.sealed || !valid(uri) {
		return fs.ErrInvalid
	}
	if _, ok := f.entries[uri]; ok {
		return fmt.Errorf("conflicting resource %s", uri)
	}
	f.entries[uri] = entry{source: source, name: name, info: virtualInfo{name: path.Base(name)}}
	parent := uri[:strings.LastIndex(uri, "/")]
	f.entries[parent] = entry{info: virtualInfo{name: path.Base(parent), dir: true}}
	return nil
}

type virtualInfo struct {
	name string
	dir  bool
}

func (i virtualInfo) Name() string { return i.name }
func (i virtualInfo) Size() int64  { return 0 }
func (i virtualInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0555
	}
	return 0444
}
func (i virtualInfo) ModTime() time.Time { return time.Time{} }
func (i virtualInfo) IsDir() bool        { return i.dir }
func (i virtualInfo) Sys() any           { return nil }

func (d diskFS) ReadDir(name string) ([]fs.DirEntry, error) {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	entries, err := file.ReadDir(-1)
	file.Close()
	if err != nil {
		return nil, err
	}
	for i, e := range entries {
		if e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		info, err := root.Stat(path.Join(name, e.Name()))
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			return nil, fmt.Errorf("resource directory symlinks unsupported: %s", e.Name())
		}
		entries[i] = fs.FileInfoToDirEntry(info)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

// NewWorkspace creates a catalog that delegates ordinary file paths to files.
// The workspace is borrowed and remains owned by the session.
func NewWorkspace(files *workspace.FS) *FS { f := New(); f.files = files; return f }
