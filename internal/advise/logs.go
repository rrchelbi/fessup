package advise

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/scan"
)

// A daemon that writes the logs of others, such as dockerd for its
// containers or journald for every service, is not the one to stop: that
// would stop everything it serves. Its log files are recognised by their
// path, and the advice names who the log belongs to, how to empty it and how
// to keep it from growing so much.

type logKind string

const (
	logDocker     logKind = "docker"
	logPodman     logKind = "podman"
	logKubernetes logKind = "kubernetes"
	logJournal    logKind = "journal"
)

type daemonLog struct {
	kind logKind
	path string
	// containerID is set for Docker and Podman.
	containerID string
	// namespace, pod and container are set for Kubernetes.
	namespace, pod, container string
	// volatile is a journal under /run, limited by RuntimeMaxUse rather
	// than SystemMaxUse.
	volatile bool
}

func (l daemonLog) key() string {
	switch l.kind {
	case logDocker, logPodman:
		return string(l.kind) + ":" + l.containerID
	case logKubernetes:
		return fmt.Sprintf("%s:%s/%s/%s", l.kind, l.namespace, l.pod, l.container)
	}
	return fmt.Sprintf("%s:%t", l.kind, l.volatile)
}

var (
	// Docker's root directory can be moved, so only the layout under it is
	// matched: containers/<id>/<id>-json.log for the json-file driver,
	// containers/<id>/local-logs/container.log for local, each with its
	// rotated copies.
	dockerJSONLog  = regexp.MustCompile(`/containers/([0-9a-f]{64})/([0-9a-f]{64})-json\.log(\.\d+)?$`)
	dockerLocalLog = regexp.MustCompile(`/containers/([0-9a-f]{64})/local-logs/container\.log(\.\d+)?$`)
	// Podman's k8s-file driver, written by the container's conmon.
	podmanLog = regexp.MustCompile(`/overlay-containers/([0-9a-f]{64})/userdata/ctr\.log$`)
	// /var/log/pods/<namespace>_<pod>_<uid>/<container>/<restarts>.log;
	// namespace and pod names cannot hold an underscore. kubelet rotates to
	// <restarts>.log.<timestamp>, compressed past the newest.
	kubernetesLog = regexp.MustCompile(`^/var/log/pods/([^_/]+)_([^_/]+)_[^/]+/([^/]+)/\d+\.log(\.[^/]+)?$`)
	// /var/log/journal/<machine-id>[.<namespace>]/*.journal, or under /run
	// when the journal is volatile.
	journalFile = regexp.MustCompile(`^(/var|/run)/log/journal/[0-9a-f]{32}(\.[^/]+)?/[^/]+\.journal~?$`)
)

// recogniseLog says whether a process named comm writing to path is a
// daemon writing someone else's log.
func recogniseLog(path, comm string) (daemonLog, bool) {
	l := daemonLog{path: path}
	if m := dockerJSONLog.FindStringSubmatch(path); m != nil && m[1] == m[2] && comm == "dockerd" {
		l.kind, l.containerID = logDocker, m[1]
		return l, true
	}
	if m := dockerLocalLog.FindStringSubmatch(path); m != nil && comm == "dockerd" {
		l.kind, l.containerID = logDocker, m[1]
		return l, true
	}
	if m := podmanLog.FindStringSubmatch(path); m != nil && comm == "conmon" {
		l.kind, l.containerID = logPodman, m[1]
		return l, true
	}
	if m := kubernetesLog.FindStringSubmatch(path); m != nil && isCRIRuntime(comm) {
		l.kind, l.namespace, l.pod, l.container = logKubernetes, m[1], m[2], m[3]
		return l, true
	}
	// The kernel truncates systemd-journald to 15 characters.
	if m := journalFile.FindStringSubmatch(path); m != nil && comm == "systemd-journal" {
		l.kind, l.volatile = logJournal, m[1] == "/run"
		return l, true
	}
	return daemonLog{}, false
}

// The process that writes a pod's log: containerd for containerd, conmon for
// CRI-O, cri-dockerd or dockerd for Docker.
func isCRIRuntime(comm string) bool {
	return comm == "containerd" || comm == "conmon" || comm == "dockerd" || comm == "cri-dockerd"
}

type logGroup struct {
	log     daemonLog
	writers []Writer
}

// splitLogs takes out the writers that only write logs for others, grouped
// by whose log it is. A daemon also writing a file of its own stays among
// the writers to stop.
func (e env) splitLogs(writers []Writer) (rest []Writer, logs []logGroup) {
	index := map[string]int{}
	for _, w := range writers {
		var found []daemonLog
		for _, f := range w.Files {
			if l, ok := recogniseLog(f, w.Process.Comm); ok {
				found = append(found, l)
			} else if r, err := e.resolve(f); err == nil && r != f {
				if l, ok := recogniseLog(r, w.Process.Comm); ok {
					found = append(found, l)
				}
			}
		}
		if len(found) == 0 || len(found) < len(w.Files) {
			rest = append(rest, w)
			continue
		}
		for _, l := range found {
			i, seen := index[l.key()]
			if !seen {
				i = len(logs)
				index[l.key()] = i
				logs = append(logs, logGroup{log: l})
			}
			if !slices.ContainsFunc(logs[i].writers, func(o Writer) bool { return o.Process.PID == w.Process.PID }) {
				logs[i].writers = append(logs[i].writers, w)
			}
		}
	}
	return rest, logs
}

