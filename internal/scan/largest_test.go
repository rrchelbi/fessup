package scan

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeSized(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLargestKeepsTheBiggest(t *testing.T) {
	root := t.TempDir()
	writeSized(t, filepath.Join(root, "logs", "a.log"), 400<<10)
	writeSized(t, filepath.Join(root, "logs", "b.log"), 300<<10)
	writeSized(t, filepath.Join(root, "data", "c.db"), 500<<10)
	writeSized(t, filepath.Join(root, "data", "small"), 10)
	writeSized(t, filepath.Join(root, "skip", "huge"), 900<<10)
	writeSized(t, filepath.Join(root, "other", "d.bin"), 100<<10)
	// A hard link is the same file: counted once.
	if err := os.Link(filepath.Join(root, "logs", "a.log"), filepath.Join(root, "data", "a-link")); err != nil {
		t.Fatal(err)
	}

	res, err := Largest([]string{root, filepath.Join(root, "other")}, []string{filepath.Join(root, "skip")}, 2)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range res.Files {
		names = append(names, filepath.Base(f.Path))
	}
	if !slices.Equal(names, []string{"c.db", "a-link"}) {
		t.Errorf("largest = %q, want c.db then a-link", names)
	}
	if res.Scanned != 5 {
		t.Errorf("scanned %d files, want 5: other/ walked once, skip/ and the hard link left out", res.Scanned)
	}
	// The walk meets data/a-link before logs/a.log, so data/ has the inode.
	if len(res.Directories) != 2 || res.Directories[0].Path != filepath.Join(root, "data") || res.Directories[0].Files != 3 {
		t.Errorf("directories = %+v, want data first with 3 files", res.Directories)
	}
}

func TestHoldersKeepsOrder(t *testing.T) {
	dir := t.TempDir()
	held, free := filepath.Join(dir, "held"), filepath.Join(dir, "free")
	writeSized(t, held, 1)
	writeSized(t, free, 1)
	f, err := os.OpenFile(held, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	a, _ := Stat(free)
	b, _ := Stat(held)
	res, _, err := Holders([]Target{a, b}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res[0].Matches) != 0 || !slices.ContainsFunc(res[1].Matches, func(m Match) bool { return m.Process.PID == os.Getpid() }) {
		t.Errorf("holders = %+v", res)
	}
}
