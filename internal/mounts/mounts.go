// Package mounts lists the filesystems mounted at or below a path, keeping
// those that hold files people write: disks, and tmpfs outside /dev and
// /run. Kernel filesystems, read-only images and network shares are left out.
package mounts

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type Mount struct {
	ID     int `json:"-"`
	Parent int `json:"-"`
	// Point is where it is mounted.
	Point  string `json:"mount_point"`
	Dev    uint64 `json:"dev"`
	FSType string `json:"fs_type"`
	Source string `json:"source"`
}

// Holding gives the mount that path is on, and Below the other filesystems
// mounted under path, one mount per filesystem, outermost first.
type Result struct {
	Holding Mount   `json:"holding"`
	Below   []Mount `json:"below"`
	// Skipped are the mount points under path left out: kernel
	// filesystems, images, shares, and second mounts of a filesystem
	// already listed.
	Skipped []string `json:"skipped"`
}

func (r Result) All() []Mount { return append([]Mount{r.Holding}, r.Below...) }

const mountinfo = "/proc/self/mountinfo"

// Under reads the mounts of fessup's own mount namespace. path must be
// absolute.
func Under(path string) (Result, error) {
	b, err := os.ReadFile(mountinfo)
	if err != nil {
		return Result{}, err
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return under(Parse(string(b)), path), nil
}

func under(all []Mount, path string) Result {
	var r Result
	best := -1
	for _, m := range all {
		if isUnder(path, m.Point) && len(m.Point) > best {
			r.Holding, best = m, len(m.Point)
		}
	}
	seen := map[string]bool{key(r.Holding): true}
	visible := visibleMounts(all)
	for _, m := range all {
		if !visible[m.ID] || m.Point == r.Holding.Point || !isUnder(m.Point, path) {
			continue
		}
		if !Writable(m) || seen[key(m)] {
			r.Skipped = append(r.Skipped, m.Point)
			continue
		}
		seen[key(m)] = true
		r.Below = append(r.Below, m)
	}
	slices.SortStableFunc(r.Below, func(a, b Mount) int { return strings.Count(a.Point, "/") - strings.Count(b.Point, "/") })
	return r
}

// visibleMounts leaves out the mounts hidden by a later one on the same
// point, and those mounted on a hidden one.
func visibleMounts(all []Mount) map[int]bool {
	top := map[string]int{}
	byID := map[int]Mount{}
	for _, m := range all {
		top[m.Point] = m.ID
		byID[m.ID] = m
	}
	visible := map[int]bool{}
	for _, m := range all {
		ok := true
		for cur, depth := m, 0; ok && depth < len(all); depth++ {
			ok = top[cur.Point] == cur.ID
			parent, found := byID[cur.Parent]
			if !found || parent.ID == cur.ID {
				break
			}
			cur = parent
		}
		visible[m.ID] = ok
	}
	return visible
}

// key tells filesystems apart. Mounts of one block device share one
// filesystem, such as btrfs subvolumes, though each has its own device
// number.
func key(m Mount) string {
	if strings.HasPrefix(m.Source, "/dev/") {
		return m.Source
	}
	return "dev:" + strconv.FormatUint(m.Dev, 10)
}

var diskTypes = []string{
	"ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "bcachefs", "f2fs", "jfs", "reiserfs", "nilfs2",
	"vfat", "exfat", "ntfs", "ntfs3", "fuseblk",
}

// Writable says whether m holds files people write, as opposed to a kernel
// filesystem, a read-only image such as a snap, or a network share whose
// writes happen elsewhere.
func Writable(m Mount) bool {
	if m.FSType == "tmpfs" {
		return !isUnder(m.Point, "/dev") && !isUnder(m.Point, "/run")
	}
	return slices.Contains(diskTypes, m.FSType)
}

func isUnder(path, dir string) bool {
	return dir == "/" || path == dir || strings.HasPrefix(path, dir+"/")
}

// Parse reads /proc/<pid>/mountinfo: ID, parent ID, major:minor, root,
// mount point, options, optional fields, "-", type, source, options.
func Parse(content string) []Mount {
	var all []Mount
	for line := range strings.Lines(content) {
		fields := strings.Fields(line)
		sep := slices.Index(fields, "-")
		if len(fields) < 5 || sep < 6 || len(fields) < sep+3 {
			continue
		}
		major, minor, ok := strings.Cut(fields[2], ":")
		if !ok {
			continue
		}
		maj, err1 := strconv.ParseUint(major, 10, 32)
		mnr, err2 := strconv.ParseUint(minor, 10, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		id, _ := strconv.Atoi(fields[0])
		parent, _ := strconv.Atoi(fields[1])
		all = append(all, Mount{
			ID:     id,
			Parent: parent,
			Point:  unescape(fields[4]),
			Dev:    unix.Mkdev(uint32(maj), uint32(mnr)),
			FSType: fields[sep+1],
			Source: unescape(fields[sep+2]),
		})
	}
	return all
}

// unescape undoes the octal escapes mountinfo uses for space, tab, newline
// and backslash.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
