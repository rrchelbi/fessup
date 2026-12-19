package advise

import (
	"strings"
	"testing"
)

var withLogrotate = map[string]string{
	"/etc/logrotate.conf":      "weekly\ninclude /etc/logrotate.d\n",
	"/etc/logrotate.d/nginx":   "/var/log/nginx/*.log {\n\tdaily\n}\n",
	"/etc/logrotate.d/app":     "/srv/other/app.log {\n\tweekly\n}\n",
	"/etc/logrotate.d/rsyslog": "/var/log/syslog\n/var/log/auth.log\n{\n\tweekly\n}\n",
}

func TestUnrotatedSuggestsAnEntry(t *testing.T) {
	sys := fakeSystem{files: withLogrotate}
	a, ok := sys.env(me).unrotated("/srv/app/app.log")
	if !ok {
		t.Fatal("no advice for a log no entry covers")
	}
	// /etc/logrotate.d/app exists already: the new entry must not replace it.
	if a.Origin != "logrotate entry /etc/logrotate.d/app-2" {
		t.Errorf("origin = %q", a.Origin)
	}
	want := `printf '%s\n' '/srv/app/app.log {' '    weekly' '    rotate 4' '    maxsize 100M' '    compress' ` +
		`'    missingok' '    notifempty' '    copytruncate' '}' | sudo tee /etc/logrotate.d/app-2 >/dev/null`
	checkAdvice(t, a, []string{want, "sudo logrotate --debug /etc/logrotate.d/app-2"}, "No logrotate entry covers it", "copytruncate")
}

func TestUnrotatedAddsSuForADirectoryAUserCanWrite(t *testing.T) {
	sys := fakeSystem{files: withLogrotate, dirs: map[string]fakeDir{"/var/log/myapp": {uid: me, gid: me, mode: 0o755}}}
	a, ok := sys.env(0).unrotated("/var/log/myapp/my app.out")
	if !ok {
		t.Fatal("no advice")
	}
	for _, want := range []string{`'"/var/log/myapp/my app.out" {'`, `'    su user1000 group1000'`, "| tee /etc/logrotate.d/my-app >"} {
		if !strings.Contains(a.Commands[0], want) {
			t.Errorf("command = %s, want it to contain %s", a.Commands[0], want)
		}
	}
}

func TestUnrotatedLeavesOut(t *testing.T) {
	sys := fakeSystem{files: withLogrotate}
	for _, path := range []string{
		"/var/log/nginx/access.log", // covered by a glob
		"/var/log/auth.log",         // covered by a multi-line entry
		"/var/log/app.log.1",        // a rotated copy
		"/var/log/app.log.2.gz",
		"/tmp/build/offender.log", // temporary
		"/srv/data/table.db",      // not a log
		dockerLog,                 // rotated by dockerd
		journal,
	} {
		if a, ok := sys.env(0).unrotated(path); ok {
			t.Errorf("unrotated(%q) = %+v, want nothing", path, a)
		}
	}
	if a, ok := (fakeSystem{}).env(0).unrotated("/var/log/app.log"); ok {
		t.Errorf("without logrotate installed: %+v, want nothing", a)
	}
}
