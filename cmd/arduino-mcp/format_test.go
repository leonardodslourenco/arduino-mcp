package main

import (
	"bytes"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryGoFmt(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	var modRoot string
	for {
		if _, statErr := os.Stat(filepath.Join(dir, "go.mod")); statErr == nil {
			modRoot = dir
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate go.mod above working directory")
		}
		dir = parent
	}

	var unformatted []string
	err = filepath.WalkDir(modRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".arduino-mcp", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		src, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		formatted, fmtErr := format.Source(src)
		if fmtErr != nil {
			t.Errorf("gofmt parse error in %s: %v", path, fmtErr)
			return nil
		}
		if !bytes.Equal(src, formatted) {
			rel, relErr := filepath.Rel(modRoot, path)
			if relErr != nil {
				rel = path
			}
			unformatted = append(unformatted, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
	if len(unformatted) > 0 {
		t.Fatalf("unformatted Go files (run gofmt -w .): %v", unformatted)
	}
}
