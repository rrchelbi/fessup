package scan

import (
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func findDeleted(t *testing.T, opts Options, path string) (Result, bool) {
	t.Helper()
	res, err := Deleted(opts)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(res.Files, func(r Result) bool { return r.Target.Path == path })
	if i < 0 {
		return Result{}, false
	}
	return res.Files[i], true
}

func TestDeletedFileHeldByTwoProcesses(t *testing.T) {
	path := emptyFile(t)
	f := openFile(t, path, os.O_WRONLY|os.O_APPEND)
	if _, err := f.WriteString("still taking space\n"); err != nil {
		t.Fatal(err)
	}
	child := startHolder(t, f)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	r, ok := findDeleted(t, Options{}, path)
	if !ok {
		t.Fatalf("%s not reported as deleted", path)
	}
	if !r.Target.Deleted || r.Target.Size != 19 || r.Target.DiskUsage == 0 {
		t.Errorf("target = %+v", r.Target)
	}
	var pids []int
	for _, m := range r.Matches {
		pids = append(pids, m.Process.PID)
	}
	want := []int{os.Getpid(), child.Process.Pid}
	slices.Sort(want)
	if !slices.Equal(pids, want) {
		t.Errorf("holders = %v, want %v", pids, want)
	}
}

func TestDeletedSkipsFilesWithAnotherName(t *testing.T) {
	path := emptyFile(t)
	if err := os.Link(path, path+".2"); err != nil {
		t.Fatal(err)
	}
	openFile(t, path, os.O_RDONLY)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := findDeleted(t, Options{}, path); ok {
		t.Error("file still linked as .2 reported as deleted")
	}
}

func TestDeletedSkipsMemfd(t *testing.T) {
	fd, err := unix.MemfdCreate("fessup-test", 0)
	if err != nil {
		t.Skipf("memfd_create: %v", err)
	}
	defer unix.Close(fd)
	if _, ok := findDeleted(t, Options{}, "/memfd:fessup-test"); ok {
		t.Error("memfd reported as a deleted file")
	}
}

func TestDeletedWritersOnly(t *testing.T) {
	path := emptyFile(t)
	openFile(t, path, os.O_RDONLY)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := findDeleted(t, Options{}, path); !ok {
		t.Error("deleted file held for reading not reported")
	}
	if _, ok := findDeleted(t, Options{WritersOnly: true}, path); ok {
		t.Error("reader reported with WritersOnly")
	}
}