func (e env) adviseLog(g logGroup) []Advice {
	a := Advice{PIDs: pidsOf(g.writers), Commands: []string{}}
	switch g.log.kind {
	case logDocker:
		e.adviseDockerLog(&a, g)
	case logPodman:
		e.advisePodmanLog(&a, g)
	case logKubernetes:
		e.adviseKubernetesLog(&a, g)
	case logJournal:
		return e.adviseJournal(a, g)
	}
	return []Advice{a}
}

func (e env) truncate(g logGroup) string {
	return e.sudoUnlessOwner(g.writers) + "truncate -s 0 " + shellQuote(g.log.path)
}

func (e env) adviseDockerLog(a *Advice, g logGroup) {
	id := g.log.containerID
	c, ok := e.inspectDocker(id)
	a.Origin = "log of docker " + c.name + ", written by dockerd"
	if ok {
		a.Commands = c.stopCommands()
	} else {
		a.Commands = []string{"docker stop " + c.name}
	}
	a.Commands = append(a.Commands, e.truncate(g))
	a.Notes = append(a.Notes, fmt.Sprintf("dockerd writes what container %s prints: stopping docker itself would stop every container. "+
		"Stop %s, or empty its log with truncate, which leaves the container running and docker logs working.", c.name, c.name))
	if !ok {
		return
	}
	a.Notes = append(a.Notes, c.notes()...)
	switch {
	case c.logDriver != "json-file":
	case c.maxSize != "":
		files := cmp.Or(c.maxFile, "1")
		a.Notes = append(a.Notes, fmt.Sprintf("Its log is capped at max-size=%s, max-file=%s: lower them to keep less.", c.maxSize, files))
	case c.project != "" && c.service != "":
		a.Notes = append(a.Notes, fmt.Sprintf("Its log has no size limit. Add logging: {options: {max-size: 10m, max-file: \"3\"}} "+
			"to service %s, then run docker compose -p %s up -d %s to recreate it with that limit.", c.service, c.project, c.service))
	default:
		a.Notes = append(a.Notes, "Its log has no size limit, and a running container cannot be given one: "+
			"recreate it with --log-opt max-size=10m --log-opt max-file=3. "+
			`To limit every new container, set "log-opts" in /etc/docker/daemon.json.`)
	}
}

func (e env) advisePodmanLog(a *Advice, g logGroup) {
	short := g.log.containerID[:12]
	name := short
	if out, err := e.run("podman", "inspect", "--format", "{{.Name}}", g.log.containerID); err == nil && strings.TrimSpace(out) != "" {
		name = strings.TrimSpace(out)
	}
	a.Origin = "log of podman " + name + ", written by conmon"
	a.Commands = []string{e.sudoUnlessOwner(g.writers) + "podman stop " + name, e.truncate(g)}
	a.Notes = []string{
		fmt.Sprintf("conmon writes what container %s prints; killing it would leave the container running with nowhere to log. "+
			"Stop the container, or empty its log with truncate.", name),
		"To limit its log, recreate it with --log-opt max-size=10mb, or set log_size_max in containers.conf for new containers.",
	}
}

func (e env) adviseKubernetesLog(a *Advice, g logGroup) {
	l := g.log
	daemon := g.writers[0].Process.Comm
	a.Origin = fmt.Sprintf("log of container %s in pod %s/%s, written by %s", l.container, l.namespace, l.pod, daemon)
	a.Commands = []string{e.truncate(g)}
	a.Notes = []string{
		fmt.Sprintf("%s writes what the container prints: stopping it would stop every container on this node. "+
			"Empty the log with truncate, which leaves the container running.", daemon),
		fmt.Sprintf("kubelet rotates it past containerLogMaxSize, 10Mi unless the kubelet configuration sets more. "+
			"To stop the container, scale down or fix what owns the pod: "+
			"kubectl -n %s get pod %s -o jsonpath='{.metadata.ownerReferences[0].name}'", l.namespace, l.pod),
	}
}

