package scan

import (
	"cmp"
	"io/fs"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

type LargeFile struct {
	Target
	Modified time.Time `json:"modified"`
}

type LargeDirectory struct {
	Path string `json:"path"`
	// Files and DiskUsage count only the files directly in it, not in its
	// subdirectories, so a directory full of logs stands out from its
	// parents.
	Files     int   `json:"files"`
	DiskUsage int64 `json:"disk_usage"`
}

type LargestResult struct {
	Files       []LargeFile      `json:"files"`
	Directories []LargeDirectory `json:"directories"`
	// Scanned and ScannedBytes count every regular file seen, each hard
	// link once.
	Scanned      int   `json:"scanned"`
	ScannedBytes int64 `json:"scanned_bytes"`
	// Unreadable counts subdirectories that could not be listed.
	Unreadable int `json:"unreadable_dirs"`
}

// Largest walks roots, not descending into the directories in skip, and
// keeps the n files and the n directories that use the most disk space.
// Space is what the file's blocks take, so a sparse file counts for what
// it really uses.
func Largest(roots, skip []string, n int) (LargestResult, error) {
	skipped := map[string]bool{}
	for _, s := range skip {
		skipped[s] = true
	}
	res := LargestResult{}
	seen := map[fileKey]bool{}
	dirs := map[string]*LargeDirectory{}
	var files []LargeFile
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil && path == root:
				return err
			case err != nil:
				res.Unreadable++
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			case d.IsDir() && path != root && (skipped[path] || slices.Contains(roots, path)):
				// The other roots are walked on their own.
				return fs.SkipDir
			case !d.Type().IsRegular():
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			st, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return nil
			}
			t := targetOf(path, st)
			if k := (fileKey{t.Dev, t.Ino}); seen[k] {
				return nil
			} else if st.Nlink > 1 {
				seen[k] = true
			}
			res.Scanned++
			res.ScannedBytes += t.DiskUsage

			dir := filepath.Dir(path)
			ld := dirs[dir]
			if ld == nil {
				ld = &LargeDirectory{Path: dir}
				dirs[dir] = ld
			}
			ld.Files++
			ld.DiskUsage += t.DiskUsage

			files = append(files, LargeFile{Target: t, Modified: info.ModTime()})
			// Keep memory bounded on a walk of millions of files.
			if len(files) >= 4*n {
				files = largestFirst(files, n)
			}
			return nil
		})
		if err != nil {
			return LargestResult{}, err
		}
	}
	res.Files = largestFirst(files, n)

	all := make([]LargeDirectory, 0, len(dirs))
	for _, d := range dirs {
		all = append(all, *d)
	}
	slices.SortFunc(all, func(a, b LargeDirectory) int {
		return cmp.Or(cmp.Compare(b.DiskUsage, a.DiskUsage), cmp.Compare(a.Path, b.Path))
	})
	res.Directories = all[:min(n, len(all))]
	return res, nil
}

func largestFirst(files []LargeFile, n int) []LargeFile {
	slices.SortFunc(files, func(a, b LargeFile) int {
		return cmp.Or(cmp.Compare(b.DiskUsage, a.DiskUsage), cmp.Compare(a.Path, b.Path))
	})
	return slices.Clip(files[:min(n, len(files))])
}

// Holders finds the processes holding each of targets open or mapping it,
// in the order given; a target no process holds gets no matches.
func Holders(targets []Target, opts Options) ([]Result, int, error) {
	byKey := make(map[fileKey]Target, len(targets))
	for _, t := range targets {
		byKey[fileKey{t.Dev, t.Ino}] = t
	}
	found, denied, err := collect(opts, func(_ int, f descriptor) bool {
		_, ok := byKey[f.key()]
		return ok
	})
	if err != nil {
		return nil, 0, err
	}
	if err := addMappings(found, byKey, opts); err != nil {
		return nil, 0, err
	}
	res := make([]Result, len(targets))
	for i, t := range targets {
		matches := found[fileKey{t.Dev, t.Ino}]
		if matches == nil {
			matches = []Match{}
		}
		res[i] = Result{Target: t, Matches: matches}
	}
	return res, denied, nil
}
