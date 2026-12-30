// Package testkit holds what the tests of several folders share.
package testkit

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// repoRoot is the top folder of the repository, the one with go.mod, above the folder a test runs in.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", fmt.Errorf("no go.mod above the folder of this test")
		}
		dir = up
	}
}

// InRepo makes a test run in the top folder of the repository, so that it can use the paths written in the documents.
func InRepo(t testing.TB) {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
}

// GoFiles lists the Go files of the program, without its tests, by their path from the top folder.
func GoFiles() ([]string, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	files := []string{"main.go"}
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if rel = filepath.ToSlash(rel); !strings.HasPrefix(rel, "internal/testkit/") {
			files = append(files, rel)
		}
		return err
	})
	sort.Strings(files)
	return files, err
}

// ReadRepo reads a file of the repository by its path from the top folder. A Go file of the program is found by its name alone. When
// several folders have a file of that name, they come one after the other.
func ReadRepo(name string) ([]byte, error) {
	root, err := repoRoot()
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(name, ".go") || strings.ContainsAny(name, `/\`) || name == "main.go" {
		return os.ReadFile(filepath.Join(root, name))
	}
	files, err := GoFiles()
	if err != nil {
		return nil, err
	}
	var all []byte
	for _, f := range files {
		if f[strings.LastIndex(f, "/")+1:] != name {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, f))
		if err != nil {
			return nil, err
		}
		if all != nil { // the pieces read as one file: without a second package line and import block
			_, rest, _ := strings.Cut(strings.ReplaceAll(string(b), "\r\n", "\n"), "\nimport (\n")
			_, rest, _ = strings.Cut(rest, "\n)\n")
			b = []byte("\n" + rest)
		}
		all = append(all, b...)
	}
	if all == nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return all, nil
}