func shellQuote(s string) string {
	safe := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@%=,", r)
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !safe(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const vacuumSize = "500M"

// adviseJournal empties the journal and names the service that logs most,
// which is the one to stop or quiet down.
func (e env) adviseJournal(a Advice, g logGroup) []Advice {
	a.Origin = "journal, written by systemd-journald"
	a.Commands = []string{e.sudo() + "journalctl --rotate --vacuum-size=" + vacuumSize}
	a.Notes = []string{
		"systemd-journald writes the logs of every service: stopping it would stop logging, not what logs so much.",
		"journalctl --vacuum-size deletes the oldest journal files until all of them take at most " + vacuumSize +
			"; --rotate first closes this one so that it can go too.",
		e.journalLimitNote(g.log.volatile),
	}
	loudest := e.loudestLoggers()
	if len(loudest) == 0 {
		return []Advice{a}
	}
	var parts []string
	for _, l := range loudest[:min(3, len(loudest))] {
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", l.name, plural(l.entries, "entry", "entries"), formatBytes(l.bytes)))
	}
	readable := ""
	if e.euid != 0 {
		readable = ", of the entries you can read"
	}
	a.Notes = append(a.Notes, fmt.Sprintf("Logging most in the last minute%s: %s.", readable, strings.Join(parts, ", ")))

	top := loudest[0]
	if top.unit == "" {
		return []Advice{a}
	}
	o := origin.Origin{Kind: origin.KindService, Unit: top.unit}
	p := scan.Process{UID: 0, User: "root"}
	if top.user {
		o.Kind = origin.KindUserService
		p = scan.Process{UID: top.uid, User: e.userName(top.uid)}
	}
	s := Advice{Origin: o.String() + ", which logs most", PIDs: []int{}}
	e.adviseService(&s, o, p)
	return []Advice{a, s}
}

type logger struct {
	name    string
	unit    string
	user    bool
	uid     int
	entries int
	bytes   int
}

const (
	loudWindow  = "-1min"
	loudEntries = "20000"
)

// loudestLoggers reads the entries of the last minute, at most the newest
// loudEntries, and ranks who wrote them by the size of their messages.
func (e env) loudestLoggers() []logger {
	out, err := e.run("journalctl", "--quiet", "--no-pager", "--since="+loudWindow, "--lines="+loudEntries,
		"--output=json", "--output-fields=_SYSTEMD_UNIT,_SYSTEMD_USER_UNIT,_UID,SYSLOG_IDENTIFIER,_COMM,MESSAGE")
	if err != nil {
		return nil
	}
	byName := map[string]*logger{}
	for line := range strings.Lines(out) {
		var entry map[string]json.RawMessage
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		l := loggerOf(entry)
		if byName[l.name] == nil {
			byName[l.name] = &l
		}
		byName[l.name].entries++
		byName[l.name].bytes += messageSize(entry["MESSAGE"])
	}
	var all []logger
	for _, l := range byName {
		all = append(all, *l)
	}
	slices.SortFunc(all, func(a, b logger) int {
		return cmp.Or(cmp.Compare(b.bytes, a.bytes), cmp.Compare(b.entries, a.entries), strings.Compare(a.name, b.name))
	})
	return all
}

func loggerOf(entry map[string]json.RawMessage) logger {
	field := func(name string) string {
		var s string
		_ = json.Unmarshal(entry[name], &s)
		return s
	}
	if u := field("_SYSTEMD_USER_UNIT"); strings.HasSuffix(u, ".service") {
		uid, _ := strconv.Atoi(field("_UID"))
		return logger{name: "user service " + u, unit: u, user: true, uid: uid}
	}
	if u := field("_SYSTEMD_UNIT"); strings.HasSuffix(u, ".service") {
		return logger{name: u, unit: u}
	}
	return logger{name: cmp.Or(field("SYSLOG_IDENTIFIER"), field("_COMM"), "unknown")}
}

// A message that is not valid UTF-8 comes as an array of bytes.
func messageSize(raw json.RawMessage) int {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return len(s)
	}
	var b []byte
	if json.Unmarshal(raw, &b) == nil {
		return len(b)
	}
	return len(raw)
}

// journalLimitNote says how much journal journald keeps. Later files
// override earlier ones: journald.conf, then the drop-ins by file name, one in
// /etc replacing one of the same name in /run or /usr/lib.
func (e env) journalLimitNote(volatile bool) string {
	key := "SystemMaxUse"
	if volatile {
		key = "RuntimeMaxUse"
	}
	value := ""
	for _, f := range e.journaldConfigs() {
		b, err := e.readFile(f)
		if err != nil {
			continue
		}
		inJournal := false
		for line := range strings.Lines(string(b)) {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				inJournal = line == "[Journal]"
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok && inJournal && strings.TrimSpace(k) == key {
				value = strings.TrimSpace(v)
			}
		}
	}
	howTo := fmt.Sprintf("set %s=%s under [Journal] in /etc/systemd/journald.conf.d/size.conf "+
		"and run systemctl restart systemd-journald", key, vacuumSize)
	if value != "" {
		return fmt.Sprintf("journald keeps at most %s=%s of journal; to keep less, %s.", key, value, howTo)
	}
	return fmt.Sprintf("%s is not set, so journald keeps up to 10%% of the filesystem, at most 4G; to keep less, %s.", key, howTo)
}

func (e env) journaldConfigs() []string {
	files := []string{"/etc/systemd/journald.conf"}
	byName := map[string]string{}
	for _, dir := range []string{"/usr/lib", "/run", "/etc"} {
		more, _ := e.glob(dir + "/systemd/journald.conf.d/*")
		for _, f := range more {
			if strings.HasSuffix(f, ".conf") {
				byName[filepath.Base(f)] = f
			}
		}
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		files = append(files, byName[n])
	}
	return files
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

func formatBytes(n int) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	f, exp := float64(n)/unit, 0
	for f >= unit && exp < 3 {
		f /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", f, "KMGT"[exp])
}
