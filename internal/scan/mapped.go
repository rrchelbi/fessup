package scan

import (
	"slices"
	"strings"

	"github.com/rrchelbi/fessup/internal/proc"
)

// Mapped summarizes how a process maps a file into memory. Writes through a
// shared writable mapping change the file with no descriptor and no offset
// to watch, which is how databases and journald often write.
type Mapped struct {
	Regions  int   `json:"regions"`
	Bytes    int64 `json:"bytes"`
	Writable bool  `json:"writable"`
}

type nameKey struct {
	ino  uint64
	path string
}

// addMappings adds to found the processes that map one of targets into
// memory. A mapping names the device of the filesystem itself, which on btrfs
// differs from the one stat reports for a subvolume, so a mapping with the
// right inode and name also counts.
func addMappings(found map[fileKey][]Match, targets map[fileKey]Target, opts Options) error {
	pids, err := proc.PIDs()
	if err != nil {
		return err
	}
	byName := make(map[nameKey]fileKey, len(targets))
	for k, t := range targets {
		byName[nameKey{t.Ino, t.Path}] = k
	}
	keyOf := func(m proc.Mapping) (fileKey, bool) {
		k := fileKey{m.Dev, m.Ino}
		if _, ok := targets[k]; ok {
			return k, true
		}
		k, ok := byName[nameKey{m.Ino, strings.TrimSuffix(m.Path, " (deleted)")}]
		return k, ok
	}

	userNames := map[int]string{}
	for _, pid := range pids {
		maps, err := proc.ReadFileMappings(pid)
		if err != nil {
			continue
		}
		mapped := map[fileKey]*Mapped{}
		for _, m := range maps {
			k, ok := keyOf(m)
			if !ok {
				continue
			}
			mp := mapped[k]
			if mp == nil {
				mp = &Mapped{}
				mapped[k] = mp
			}
			mp.Regions++
			mp.Bytes += int64(m.End - m.Start)
			mp.Writable = mp.Writable || m.SharedWritable()
		}
		var p *Process
		for k, mp := range mapped {
			if opts.WritersOnly && !mp.Writable {
				continue
			}
			ms := found[k]
			if i := slices.IndexFunc(ms, func(m Match) bool { return m.Process.PID == pid }); i >= 0 {
				ms[i].Mapped = mp
				continue
			}
			if p == nil {
				read, err := readProcess(pid, userNames)
				if err != nil {
					break
				}
				p = &read
			}
			found[k] = append(ms, Match{Process: *p, Handles: []Handle{}, Mapped: mp})
		}
	}
	for _, ms := range found {
		slices.SortFunc(ms, func(a, b Match) int { return a.Process.PID - b.Process.PID })
	}
	return nil
}
