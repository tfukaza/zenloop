package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Rule describes one managed path. Tree covers the path and its descendants.
// Container permits listing the root itself. Read grants access to the rule.
type Rule struct {
	Path      string
	Tree      bool
	Container bool
	Read      bool
}

// Scope is the host-owned access policy for one tool invocation view.
type Scope struct {
	Revision uint64
	Rules    []Rule
}

type pathScope struct {
	spec       Scope
	rules      []scopedRule
	identities []identity
}

type scopedRule struct {
	Rule
	fold bool
}

type identity struct {
	info fs.FileInfo
	rule Rule
}

// Scoped returns a borrowed view, sharing the owner's lifetime and write lock.
func (f *FS) Scoped(spec Scope) *FS {
	if f == nil {
		return nil
	}
	s := &pathScope{spec: Scope{Revision: spec.Revision, Rules: slices.Clone(spec.Rules)}}
	for _, rule := range spec.Rules {
		if rule.Path == "" {
			continue
		}
		path, err := f.Resolve(rule.Path)
		if err != nil {
			continue
		}
		rule.Path = filepath.Clean(path)
		s.rules = append(s.rules, scopedRule{rule, caseInsensitive(rule.Path)})
		canonical, err := filepath.EvalSymlinks(path)
		if err == nil && canonical != rule.Path {
			rule.Path = canonical
			s.rules = append(s.rules, scopedRule{rule, caseInsensitive(rule.Path)})
		}
	}
	for _, rule := range s.rules {
		add := func(path string, info fs.FileInfo) {
			if info.Mode().IsRegular() {
				entry := rule.Rule
				entry.Path, entry.Tree, entry.Read = path, false, s.visible(path, false)
				s.identities = append(s.identities, identity{info, entry})
			}
		}
		if rule.Tree {
			_ = filepath.WalkDir(rule.Path, func(path string, entry fs.DirEntry, err error) error {
				if err == nil && entry.Type().IsRegular() {
					if info, err := entry.Info(); err == nil {
						add(path, info)
					}
				}
				return nil
			})
		} else if info, err := os.Stat(rule.Path); err == nil {
			add(rule.Path, info)
		}
	}
	return &FS{owner: f, scope: s, dir: f.dir, root: f.root}
}

// Scope returns an owned descriptor for authenticated worker handoff.
func (f *FS) Scope() Scope {
	if f == nil || f.scope == nil {
		return Scope{}
	}
	return Scope{Revision: f.scope.spec.Revision, Rules: slices.Clone(f.scope.spec.Rules)}
}

// Revision identifies the immutable view for pagination.
func (f *FS) Revision() uint64 {
	if f == nil || f.scope == nil {
		return 0
	}
	return f.scope.spec.Revision
}

func pathWithin(path, base string) bool {
	return path == base || strings.HasPrefix(path, strings.TrimRight(base, string(os.PathSeparator))+string(os.PathSeparator))
}

func (s *pathScope) visible(path string, write bool) bool {
	var inContainer, granted bool
	for _, rule := range s.rules {
		candidate, boundary := path, rule.Path
		if rule.fold {
			candidate, boundary = strings.ToLower(candidate), strings.ToLower(boundary)
		}
		if candidate != boundary && (!rule.Tree || !pathWithin(candidate, boundary)) {
			continue
		}
		if write {
			return false
		}
		if rule.Container {
			inContainer = inContainer || candidate != boundary
		} else if !rule.Read {
			return false
		} else {
			granted = true
		}
	}
	if inContainer && !granted {
		for _, rule := range s.rules {
			candidate, boundary := path, rule.Path
			if rule.fold {
				candidate, boundary = strings.ToLower(candidate), strings.ToLower(boundary)
			}
			if rule.Read && pathWithin(boundary, candidate) {
				return true
			}
		}
	}
	return !inContainer || granted
}

