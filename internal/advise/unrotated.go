package advise

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/rrchelbi/fessup/internal/scan"
)

// Unrotated suggests a logrotate entry for a log that grows while no entry
// covers it, so nothing will ever trim it. It returns nothing for a file that
// does not look like a log, one a daemon rotates itself, such as a
// container's or the journal, or when logrotate is not installed.
func Unrotated(path string) (Advice, bool) {
	return systemEnv().unrotated(path)
}

const logrotateDir = "/etc/logrotate.d"

func (e env) unrotated(path string) (Advice, bool) {
	if !looksLikeLog(path) || isDaemonLog(path) {
		return Advice{}, false
	}
	if _, err := e.readFile("/etc/logrotate.conf"); err != nil {
		return Advice{}, false
	}
	if _, covered := e.findLogrotateStanza(path); covered {
		return Advice{}, false
	}

	lines := []string{logrotatePattern(path) + " {", "weekly", "rotate 4", "maxsize 100M", "compress", "missingok", "notifempty", "copytruncate"}
	// logrotate refuses to rotate in a directory that a user other than root
	// can write to, unless told to act as that user.
	dir := filepath.Dir(path)
	if uid, gid, mode, err := e.stat(dir); err == nil && (uid != 0 || mode&0o022 != 0) {
		lines = append(lines, fmt.Sprintf("su %s %s", e.userName(uid), e.groupName(gid)))
	}
	quoted := make([]string, len(lines)+1)
	for i, l := range lines {
		if i > 0 {
			l = "    " + l
		}
		quoted[i] = shellQuote(l)
	}
	quoted[len(lines)] = shellQuote("}")
	conf := e.logrotateConfName(path)

	return Advice{
		Origin: "logrotate entry " + conf,
		PIDs:   []int{},
		Commands: []string{
			fmt.Sprintf("printf '%%s\\n' %s | %stee %s >/dev/null", strings.Join(quoted, " "), e.sudo(), conf),
			e.sudo() + "logrotate --debug " + conf,
		},
		Notes: []string{
			"No logrotate entry covers it, so nothing trims it, unless the program writing it rotates its own logs.",
			"This one keeps 4 weekly copies, compressed, and rotates early once it passes 100M. " +
				"copytruncate copies the log and empties it in place, so its writers need not reopen it, " +
				"at the cost of the lines written while it copies. logrotate --debug only checks the entry.",
		},
	}, true
}

// The temporary directories hold files no one means to keep; .log files
// elsewhere and anything under /var/log count as logs, but not one that
// is itself a rotated copy.
func looksLikeLog(path string) bool {
	for _, tmp := range []string{"/tmp/", "/var/tmp/", "/dev/shm/", "/run/"} {
		if strings.HasPrefix(path, tmp) {
			return false
		}
	}
	if _, rotated := scan.RotatedBase(path); rotated {
		return false
	}
	switch filepath.Ext(path) {
	case ".gz", ".xz", ".bz2", ".zst", ".journal":
		return false
	case ".log":
		return true
	}
	return strings.HasPrefix(path, "/var/log/")
}

func isDaemonLog(path string) bool {
	for _, re := range []*regexp.Regexp{dockerJSONLog, dockerLocalLog, podmanLog, kubernetesLog, journalFile} {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// logrotate reads patterns with spaces only when quoted.
func logrotatePattern(path string) string {
	if strings.ContainsAny(path, " \t") {
		return `"` + path + `"`
	}
	return path
}

var unsafeConfChars = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// logrotateConfName names the new file after the log, without a dot, which
// logrotate would take for an extension to ignore, and without overwriting
// one already there.
func (e env) logrotateConfName(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	base = strings.Trim(unsafeConfChars.ReplaceAllString(base, "-"), "-")
	if base == "" {
		base = "log"
	}
	name := filepath.Join(logrotateDir, base)
	for i := 2; ; i++ {
		if _, err := e.readFile(name); err != nil {
			return name
		}
		name = filepath.Join(logrotateDir, base+"-"+strconv.Itoa(i))
	}
}

func statOwner(path string) (uid, gid int, mode fs.FileMode, err error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0, 0, 0, err
	}
	return int(st.Uid), int(st.Gid), fs.FileMode(st.Mode & 0o7777), nil
}
