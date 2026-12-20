package scan

import (
	"os/user"
	"strconv"
	"sync"
	"syscall"

	"github.com/rrchelbi/fessup/internal/proc"
)

func readHandle(pid, fd int) (Handle, error) {
	info, err := proc.ReadFDInfo(pid, fd)
	if err != nil {
		return Handle{}, err
	}
	return handleFrom(fd, info), nil
}

func handleFrom(fd int, info proc.FDInfo) Handle {
	h := Handle{FD: fd, Pos: info.Pos, Append: info.Flags&syscall.O_APPEND != 0}
	switch info.Flags & syscall.O_ACCMODE {
	case syscall.O_WRONLY:
		h.Mode = ModeWrite
	case syscall.O_RDWR:
		h.Mode = ModeReadWrite
	default:
		h.Mode = ModeRead
	}
	return h
}

func readProcess(pid int, userNames map[int]string) (Process, error) {
	st, err := proc.ReadStatus(pid)
	if err != nil {
		return Process{}, err
	}
	p := Process{PID: pid, PPID: st.PPID, UID: st.UID, Comm: st.Comm}
	p.Cmdline, _ = proc.ReadCmdline(pid)

	name, ok := userNames[p.UID]
	if !ok {
		name = strconv.Itoa(p.UID)
		if u, err := user.LookupId(name); err == nil {
			name = u.Username
		}
		userNames[p.UID] = name
	}
	p.User = name
	return p, nil
}

var (
	describeMu    sync.Mutex
	describeNames = map[int]string{}
)

// Describe reads one process's details. It is safe for concurrent use.
func Describe(pid int) (Process, error) {
	describeMu.Lock()
	defer describeMu.Unlock()
	return readProcess(pid, describeNames)
}
