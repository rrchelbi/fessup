// Package scan finds the processes that hold a file open. Descriptors are
// matched by device and inode, not by path, so hard links, symlinks and bind
// mounts all resolve to one file.
package scan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/rrchelbi/fessup/internal/proc"
)

type Target struct {
	Path string `json:"path"`
	Dev  uint64 `json:"dev"`
	Ino  uint64 `json:"inode"`
	Size int64  `json:"size"`
	// DiskUsage counts allocated blocks, which can differ from Size for
	// sparse or preallocated files.
	DiskUsage int64 `json:"disk_usage"`
	// Deleted means the file has no name left; Path is the name it had.
	Deleted bool `json:"deleted,omitempty"`
}

type Mode string

const (
	ModeRead      Mode = "r"
	ModeWrite     Mode = "w"
	ModeReadWrite Mode = "rw"
)

func (m Mode) Writes() bool { return m == ModeWrite || m == ModeReadWrite }

type Handle struct {
	FD     int   `json:"fd"`
	Mode   Mode  `json:"mode"`
	Append bool  `json:"append"`
	Pos    int64 `json:"pos"`
}

type Process struct {
	PID     int      `json:"pid"`
	PPID    int      `json:"ppid"`
	UID     int      `json:"uid"`
	User    string   `json:"user"`
	Comm    string   `json:"comm"`
	Cmdline []string `json:"cmdline"`
}

func (p Process) Command() string {
	if len(p.Cmdline) == 0 {
		return "[" + p.Comm + "]"
	}
	return strings.Join(p.Cmdline, " ")
}

type Match struct {
	Process Process  `json:"process"`
	Handles []Handle `json:"handles"`
	Mapped  *Mapped  `json:"mapped,omitempty"`
}

func (m Match) Writes() bool {
	return m.Mapped != nil && m.Mapped.Writable || slices.ContainsFunc(m.Handles, func(h Handle) bool { return h.Mode.Writes() })
}

type Result struct {
	Target  Target  `json:"target"`
	Matches []Match `json:"matches"`
	// Denied counts processes owned by other users, unreadable without root.
	Denied int `json:"denied"`
}

type Options struct {
	WritersOnly bool
}

func Stat(path string) (Target, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return Target{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return Target{}, fmt.Errorf("%s: no device or inode information", path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return targetOf(abs, st), nil
}

func targetOf(path string, st *syscall.Stat_t) Target {
	return Target{Path: path, Dev: st.Dev, Ino: st.Ino, Size: st.Size, DiskUsage: st.Blocks * 512}
}

func Scan(path string, opts Options) (Result, error) {
	t, err := Stat(path)
	if err != nil {
		return Result{}, err
	}
	key := fileKey{t.Dev, t.Ino}
	found, denied, err := collect(opts, func(_ int, f descriptor) bool { return f.key() == key })
	if err != nil {
		return Result{}, err
	}
	if err := addMappings(found, map[fileKey]Target{key: t}, opts); err != nil {
		return Result{}, err
	}
	matches := found[key]
	if matches == nil {
		matches = []Match{}
	}
	return Result{Target: t, Matches: matches, Denied: denied}, nil
}

type fileKey struct{ dev, ino uint64 }

type descriptor struct {
	fd int
	st syscall.Stat_t
}

func (f descriptor) key() fileKey { return fileKey{f.st.Dev, f.st.Ino} }

// collect walks every process's descriptors, keeps those accepted by keep,
// and groups them by the file they point at, then by process.
func collect(opts Options, keep func(pid int, f descriptor) bool) (found map[fileKey][]Match, denied int, err error) {
	pids, err := proc.PIDs()
	if err != nil {
		return nil, 0, fmt.Errorf("list processes: %w", err)
	}
	found = map[fileKey][]Match{}
	userNames := map[int]string{}
	for _, pid := range pids {
		files, err := descriptorsOf(pid)
		switch {
		case errors.Is(err, fs.ErrPermission):
			if !isKernelThreadOrZombie(pid) {
				denied++
			}
			continue
		case err != nil:
			continue
		}

		handles := map[fileKey][]Handle{}
		for _, f := range files {
			if !keep(pid, f) {
				continue
			}
			h, err := readHandle(pid, f.fd)
			if err != nil || opts.WritersOnly && !h.Mode.Writes() {
				continue
			}
			handles[f.key()] = append(handles[f.key()], h)
		}
		if len(handles) == 0 {
			continue
		}
		p, err := readProcess(pid, userNames)
		if err != nil {
			continue
		}
		for k, hs := range handles {
			slices.SortFunc(hs, func(a, b Handle) int { return a.FD - b.FD })
			found[k] = append(found[k], Match{Process: p, Handles: hs})
		}
	}
	for _, ms := range found {
		slices.SortFunc(ms, func(a, b Match) int { return a.Process.PID - b.Process.PID })
	}
	return found, denied, nil
}

func descriptorsOf(pid int) ([]descriptor, error) {
	dir := proc.Path(pid, "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	descs := make([]descriptor, 0, len(entries))
	for _, e := range entries {
		fd, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		// Stat follows the fd link to the open file itself, even when the
		// name in the link is stale or gone.
		f := descriptor{fd: fd}
		if err := syscall.Stat(filepath.Join(dir, e.Name()), &f.st); err != nil {
			continue
		}
		descs = append(descs, f)
	}
	return descs, nil
}

// Kernel threads and zombies always deny access to their descriptors, but
// hold no files, so they are not worth a warning.
func isKernelThreadOrZombie(pid int) bool {
	cmdline, err := proc.ReadCmdline(pid)
	return err == nil && len(cmdline) == 0
}
