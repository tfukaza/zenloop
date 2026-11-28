// Package ui hosts the optional local Zenloop browser application.
package ui

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Project identifies a remembered directory. Worker state is never persisted.
type Project struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}
type registry struct {
	path     string
	projects []Project
}

func loadRegistry(path string) (*registry, error) {
	r := &registry{path: path, projects: []Project{}}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil {
		return nil, err
	}
	var doc struct {
		Version  int       `json:"version"`
		Projects []Project `json:"projects"`
	}
	if err = json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("unsupported project registry version")
	}
	for _, p := range doc.Projects {
		p.Status = "inactive"
		p.Error = ""
		r.projects = append(r.projects, p)
	}
	return r, nil
}
func (r *registry) open(path string) (Project, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return Project{}, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return Project{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Project{}, err
	}
	if !info.IsDir() {
		return Project{}, fmt.Errorf("project must be a directory")
	}
	for _, p := range r.projects {
		if p.Path == path {
			return p, nil
		}
	}
	p := Project{ID: rand.Text(), Path: path, Status: "inactive"}
	r.projects = append(r.projects, p)
	if err = r.save(); err != nil {
		r.projects = r.projects[:len(r.projects)-1]
		return Project{}, err
	}
	return p, nil
}
func (r *registry) save() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(struct {
		Version  int       `json:"version"`
		Projects []Project `json:"projects"`
	}{1, r.projects})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(r.path), ".projects-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), r.path)
}
