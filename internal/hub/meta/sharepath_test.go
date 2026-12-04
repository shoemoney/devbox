package meta

import (
	"strings"
	"testing"
)

func TestCheckSharePath(t *testing.T) {
	bad := []string{"~/.ssh", "~/.config/autostart", "~/", "~", "/", "/etc", "/etc/cron.d", "/usr/local/bin", "/bin", "/var/lib/x",
		"/home/jeremy/.ssh", "/home/jeremy/.config/x", "/Users/j/.aws", "/home/jeremy", "/root/.gnupg", "C:\\Windows\\System32", "C:\\", `C:\Program Files\x`,
		`C:\Users\j\.ssh`, `C:\Users\j\AppData\Roaming`, "/work/../etc", "/work/.ssh/keys"}
	for _, p := range bad {
		e := CheckSharePath(p)
		var u UserError
		if e == nil {
			t.Errorf("accepted %q", p)
			continue
		}
		u, _ = e.(UserError)
		if !strings.Contains(string(u), "Options") {
			t.Errorf("%q: message has no options: %v", p, e)
		}
	}
	for _, p := range []string{"", "~/devbox/proj", "~/projects/app", "/srv/devbox", "/work/project", "/home/jeremy/code/x", `C:\Users\j\Dev Box`, "/mnt/data/share"} {
		if e := CheckSharePath(p); e != nil {
			t.Errorf("refused %q: %v", p, e)
		}
	}
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, e := db.sql.Exec(`INSERT INTO devices(id,name,pubkey) VALUES('a','box',X'01');INSERT INTO shares(name,created_by,created_at) VALUES('s','a',1)`); e != nil {
		t.Fatal(e)
	}
	if e := db.AssignShare("a", "s", "~/.ssh", "rw", ""); e == nil {
		t.Fatal("assign accepted ~/.ssh")
	}
	if e := db.CreateManagedShare("n", "a", "/etc"); e == nil {
		t.Fatal("create accepted /etc")
	}
}
