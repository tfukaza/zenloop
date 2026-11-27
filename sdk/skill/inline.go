package skill

import (
	"io/fs"
	"strings"
	"time"
)

type instructionFS string

func (s instructionFS) Open(name string) (fs.File, error) {
	if name == "." {
		return instructionDir{s}, nil
	}
	if name != "SKILL.md" {
		return nil, fs.ErrNotExist
	}
	return &instructionFile{Reader: *strings.NewReader(string(s)), size: len(s)}, nil
}

type instructionFile struct {
	strings.Reader
	size int
}

func (f *instructionFile) Close() error               { return nil }
func (f *instructionFile) Stat() (fs.FileInfo, error) { return instructionInfo{size: f.size}, nil }

type instructionInfo struct {
	size int
	dir  bool
}

func (i instructionInfo) Name() string {
	if i.dir {
		return "."
	}
	return "SKILL.md"
}
func (i instructionInfo) Size() int64 { return int64(i.size) }
func (i instructionInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0555
	}
	return 0444
}
func (i instructionInfo) ModTime() time.Time { return time.Time{} }
func (i instructionInfo) IsDir() bool        { return i.dir }
func (i instructionInfo) Sys() any           { return nil }

type instructionDir struct{ body instructionFS }

func (d instructionDir) Close() error               { return nil }
func (d instructionDir) Read([]byte) (int, error)   { return 0, fs.ErrInvalid }
func (d instructionDir) Stat() (fs.FileInfo, error) { return instructionInfo{dir: true}, nil }
func (d instructionDir) ReadDir(n int) ([]fs.DirEntry, error) {
	return []fs.DirEntry{fs.FileInfoToDirEntry(instructionInfo{size: len(d.body)})}, nil
}