func missing(name string) error {
	return &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// checkScoped follows real component order without cleaning through a symlink.
func (f *FS) checkScoped(name string, write bool) (fs.FileInfo, error) {
	return f.resolveScoped(name, write, nil)
}

type creationTarget struct {
	parent string
	leaf   string
	info   fs.FileInfo
}

func (f *FS) resolveScoped(name string, write bool, create *creationTarget) (fs.FileInfo, error) {
	path, err := f.Resolve(name)
	if err != nil {
		return nil, err
	}
	if !f.scope.visible(filepath.Clean(path), write) {
		return nil, missing(name)
	}
	volume := filepath.VolumeName(path)
	current := volume + string(os.PathSeparator)
	parts := strings.Split(strings.TrimPrefix(path, current), string(os.PathSeparator))
	var info fs.FileInfo
	for links := 0; len(parts) > 0; {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			current = filepath.Dir(current)
			info = nil
			continue
		}
		current = filepath.Join(current, part)
		if !f.scope.visible(current, write) && (!write || !f.scope.visible(current, false)) {
			return nil, missing(name)
		}
		info, err = os.Lstat(current)
		if err != nil {
			if create != nil && len(parts) == 0 && errors.Is(err, fs.ErrNotExist) {
				parent := filepath.Dir(current)
				info, err := os.Stat(parent)
				if err != nil {
					return nil, scopedPathError(name, err)
				}
				*create = creationTarget{parent: parent, leaf: filepath.Base(current), info: info}
				return nil, nil
			}
			return nil, scopedPathError(name, err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		links++
		if links > 40 {
			return nil, missing(name)
		}
		target, err := os.Readlink(current)
		if err != nil {
			return nil, scopedPathError(name, err)
		}
		current = filepath.Dir(current)
		if filepath.IsAbs(target) {
			volume = filepath.VolumeName(target)
			current = volume + string(os.PathSeparator)
			target = strings.TrimPrefix(target, current)
		}
		parts = append(strings.Split(target, string(os.PathSeparator)), parts...)
		info = nil
	}
	if !f.scope.visible(current, write) {
		return nil, missing(name)
	}
	if info == nil {
		info, err = os.Stat(current)
		if err != nil {
			return nil, scopedPathError(name, err)
		}
	}
	if !f.scope.visibleIdentity(info, write) {
		return nil, missing(name)
	}
	return info, nil
}

func (f *FS) openScopedCreate(name string, target creationTarget, flag int, perm os.FileMode) (*os.File, error) {
	var parent *os.Root
	var err error
	if f.root == nil {
		parent, err = os.OpenRoot(target.parent)
	} else {
		base, resolveErr := filepath.EvalSymlinks(f.dir)
		if resolveErr != nil {
			return nil, scopedPathError(name, resolveErr)
		}
		rel, relErr := filepath.Rel(base, target.parent)
		if relErr != nil || !filepath.IsLocal(rel) {
			return nil, missing(name)
		}
		parent, err = f.root.OpenRoot(rel)
	}
	if err != nil {
		return nil, scopedPathError(name, err)
	}
	defer parent.Close()
	info, err := parent.Stat(".")
	if err != nil || !os.SameFile(target.info, info) {
		return nil, missing(name)
	}
	return openRoot(parent, target.leaf, flag|os.O_EXCL, perm)
}

func (f *FS) hasScopeRules() bool {
	return f != nil && f.scope != nil && len(f.scope.rules) != 0
}

func (s *pathScope) visibleIdentity(info fs.FileInfo, write bool) bool {
	if !info.Mode().IsRegular() || !hasAliases(info) {
		return true
	}
	for _, entry := range s.identities {
		if os.SameFile(info, entry.info) {
			if write || !entry.rule.Read {
				return false
			}
		}
	}
	// Links may have been created or replaced since the view was indexed.
	for _, rule := range s.rules {
		denied := false
		check := func(path string, target fs.FileInfo) {
			denied = os.SameFile(info, target) && !s.visible(path, write)
		}
		if !rule.Tree {
			if target, err := os.Stat(rule.Path); err == nil {
				check(rule.Path, target)
			}
		} else {
			_ = filepath.WalkDir(rule.Path, func(path string, entry fs.DirEntry, err error) error {
				if err == nil && entry.Type().IsRegular() {
					if target, err := entry.Info(); err == nil {
						check(path, target)
					}
				}
				if denied {
					return fs.SkipAll
				}
				return nil
			})
		}
		if denied {
			return false
		}
	}
	return true
}

func (f *FS) verifyScoped(name string, expected, actual fs.FileInfo, write bool) error {
	if f.scope != nil && (expected != nil && !os.SameFile(expected, actual) || !f.scope.visibleIdentity(actual, write)) {
		return missing(name)
	}
	return nil
}

func caseInsensitive(path string) bool {
	for path != filepath.Dir(path) {
		info, err := os.Stat(path)
		base := filepath.Base(path)
		other := strings.ToUpper(base)
		if other == base {
			other = strings.ToLower(base)
		}
		parent := filepath.Dir(path)
		if err == nil && other != base {
			alternate, err := os.Stat(filepath.Join(parent, other))
			return err == nil && os.SameFile(info, alternate)
		}
		path = parent
	}
	return false
}

func scopedPathError(name string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return missing(name)
	}
	var original *fs.PathError
	if errors.As(err, &original) {
		return &fs.PathError{Op: original.Op, Path: name, Err: original.Err}
	}
	return err
}

// CheckResource verifies a disk-backed resource against protected file identities.
func (f *FS) CheckResource(name, path string, info fs.FileInfo) error {
	if !f.hasScopeRules() {
		return nil
	}
	if path != "" {
		expected, err := f.checkScoped(path, false)
		if err != nil {
			return missing(name)
		}
		if info != nil && !os.SameFile(expected, info) {
			return missing(name)
		}
	}
	if info != nil && !f.scope.visibleIdentity(info, false) {
		return missing(name)
	}
	return nil
}
