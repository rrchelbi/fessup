package advise

import (
	"slices"
	"testing"

	"github.com/rrchelbi/fessup/internal/origin"
	"github.com/rrchelbi/fessup/internal/proc"
)

const hupCaught = 1 << 0

func reopenAll(t *testing.T, e env, log string, ws ...Writer) []Advice {
	t.Helper()
	return e.reopen(ws, log)
}

func TestReopenServiceReloadsWhenItCan(t *testing.T) {
	sys := fakeSystem{commands: map[string]string{
		"systemctl show --property=CanReload -- nginx.service": "CanReload=yes\n",
		"systemctl show --property=CanReload -- app.service":   "CanReload=no\n",
	}}
	nginx := origin.Origin{Kind: origin.KindService, Unit: "nginx.service"}
	advice := reopenAll(t, sys.env(0), "/var/log/nginx/access.log", writer(10, 0, nginx), writer(11, 0, nginx))
	if len(advice) != 1 || !slices.Equal(advice[0].PIDs, []int{10, 11}) {
		t.Fatalf("advice = %+v, want one for both PIDs", advice)
	}
	checkAdvice(t, advice[0], []string{"systemctl reload nginx.service"})

	app := origin.Origin{Kind: origin.KindService, Unit: "app.service"}
	checkAdvice(t, reopenAll(t, sys.env(me), "/var/log/app.log", writer(10, 0, app))[0],
		[]string{"sudo systemctl restart app.service"}, "cannot be reloaded")
}

func TestReopenProcessBySIGHUPOnlyIfItCatchesIt(t *testing.T) {
	sys := fakeSystem{statuses: map[int]proc.Status{10: {Caught: hupCaught}, 11: {}}}
	manual := origin.Origin{Kind: origin.KindManual}
	advice := reopenAll(t, sys.env(me), "/tmp/app.log", writer(10, me, manual), writer(11, me, manual))
	checkAdvice(t, advice[0], []string{"kill -HUP 10"}, "handles SIGHUP", "PID 11 cannot be told to reopen it")

	advice = reopenAll(t, sys.env(me), "/tmp/app.log", writer(11, me, manual))
	checkAdvice(t, advice[0], []string{}, "SIGHUP would kill it. Restart it to make it write to /tmp/app.log.")

	child := writer(12, me, manual)
	child.Process.PPID = 10
	advice = reopenAll(t, sys.env(me), "/tmp/app.log", writer(10, me, manual), child)
	checkAdvice(t, advice[0], []string{"kill -HUP 10"}, "handles SIGHUP")
}

func TestReopenSkipsExitedWriters(t *testing.T) {
	w := writer(10, me, origin.Origin{Kind: origin.KindManual})
	w.Exited = true
	if advice := reopenAll(t, fakeSystem{}.env(me), "/tmp/app.log", w); len(advice) != 0 {
		t.Errorf("advice = %+v, want none", advice)
	}
}

func TestReopenContainer(t *testing.T) {
	o := origin.Origin{Kind: origin.KindContainer, Runtime: "docker", ContainerID: "b5f8794ca7e6aaaaaaaa"}
	checkAdvice(t, reopenAll(t, fakeSystem{}.env(0), "/logs/app.log", writer(10, 0, o))[0],
		[]string{"docker restart b5f8794ca7e6"})
}

const logrotateConf = `# see "man logrotate"
weekly
rotate 4
create
include /etc/logrotate.d

/var/log/wtmp {
    missingok
    monthly
}
`

func TestReopenNamesTheLogrotateEntry(t *testing.T) {
	manual := origin.Origin{Kind: origin.KindManual}
	sys := fakeSystem{
		statuses: map[int]proc.Status{10: {Caught: hupCaught}},
		files: map[string]string{
			"/etc/logrotate.conf": logrotateConf,
			"/etc/logrotate.d/app": `"/var/log/app/*.log" /var/log/other.log
{
    daily
    prerotate
        echo copytruncate
    endscript
}
`,
			"/etc/logrotate.d/nginx": `/var/log/nginx/*.log {
    daily
    postrotate
        invoke-rc.d nginx rotate >/dev/null 2>&1
    endscript
}
`,
			"/etc/logrotate.d/rsyslog": "/var/log/syslog\n{\n    copytruncate\n}\n",
		},
	}
	tests := map[string]string{
		"/var/log/app/x.log":        "/etc/logrotate.d/app rotates it (/var/log/app/*.log /var/log/other.log) but does not make it reopen",
		"/var/log/other.log":        "/etc/logrotate.d/app rotates it",
		"/var/log/nginx/access.log": "/etc/logrotate.d/nginx rotates it (/var/log/nginx/*.log) with a postrotate script",
		"/var/log/syslog":           "",
		"/var/log/unrotated.log":    "",
		"/var/log/app/sub/deep.log": "",
	}
	for log, want := range tests {
		advice := reopenAll(t, sys.env(me), log, writer(10, me, manual))
		i := slices.IndexFunc(advice, func(a Advice) bool { return a.Origin == "logrotate" })
		switch {
		case want == "" && i >= 0:
			t.Errorf("%s: unexpected logrotate advice %+v", log, advice[i])
		case want != "" && i < 0:
			t.Errorf("%s: no logrotate advice in %+v", log, advice)
		case want != "":
			checkAdvice(t, advice[i], []string{}, want)
		}
	}
}
