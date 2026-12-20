package advise

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/rrchelbi/fessup/internal/origin"
)

// Reopen suggests how to make writers still writing to a rotated file open
// the one now at its name, log, rather than stop them; then the old file
// stops growing and can be compressed or removed.
func Reopen(writers []Writer, log string) []Advice {
	return systemEnv().reopen(writers, log)
}

func (e env) reopen(writers []Writer, log string) []Advice {
	advice := []Advice{}
	for _, ws := range grouped(writers) {
		running := slices.DeleteFunc(slices.Clone(ws), func(w Writer) bool { return w.Exited })
		if len(running) == 0 {
			continue
		}
		o := ws[0].Origin
		a := Advice{Origin: o.String(), PIDs: pidsOf(running), Commands: []string{}}
		switch {
		case o.Kind == origin.KindService || o.Kind == origin.KindUserService:
			e.reopenService(&a, o, running[0])
		case o.Kind == origin.KindContainer && (o.Runtime == "docker" || o.Runtime == "podman") && o.ContainerID != "":
			a.Commands = []string{e.sudoUnlessOwner(running) + o.Runtime + " restart " + o.ContainerID[:12]}
		default:
			e.reopenProcesses(&a, running, log)
		}
		advice = append(advice, a)
	}
	if note, ok := e.logrotateNote(log); ok {
		advice = append(advice, Advice{Origin: "logrotate", PIDs: []int{}, Commands: []string{}, Notes: []string{note}})
	}
	return advice
}

func (e env) reopenService(a *Advice, o origin.Origin, w Writer) {
	systemctl, scope := e.systemctl(o, w.Process)
	if e.unitProperties(scope, o.Unit, "CanReload")["CanReload"] == "yes" {
		a.Commands = []string{systemctl + " reload " + o.Unit}
		return
	}
	a.Commands = []string{systemctl + " restart " + o.Unit}
	a.Notes = []string{o.Unit + " cannot be reloaded, so only a restart makes it open the log again."}
}

// Most daemons take SIGHUP as the cue to reopen their logs, but a process
// that does not handle it is killed by it. A child that does not handle it
// only holds the log because it inherited it, like sleep from a shell
// script, and is left to its parent.
func (e env) reopenProcesses(a *Advice, writers []Writer, log string) {
	var hup, other []string
	catches := map[int]bool{}
	for _, w := range writers {
		st, err := e.status(w.Process.PID)
		catches[w.Process.PID] = err == nil && st.Catches(unix.SIGHUP)
	}
	for _, w := range writers {
		pid := strconv.Itoa(w.Process.PID)
		switch {
		case catches[w.Process.PID]:
			hup = append(hup, pid)
		case !catches[w.Process.PPID]:
			other = append(other, pid)
		}
	}
	if len(hup) > 0 {
		a.Commands = []string{e.sudoUnlessOwner(writers) + "kill -HUP " + strings.Join(hup, " ")}
		a.Notes = append(a.Notes, "It handles SIGHUP, which usually makes a program reopen its log; check that "+log+" grows afterwards.")
	}
	if len(other) > 0 {
		label := "PID"
		if len(other) > 1 {
			label = "PIDs"
		}
		a.Notes = append(a.Notes, fmt.Sprintf("%s %s cannot be told to reopen it: SIGHUP would kill it. Restart it to make it write to %s.",
			label, strings.Join(other, " "), log))
	}
}

type logrotateStanza struct {
	file         string
	patterns     []string
	copytruncate bool
	postrotate   bool
}

func (e env) logrotateNote(log string) (string, bool) {
	s, ok := e.findLogrotateStanza(log)
	switch {
	case !ok || s.copytruncate:
		return "", false
	case s.postrotate:
		return fmt.Sprintf("%s rotates it (%s) with a postrotate script, which did not make it reopen the log: check that script.",
			s.file, strings.Join(s.patterns, " ")), true
	}
	return fmt.Sprintf("%s rotates it (%s) but does not make it reopen the log, so this happens on every rotation. "+
		"Add copytruncate to that entry, or a postrotate script that runs the command above.",
		s.file, strings.Join(s.patterns, " ")), true
}

func (e env) findLogrotateStanza(log string) (logrotateStanza, bool) {
	files := []string{"/etc/logrotate.conf"}
	if more, err := e.glob("/etc/logrotate.d/*"); err == nil {
		files = append(files, more...)
	}
	for _, f := range files {
		b, err := e.readFile(f)
		if err != nil {
			continue
		}
		for _, s := range parseLogrotate(f, string(b)) {
			if slices.ContainsFunc(s.patterns, func(p string) bool { ok, _ := filepath.Match(p, log); return ok }) {
				return s, true
			}
		}
	}
	return logrotateStanza{}, false
}

// parseLogrotate reads just enough of a logrotate config: which files each
// entry covers, and whether it copies and truncates them or runs a
// postrotate script.
func parseLogrotate(file, conf string) []logrotateStanza {
	var stanzas []logrotateStanza
	var patterns []string
	var cur *logrotateStanza
	inScript := false
	for line := range strings.Lines(conf) {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if inScript {
			inScript = fields[0] != "endscript"
			continue
		}
		if cur != nil {
			switch fields[0] {
			case "}":
				stanzas = append(stanzas, *cur)
				cur = nil
			case "copytruncate":
				cur.copytruncate = true
			case "postrotate":
				cur.postrotate, inScript = true, true
			case "prerotate", "firstaction", "lastaction", "preremove":
				inScript = true
			}
			continue
		}
		opens := fields[len(fields)-1] == "{"
		if opens {
			fields = fields[:len(fields)-1]
		}
		if len(fields) > 0 && (strings.HasPrefix(fields[0], "/") || strings.HasPrefix(fields[0], `"`)) {
			for _, f := range fields {
				patterns = append(patterns, strings.Trim(f, `"'`))
			}
		} else if len(fields) > 0 {
			patterns = nil
		}
		if opens {
			cur = &logrotateStanza{file: file, patterns: patterns}
			patterns = nil
		}
	}
	return stanzas
}
