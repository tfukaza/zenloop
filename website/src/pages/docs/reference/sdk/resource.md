---
layout: ../../../../layouts/Docs.astro
title: "sdk/resource API"
---

# sdk/resource API


Import `github.com/tfukaza/zenloop/sdk/resource`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/resource)

```go
package resource // import "github.com/tfukaza/zenloop/sdk/resource"

Package resource supplies immutable, read-only namespace catalogs.

FUNCTIONS

func Disk(dir string) fs.FS
    Disk opens each file beneath a retained path using os.Root containment.
    The returned source owns no persistent descriptors.

func IsURI(name string) bool
    IsURI reports whether name uses a supported resource namespace.


TYPES

type FS struct {
	// Has unexported fields.
}
    FS snapshots path membership while reading source bytes at access time.
    Sources remain application-owned and must support concurrent reads.

func New() *FS
    New creates an empty namespace catalog.

func NewWorkspace(files *workspace.FS) *FS
    NewWorkspace creates a catalog that delegates ordinary file paths to files.
    The workspace is borrowed and remains owned by the session.

func (f *FS) CopyNamespace(other *FS, prefix string)
    CopyNamespace retains another catalog's membership for one namespace.

func (f *FS) HasFiles(prefix string) bool
    HasFiles reports whether a namespace contains any files.

func (f *FS) Mount(ctx context.Context, prefix string, source fs.FS) error
    Mount snapshots source beneath a canonical namespace prefix. Conflicts fail.

func (f *FS) Open(name string) (fs.File, error)
    Open opens a snapshotted regular file. The caller owns the returned handle.

func (f *FS) Paths(root string, directories bool) ([]string, error)
    Paths returns sorted descendants, including directories when requested.

func (f *FS) ReadText(ctx context.Context, name string, limit int64) (string, error)
    ReadText reads bounded UTF-8 bytes from a regular resource.

func (f *FS) ReserveFile(uri string, source fs.FS, name string) error
    ReserveFile registers a lazy file whose source need not exist yet.

func (f *FS) Seal()
    Seal prevents further catalog mutation before sharing with tools.

func (f *FS) Stat(name string) (fs.FileInfo, error)
    Stat returns snapshotted membership metadata.

func (f *FS) Version() uint64
    Version identifies this catalog for cursor invalidation.
```
