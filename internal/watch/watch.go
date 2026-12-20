// Package watch catches the processes that write to files while it runs,
// including those that exit too quickly for a scan to see. It uses fanotify,
// which only root may use this way.
package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/scan"
)

var ErrNeedsRoot = errors.New("fanotify needs root")

type Writer struct {
	Process scan.Process  `json:"process"`
	Origin  origin.Origin `json:"origin"`
	Files   []string      `json:"files"`
	// ModifyEvents undercounts writes: the kernel merges a process's
	// writes to a file while they wait to be read.
	ModifyEvents int       `json:"modify_events"`
	First        time.Time `json:"first"`
	Last         time.Time `json:"last"`
}

type Result struct {
	Writers []Writer `json:"writers"`
	Seconds float64  `json:"seconds"`
	// Unidentified counts writers that exited before they could be looked
	// at. A writer that opened the file waits to be identified, so these
	// inherited it already open, from a parent such as the shell that runs
	// `date >> file`, or opened it before the watch began.
	Unidentified int `json:"unidentified"`
	// UnidentifiedFiles says, for each file they wrote to, who opened it
	// during the watch: the likely parents of those writers.
	UnidentifiedFiles []UnidentifiedFile `json:"unidentified_files"`
	// Overflowed means the kernel dropped events, so writers may be missing.
	Overflowed bool `json:"overflowed"`
}

type UnidentifiedFile struct {
	File     string   `json:"file"`
	Writers  int      `json:"writers"`
	OpenedBy []Opener `json:"opened_by"`
}

type Opener struct {
	Process scan.Process  `json:"process"`
	Origin  origin.Origin `json:"origin"`
}

// Hooks let a caller show progress while a watch runs; either may be nil.
type Hooks struct {
	// Started is called once the watch is in place.
	Started func()
	// Writer is called once per writer, as soon as it is first seen.
	Writer func(Writer)
}

// Watch reports who writes to path, a file or every file under a directory,
// until ctx ends or, if duration is not 0, for that long.
//
// Every open of a watched file waits while its process is identified, so
// even one that writes and exits at once is caught with its origin.
func Watch(ctx context.Context, path string, duration time.Duration, hooks Hooks) (Result, error) {
	fd, err := unix.FanotifyInit(unix.FAN_CLASS_CONTENT|unix.FAN_CLOEXEC|unix.FAN_NONBLOCK,
		unix.O_RDONLY|unix.O_LARGEFILE|unix.O_CLOEXEC)
	if errors.Is(err, unix.EPERM) {
		return Result{}, ErrNeedsRoot
	} else if err != nil {
		return Result{}, fmt.Errorf("fanotify: %w", err)
	}
	defer unix.Close(fd)
	if err := mark(fd, path); err != nil {
		return Result{}, err
	}

	if hooks.Started != nil {
		hooks.Started()
	}
	if duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, duration)
		defer cancel()
	}
	w := newWatcher(fd)
	w.onWriter = hooks.Writer
	start := time.Now()
	err = w.loop(ctx)
	w.handlers.Wait()
	if err != nil {
		return Result{}, err
	}
	return w.result(time.Since(start)), nil
}

const (
	events   = unix.FAN_OPEN_PERM | unix.FAN_MODIFY
	metaSize = int(unsafe.Sizeof(unix.FanotifyEventMetadata{}))
)

// mark watches a file, or each directory under one for events on the files
// in it. Directories created during the watch are not covered.
func mark(fd int, path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return markOne(fd, path, events)
	}
	return filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		return markOne(fd, p, events|unix.FAN_EVENT_ON_CHILD)
	})
}

func markOne(fd int, path string, mask uint64) error {
	err := unix.FanotifyMark(fd, unix.FAN_MARK_ADD, mask, unix.AT_FDCWD, path)
	if errors.Is(err, unix.ENOSPC) {
		return fmt.Errorf("too many directories to watch under %s (see fs.fanotify.max_user_marks); pick a narrower one", path)
	} else if err != nil {
		return fmt.Errorf("watch %s: %w", path, err)
	}
	return nil
}

func newWatcher(fd int) *watcher {
	return &watcher{fd: fd, self: os.Getpid(), procs: map[int]*seen{},
		openers: map[string][]int{}, missed: map[string]int{}}
}

type watcher struct {
	fd       int
	self     int
	onWriter func(Writer)
	handlers sync.WaitGroup

	mu           sync.Mutex
	procs        map[int]*seen
	order        []int
	unidentified int
	overflowed   bool
	// openers and missed hold, per file, the PIDs identified opening it and
	// the number of writers that could not be.
	openers map[string][]int
	missed  map[string]int
}

// seen is a process identified once, when it first opens or modifies a file.
type seen struct {
	once   sync.Once
	ok     bool
	writer Writer
	wrote  bool
	missed []string
}

func (w *watcher) loop(ctx context.Context) error {
	return readEvents(ctx, w.fd, w.dispatch)
}

