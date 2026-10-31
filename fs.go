package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing/fstest"
)

// DirFS wraps a directory path and implements fs.FS.
type DirFS string

func (d DirFS) Open(name string) (fs.File, error) {
	return os.Open(filepath.Join(string(d), name))
}

// SerializeOptions configures serialization behavior.
type SerializeOptions struct {
	FS  fs.FS // Filesystem to read/write (DirFS or fstest.MapFS)
	VCS VCS   // For listing files; required with DirFS
}

// fsWriteFile writes a file to the filesystem, creating parent directories as needed.
func fsWriteFile(fsys fs.FS, name string, data []byte) error {
	switch f := fsys.(type) {
	case fstest.MapFS:
		f[name] = &fstest.MapFile{Data: data}
		return nil
	case DirFS:
		path := filepath.Join(string(f), name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		return os.WriteFile(path, data, 0644)
	default:
		return fmt.Errorf("unsupported filesystem type %T for writing", fsys)
	}
}

// fsListFiles returns all files to scan for comments.
func fsListFiles(opts SerializeOptions) ([]string, error) {
	switch f := opts.FS.(type) {
	case fstest.MapFS:
		var files []string
		for name := range f {
			if name != prStateFile {
				files = append(files, name)
			}
		}
		sort.Strings(files)
		return files, nil
	case DirFS:
		if opts.VCS == nil {
			return nil, errors.New("listing files requires a VCS")
		}
		return opts.VCS.ListFiles()
	default:
		return nil, fmt.Errorf("unsupported filesystem type %T for listing", opts.FS)
	}
}
