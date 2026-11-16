---
layout: ../../../../layouts/Docs.astro
title: "sdk/workspace API"
---

# sdk/workspace API


Import `github.com/tfukaza/zenloop/sdk/workspace`. This reference includes all exported declarations and their source comments.

[Source](https://github.com/tfukaza/zenloop/tree/main/sdk/workspace)

```go
package workspace // import "github.com/tfukaza/zenloop/sdk/workspace"

Package workspace provides session-owned file operations relative to a working
directory. Access permissions are determined by the process environment.

CONSTANTS

const DefaultMaxReadBytes int64 = 1 << 20
    DefaultMaxReadBytes is the default limit for ReadText, in bytes.


TYPES

type FS struct {
	// Has unexported fields.
}
    FS holds one working directory shared by a session's tools. Its methods are
    safe for concurrent use; WriteText and UpdateText serialize with each other.
    The session owns Close. OpenRead returns a separate file owned by its
    caller.

func Open(dir string) (*FS, error)
    Open resolves dir once without changing the process working directory and
    validates it. An empty dir selects the current working directory.

func (f *FS) Close() error
    Close marks the filesystem closed. Already opened files remain caller-owned.

func (f *FS) OpenRead(name string) (*os.File, error)
    OpenRead opens a regular file read-only. The caller must close the returned
    file.

func (f *FS) ReadDir(name string) ([]os.DirEntry, error)
    ReadDir returns name's directory entries sorted by filename. The name must
    be relative to the working directory or absolute; "." selects the working
    directory.

func (f *FS) ReadText(ctx context.Context, name string, maxBytes int64) (string, error)
    ReadText reads a bounded UTF-8 regular file. A zero maxBytes selects
    DefaultMaxReadBytes; negative and overflowing limits are invalid.
    Cancellation is checked before and after I/O; it cannot interrupt arbitrary
    filesystem I/O.

func (f *FS) Resolve(name string) (string, error)
    Resolve returns name unchanged when absolute, or anchored to the session
    directory. It preserves path components so the OS resolves symlinks and
    parent traversal.

func (f *FS) Stat(name string) (os.FileInfo, error)
    Stat follows symlinks using the session's path semantics.

func (f *FS) UpdateText(ctx context.Context, name string, maxBytes int64, transform func(string) (string, error)) (int, error)
    UpdateText transforms one bounded UTF-8 regular file through the same open
    handle without creating it. Zero maxBytes selects DefaultMaxReadBytes. Both
    source and result must fit the limit. Validation and cancellation before
    the write leave the file unchanged; I/O failures may have partial effects.
    Existing permissions are preserved. Updates serialize with WriteText and
    other updates, but not external writers or reads. Transform must not call
    another write on this FS. Cancellation is checked around I/O and after
    acquiring write ownership.

func (f *FS) WorkingDir() string
    WorkingDir returns the absolute directory selected by Open, even after
    Close.

func (f *FS) WriteText(ctx context.Context, name, content string) (int, error)
    WriteText creates or replaces a UTF-8 regular file, returning bytes written.
    Parent directories must exist. New files use mode 0644 subject to umask;
    existing modes are preserved. Writes serialize with UpdateText, are not
    atomic, and may have partial effects on error. Cancellation is checked
    before and after I/O.
```