func readEvents(ctx context.Context, fd int, handle func(unix.FanotifyEventMetadata)) error {
	buf := make([]byte, 64*1024)
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for ctx.Err() == nil {
		n, err := unix.Poll(pfd, 100)
		if errors.Is(err, unix.EINTR) || n == 0 {
			continue
		} else if err != nil {
			return fmt.Errorf("fanotify: %w", err)
		}
		n, err = unix.Read(fd, buf)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
			continue
		} else if err != nil {
			return fmt.Errorf("fanotify: %w", err)
		}
		for off := 0; off+metaSize <= n; {
			meta := *(*unix.FanotifyEventMetadata)(unsafe.Pointer(&buf[off]))
			if int(meta.Event_len) < metaSize {
				return fmt.Errorf("fanotify: malformed event")
			}
			off += int(meta.Event_len)
			handle(meta)
		}
	}
	return nil
}

// dispatch answers fessup's own opens at once and hands every other event
// to its own goroutine. Identifying a process opens files such as
// /etc/passwd; if those are watched too, waiting here would deadlock.
func (w *watcher) dispatch(meta unix.FanotifyEventMetadata) {
	if meta.Mask&unix.FAN_Q_OVERFLOW != 0 {
		w.mu.Lock()
		w.overflowed = true
		w.mu.Unlock()
	}
	if meta.Fd < 0 {
		return
	}
	if int(meta.Pid) == w.self {
		w.finish(meta)
		return
	}
	w.handlers.Go(func() {
		defer w.finish(meta)
		w.handle(meta, time.Now())
	})
}

// finish lets a waiting open go ahead. It must happen for every permission
// event, or the process opening the file hangs until fessup exits.
func (w *watcher) finish(meta unix.FanotifyEventMetadata) {
	if meta.Mask&unix.FAN_OPEN_PERM != 0 {
		resp := unix.FanotifyResponse{Fd: meta.Fd, Response: unix.FAN_ALLOW}
		_, _ = unix.Write(w.fd, unsafe.Slice((*byte)(unsafe.Pointer(&resp)), unsafe.Sizeof(resp)))
	}
	unix.Close(int(meta.Fd))
}

func (w *watcher) handle(meta unix.FanotifyEventMetadata, at time.Time) {
	pid := int(meta.Pid)
	w.mu.Lock()
	s, ok := w.procs[pid]
	if !ok {
		s = &seen{}
		w.procs[pid] = s
	}
	w.mu.Unlock()

	s.once.Do(func() {
		p, err := scan.Describe(pid)
		if err != nil {
			return
		}
		o, err := origin.Detect(pid)
		if err != nil {
			return
		}
		s.ok, s.writer = true, Writer{Process: p, Origin: o, Files: []string{}}
	})

	file, _ := os.Readlink("/proc/self/fd/" + strconv.Itoa(int(meta.Fd)))
	w.mu.Lock()
	defer w.mu.Unlock()
	if meta.Mask&unix.FAN_OPEN_PERM != 0 && s.ok && !slices.Contains(w.openers[file], pid) {
		w.openers[file] = append(w.openers[file], pid)
	}
	if meta.Mask&unix.FAN_MODIFY == 0 {
		return
	}
	if !s.ok {
		if !s.wrote {
			s.wrote = true
			w.unidentified++
		}
		if !slices.Contains(s.missed, file) {
			s.missed = append(s.missed, file)
			w.missed[file]++
		}
		return
	}
	wr := &s.writer
	first := !s.wrote
	if first {
		s.wrote = true
		wr.First = at
		w.order = append(w.order, pid)
	}
	wr.ModifyEvents++
	if at.After(wr.Last) {
		wr.Last = at
	}
	if !slices.Contains(wr.Files, file) {
		wr.Files = append(wr.Files, file)
	}
	if first && w.onWriter != nil {
		w.onWriter(*wr)
	}
}

func (w *watcher) result(took time.Duration) Result {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := Result{Writers: []Writer{}, Seconds: took.Seconds(), Unidentified: w.unidentified, Overflowed: w.overflowed}
	for _, pid := range w.order {
		wr := w.procs[pid].writer
		slices.Sort(wr.Files)
		r.Writers = append(r.Writers, wr)
	}
	slices.SortStableFunc(r.Writers, func(a, b Writer) int { return a.First.Compare(b.First) })

	r.UnidentifiedFiles = []UnidentifiedFile{}
	for file, n := range w.missed {
		u := UnidentifiedFile{File: file, Writers: n, OpenedBy: []Opener{}}
		for _, pid := range w.openers[file] {
			wr := w.procs[pid].writer
			u.OpenedBy = append(u.OpenedBy, Opener{Process: wr.Process, Origin: wr.Origin})
		}
		r.UnidentifiedFiles = append(r.UnidentifiedFiles, u)
	}
	slices.SortFunc(r.UnidentifiedFiles, func(a, b UnidentifiedFile) int { return strings.Compare(a.File, b.File) })
	return r
}
