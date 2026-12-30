// Package resource supplies immutable, read-only namespace catalogs.
package resource

import (
	"context"
	"errors"
	"fmt"
	"github.com/tfukaza/zenloop/sdk/workspace"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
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

// SkillsNamespace and DocsNamespace are the roots of the supported resource namespaces.
const (
	SkillsNamespace = "skills://"
	DocsNamespace   = "docs://"
)

// IsURI reports whether name uses a supported resource namespace.
func IsURI(name string) bool {
	return strings.HasPrefix(name, SkillsNamespace) || strings.HasPrefix(name, DocsNamespace)
}

// IsNamespaceRoot reports whether name is exactly a namespace root. Roots are
// directories that exist in every catalog without an entry of their own.
func IsNamespaceRoot(name string) bool {
	return name == SkillsNamespace || name == DocsNamespace
}

func valid(name string) bool {
	if !IsURI(name) {
		return false
	}
	_, tail, _ := strings.Cut(name, "://")
	return tail == "" || fs.ValidPath(tail)
}

// ErrMountRootMissing indicates that a mount source had no root directory.
var ErrMountRootMissing = errors.New("resource mount root is missing")

// Mount snapshots sources beneath a canonical namespace prefix. The catalog
// changes only after every nonnil source is walked without conflicts.
func (f *FS) Mount(ctx context.Context, prefix string, sources ...fs.FS) error {
	if f.sealed {
		return fmt.Errorf("resource catalog is sealed")
	}
	added := make(map[string]entry)
	for _, source := range sources {
		if source == nil {
			continue
		}
		if err := f.stageMount(ctx, prefix, source, added); err != nil {
			return err
		}
	}
	maps.Copy(f.entries, added)
	return nil
}

func (f *FS) stageMount(ctx context.Context, prefix string, source fs.FS, added map[string]entry) error {
	if !valid(prefix) {
		return fmt.Errorf("invalid resource prefix %q", prefix)
	}
	return fs.WalkDir(source, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			if name == "." && d == nil && errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%w: %w", ErrMountRootMissing, err)
			}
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
			if IsNamespaceRoot(prefix) {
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
		old, ok := added[uri]
		if !ok {
			old, ok = f.entries[uri]
		}
		if ok {
			if old.info.IsDir() && info.IsDir() {
				return nil
			}
			return fmt.Errorf("conflicting resource %s", uri)
		}
		added[uri] = entry{source, name, info}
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
	if err == nil {
		err = f.files.CheckResource(name, e.workspacePath(), info)
	}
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
	if IsNamespaceRoot(name) {
		return virtualInfo{name: name, dir: true}, nil
	}
	e, ok := f.entries[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if !e.visible(f.files, name) {
		return nil, fs.ErrNotExist
	}
	return e.info, nil
}

// Paths returns sorted descendants, including directories when requested.
func (f *FS) Paths(root string, directories bool) ([]string, error) {
	if f == nil || !valid(root) {
		return nil, fmt.Errorf("invalid resource path %q", root)
	}
	if _, err := f.Stat(root); err != nil && !IsNamespaceRoot(root) {
		return nil, err
	}
	var out []string
	prefix := root
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	for name, e := range f.entries {
		if strings.HasPrefix(name, prefix) && (directories || !e.info.IsDir()) && e.visible(f.files, name) {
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

// WorkspaceDisk opens a workspace subtree using its configured path policy.
func WorkspaceDisk(files *workspace.FS, dir string) (fs.FS, error) {
	if source := files.DirectoryFS(dir); source != nil {
		return source, nil
	}
	path, err := files.Resolve(dir)
	if err != nil {
		return nil, err
	}
	return Disk(path), nil
}

type diskFS struct{ dir string }

func (d diskFS) WorkspacePath(name string) string {
	return d.dir + string(os.PathSeparator) + filepath.FromSlash(name)
}

func (e entry) workspacePath() string {
	if source, ok := e.source.(interface{ WorkspacePath(string) string }); ok {
		return source.WorkspacePath(e.name)
	}
	return ""
}

func (e entry) visible(files *workspace.FS, uri string) bool {
	path := e.workspacePath()
	return path == "" || files.CheckResource(uri, path, nil) == nil
}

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

// WithWorkspace borrows the caller's filesystem view for resource operations.
func (f *FS) WithWorkspace(files *workspace.FS) *FS {
	if f == nil {
		return nil
	}
	view := *f
	view.files = files
	return &view
}

// Member identifies a file or directory in a sealed resource view.
type Member struct {
	URI       string
	Directory bool
}

// Members returns the indexed names for a worker that shares the workspace.
func (f *FS) Members() []Member {
	if f == nil {
		return nil
	}
	members := make([]Member, 0, len(f.entries))
	for uri, item := range f.entries {
		if item.visible(f.files, uri) {
			members = append(members, Member{URI: uri, Directory: item.info.IsDir()})
		}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].URI < members[j].URI })
	return members
}

// MountMembers mounts only the authorized names under prefix.
func (f *FS) MountMembers(prefix string, source fs.FS, members []Member) {
	if f.sealed {
		panic("resource catalog is sealed")
	}
	for _, member := range members {
		if !valid(member.URI) {
			continue
		}
		name := ""
		if member.URI == prefix {
			name = "."
		} else if IsNamespaceRoot(prefix) {
			name, _ = strings.CutPrefix(member.URI, prefix)
		} else {
			name, _ = strings.CutPrefix(member.URI, prefix+"/")
		}
		if !fs.ValidPath(name) {
			continue
		}
		f.entries[member.URI] = entry{source: source, name: name, info: virtualInfo{name: name, dir: member.Directory}}
	}
}

// RestrictMembers applies the authoritative index and cursor version.
func (f *FS) RestrictMembers(members []Member, version uint64) {
	if f.sealed {
		panic("resource catalog is sealed")
	}
	allowed := make(map[string]bool, len(members))
	for _, member := range members {
		allowed[member.URI] = true
	}
	for name := range f.entries {
		if !allowed[name] {
			delete(f.entries, name)
		}
	}
	f.version = version
}
