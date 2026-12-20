package scan

import (
	"cmp"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/rrchelbi/fessup/internal/proc"
)

type DeletedResult struct {
	Files  []Result `json:"files"`
	Denied int      `json:"denied"`
}

// Deleted finds regular files that have been deleted but are still held open.
// Their space is only freed when the last process closes them, which is why
// df can report a full disk that du cannot account for.
func Deleted(opts Options) (DeletedResult, error) {
	targets := map[fileKey]Target{}
	found, denied, err := collect(opts, func(pid int, f descriptor) bool {
		if f.st.Mode&syscall.S_IFMT != syscall.S_IFREG || f.st.Nlink != 0 {
			return false
		}
		if _, seen := targets[f.key()]; !seen {
			name, ok := deletedName(pid, f.fd)
			if !ok {
				return false
			}
			t := targetOf(name, &f.st)
			t.Deleted = true
			targets[f.key()] = t
		}
		return true
	})
	if err != nil {
		return DeletedResult{}, err
	}
	// Only files found through a descriptor count: a deleted file that is
	// only mapped is nearly always a library replaced by an upgrade, and
	// its holders need a restart, not an investigation.
	if err := addMappings(found, targets, opts); err != nil {
		return DeletedResult{}, err
	}

	res := DeletedResult{Files: []Result{}, Denied: denied}
	for k, matches := range found {
		res.Files = append(res.Files, Result{Target: targets[k], Matches: matches})
	}
	slices.SortFunc(res.Files, func(a, b Result) int {
		return cmp.Or(cmp.Compare(b.Target.DiskUsage, a.Target.DiskUsage), cmp.Compare(a.Target.Path, b.Target.Path))
	})
	return res, nil
}

// deletedName reads the name a deleted file had. memfd files are anonymous
// memory, not disk space, so they are left out.
func deletedName(pid, fd int) (string, bool) {
	link, err := os.Readlink(proc.Path(pid, "fd", strconv.Itoa(fd)))
	if err != nil || strings.HasPrefix(link, "/memfd:") {
		return "", false
	}
	return strings.TrimSuffix(link, " (deleted)"), true
}
