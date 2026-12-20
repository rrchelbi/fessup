package advise

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/rrchelbi/fessup/internal/origin"
)

var shells = []string{"sh", "bash", "dash", "zsh"}

type crontabEntry struct {
	file string
	line string
	edit string
}

func (e env) adviseCron(a *Advice, o origin.Origin, writers []Writer) {
	a.Commands = []string{e.kill(writers)}
	if o.Scheduler == "atd" {
		a.Notes = []string{"Started by at: atq lists pending jobs and atrm removes them."}
		return
	}

	job := e.cronCommand(o)
	owner := writers[0].Process
	if job == "" {
		a.Notes = []string{"Started by cron: remove its entry with crontab -e, or from /etc/crontab or /etc/cron.d, so it does not run again."}
		return
	}
	entry, ok := e.findCrontabEntry(job, owner.User, owner.UID)
	if !ok {
		a.Notes = []string{"Started by cron as: " + job,
			"Its entry was not found; look in crontab -l -u " + owner.User + ", /etc/crontab and /etc/cron.d."}
		return
	}
	a.Commands = append(a.Commands, entry.edit)
	a.Notes = []string{"Remove this line from " + entry.file + " so it does not run again: " + entry.line}
}

// cronCommand recovers the crontab command from the job's sh -c arguments.
func (e env) cronCommand(o origin.Origin) string {
	args := o.JobCmdline
	if len(args) == 0 && o.JobPID != 0 {
		args, _ = e.cmdline(o.JobPID)
	}
	if len(args) == 0 {
		return ""
	}
	if len(args) >= 3 && args[1] == "-c" && slices.Contains(shells, filepath.Base(args[0])) {
		return args[2]
	}
	return strings.Join(args, " ")
}

// User crontabs are searched before system ones. The spool is only readable
// by root, so for our own jobs crontab -l stands in for it.
func (e env) findCrontabEntry(job, user string, uid int) (crontabEntry, bool) {
	userEdit := "crontab -e"
	if uid != e.euid {
		userEdit = e.sudo() + "crontab -e -u " + user
	}
	userCrontab := "the crontab of " + user
	for _, spool := range []string{"/var/spool/cron/crontabs/" + user, "/var/spool/cron/" + user} {
		if b, err := e.readFile(spool); err == nil {
			if line, ok := lineRunning(string(b), job); ok {
				return crontabEntry{userCrontab, line, userEdit}, true
			}
		}
	}
	if uid == e.euid {
		if out, err := e.run("crontab", "-l"); err == nil {
			if line, ok := lineRunning(out, job); ok {
				return crontabEntry{userCrontab, line, userEdit}, true
			}
		}
	}

	systemFiles, _ := e.glob("/etc/cron.d/*")
	for _, path := range append([]string{"/etc/crontab"}, systemFiles...) {
		if b, err := e.readFile(path); err == nil {
			if line, ok := lineRunning(string(b), job); ok {
				return crontabEntry{path, line, "sudoedit " + path}, true
			}
		}
	}
	return crontabEntry{}, false
}

// cron passes the command up to its first % to the shell, so the job's
// command is a substring of the crontab line.
func lineRunning(crontab, job string) (string, bool) {
	for line := range strings.Lines(crontab) {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && strings.Contains(line, job) {
			return line, true
		}
	}
	return "", false
}
