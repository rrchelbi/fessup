// Package origin works out what started a process. It combines two signals:
// the cgroup, which survives reparenting and names services and containers,
// and the parent chain, which shows how the process was launched (cron, SSH,
// a shell) but is cut short once a parent exits.
package origin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/rrchelbi/fessup/internal/proc"
)

type Kind string

const (
	KindService     Kind = "service"
	KindUserService Kind = "user-service"
	KindContainer   Kind = "container"
	KindCron        Kind = "cron"
	KindSSH         Kind = "ssh"
	KindManual      Kind = "manual"
	KindUnknown     Kind = "unknown"
)

type Ancestor struct {
	PID  int    `json:"pid"`
	Comm string `json:"comm"`
}

type Origin struct {
	Kind        Kind   `json:"kind"`
	Unit        string `json:"unit,omitempty"`
	ContainerID string `json:"container_id,omitempty"`
	Runtime     string `json:"runtime,omitempty"`
	Multiplexer string `json:"multiplexer,omitempty"`
	Scheduler   string `json:"scheduler,omitempty"`
	// JobPID is the process the scheduler started, usually sh -c with the
	// crontab command as its argument.
	JobPID int `json:"job_pid,omitempty"`
	// JobCmdline is kept because a short job is gone by the time the advice
	// is written.
	JobCmdline []string   `json:"job_cmdline,omitempty"`
	Chain      []Ancestor `json:"chain"`
}

func (o Origin) String() string {
	switch o.Kind {
	case KindService:
		return "service " + o.Unit
	case KindUserService:
		return "user service " + o.Unit
	case KindContainer:
		if o.ContainerID == "" {
			return "container"
		}
		return o.Runtime + " " + o.ContainerID[:12]
	case KindManual:
		if o.Multiplexer != "" {
			return "manual (" + o.Multiplexer + ")"
		}
		return "manual"
	case KindUnknown:
		if o.Unit != "" {
			return "unknown (" + o.Unit + ")"
		}
	}
	return string(o.Kind)
}

const maxChainDepth = 64

// Detect fails only when the process itself is gone. Ancestors that exit
// meanwhile just shorten the chain.
func Detect(pid int) (Origin, error) {
	st, err := proc.ReadStatus(pid)
	if err != nil {
		return Origin{}, err
	}
	cgroupFile, err := os.ReadFile(proc.Path(pid, "cgroup"))
	if err != nil {
		return Origin{}, err
	}
	cg := parseCgroup(string(cgroupFile))
	self := Ancestor{PID: pid, Comm: st.Comm}
	o := classify(self, cg, ancestors(st.PPID), loginService(cg.unit))
	if o.JobPID != 0 {
		o.JobCmdline, _ = proc.ReadCmdline(o.JobPID)
	}
	return o, nil
}

func ancestors(pid int) []Ancestor {
	chain := []Ancestor{}
	for pid > 0 && len(chain) < maxChainDepth {
		st, err := proc.ReadStatus(pid)
		if err != nil {
			break
		}
		chain = append(chain, Ancestor{PID: pid, Comm: st.Comm})
		pid = st.PPID
	}
	return chain
}

const sessionsDir = "/run/systemd/sessions"

// loginService returns the PAM service that opened a logind session, such as
// sshd. It identifies an SSH login even after the job was reparented away
// from sshd.
func loginService(unit string) string {
	id, ok := strings.CutPrefix(unit, "session-")
	if !ok {
		return ""
	}
	id, ok = strings.CutSuffix(id, ".scope")
	if !ok || strings.ContainsRune(id, '/') {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(sessionsDir, id))
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(b)) {
		if service, ok := strings.CutPrefix(strings.TrimSpace(line), "SERVICE="); ok {
			return service
		}
	}
	return ""
}

// The order matters. Cron jobs and SSH logins often run inside cron.service
// or ssh.service when pam_systemd is not used, so the parent chain must be
// checked before the unit is taken to be a service.
func classify(self Ancestor, cg cgroup, chain []Ancestor, loginService string) Origin {
	comm := self.Comm
	o := Origin{Kind: KindUnknown, Unit: cg.unit, Chain: chain}
	multiplexer := multiplexerIn(chain)
	switch {
	case cg.containerID != "":
		o.Kind, o.ContainerID, o.Runtime = KindContainer, cg.containerID, cg.runtime
	case hasAncestor(chain, isContainerShim):
		o.Kind = KindContainer
	case !isCron(comm) && (hasAncestor(chain, isCron) || isCron(loginService)):
		o.Kind = KindCron
		o.Scheduler, o.JobPID = cronJob(self, chain)
		if o.Scheduler == "" {
			o.Scheduler = loginService
		}
	case !isSSHD(comm) && (hasAncestor(chain, isSSHD) || isSSHD(loginService)) &&
		multiplexer == "":
		o.Kind = KindSSH
	case strings.HasSuffix(cg.unit, ".service"):
		o.Kind = KindService
		if cg.underUserManager {
			o.Kind = KindUserService
		}
	case multiplexer != "":
		o.Kind, o.Multiplexer = KindManual, multiplexer
	case hasAncestor(chain, isShell),
		strings.HasPrefix(cg.unit, "session-"),
		cg.underUserManager && strings.HasSuffix(cg.unit, ".scope"):
		o.Kind = KindManual
	}
	return o
}

func hasAncestor(chain []Ancestor, match func(comm string) bool) bool {
	return slices.ContainsFunc(chain, func(a Ancestor) bool { return match(a.Comm) })
}

// The kernel truncates comm to 15 characters, so containerd-shim-runc-v2
// shows up as containerd-shim.
func isContainerShim(comm string) bool {
	return strings.HasPrefix(comm, "containerd-shim") || comm == "conmon"
}

// cronJob finds the scheduler and the process it forked for the job. The
// nearest cron ancestor is the per-job copy of the daemon.
func cronJob(self Ancestor, chain []Ancestor) (scheduler string, jobPID int) {
	i := slices.IndexFunc(chain, func(a Ancestor) bool { return isCron(a.Comm) })
	switch {
	case i < 0:
		return "", 0
	case i == 0:
		return chain[0].Comm, self.PID
	}
	return chain[i].Comm, chain[i-1].PID
}

func isCron(comm string) bool {
	return comm == "cron" || comm == "crond" || comm == "anacron" || comm == "atd"
}

// OpenSSH 9.8 moved sessions into a separate sshd-session binary.
func isSSHD(comm string) bool {
	return comm == "sshd" || comm == "sshd-session"
}

// A tmux or screen server detaches from the login that started it, so its
// jobs outlive that login and must not be labelled with it.
func multiplexerIn(chain []Ancestor) string {
	for _, a := range chain {
		switch {
		case strings.HasPrefix(a.Comm, "tmux"):
			return "tmux"
		case strings.EqualFold(a.Comm, "screen"):
			return "screen"
		}
	}
	return ""
}

var shells = []string{"bash", "zsh", "fish", "sh", "dash", "ksh", "tcsh", "csh"}

func isShell(comm string) bool {
	return slices.Contains(shells, comm)
}
