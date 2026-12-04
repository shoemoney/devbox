package ignore

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Git is the oracle, including directory exclusion before nested negations.
// Isolated configuration keeps host global excludes and core.ignoreCase out.
func TestGitParity(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	patterns := []string{
		"*.log\n!keep.log\n", "/root\na/b\n", "dir/\n!dir/keep\n", "dir/*\n!dir/keep\n",
		"a/**/b\n", "**/name\n", "a/**\n", "a**b\n", "**\n!keep\n",
		"x?z\n[ab].txt\n[!a-c].txt\n[a-z].dat\n", "\\#hash\n\\!bang\n",
		"space\\ \ntrimmed   \n tab\t\n", "# comment\n\n*.tmp\r\n!keep.tmp\r\n",
		".hidden\n雪*\nwith space\n", "Case\n", "foo\n!foo/bar\n",
		"foo/*\n!foo/bar\n", "a/**/b/**/name\n", "***name\n",
		"[[:digit:]].dat\n", "a[!x]b\n", "a[.-0]b\n", "[]a].txt\n", "[a\\-c].txt\n", "[abc\n", "[\\!]bang\n", "[a\\]].txt\n", "[[]abc\n", "escaped\\*\ntrailing\\\n",
	}
	paths := []string{"root", "sub/root", "a/b", "a/x/b", "a/xb", "a/x/y/b", "a/b/name", "a/x/b/y/name", "a/name", "name", "sub/name", "longname", "sub/longname", "a/new\nline/name", "sub/new\nline.log", "sub/local", "a/x/drop.nested", "xaz", "x雪z", "a.txt", "].txt", "-.txt", "a0b", "a/b", "b.txt", "d.txt", "a.dat", "z.dat", "1.dat", "dir/keep", "dir/drop", "foo/bar", "foo/drop", "keep", "drop", "keep.log", "drop.log", "sub/keep.log", "sub/drop.log", "keep.tmp", "drop.tmp", "#hash", "!bang", "[abc", "].txt", "space ", "trimmed", "trimmed   ", " tab\t", ".hidden", "sub/.hidden", "雪人", "with space", "Case", "case", "escaped*", "trailing", "ab", "axxb", "a/x/b/end"}
	for _, pat := range patterns {
		t.Run(strings.ReplaceAll(pat, "\n", ";"), func(t *testing.T) {
			root := t.TempDir()
			run := func(args ...string) []byte {
				c := exec.Command(git, args...)
				c.Dir = root
				c.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(root, "no-config"))
				out, e := c.CombinedOutput()
				if e != nil {
					t.Fatalf("git %v: %v %s", args, e, out)
				}
				return out
			}
			run("init", "-q")
			run("config", "core.ignoreCase", "false")
			run("config", "core.excludesFile", filepath.Join(root, "no-excludes"))
			for dir, text := range map[string]string{"": pat, "sub": "!drop.log\nlocal\n", "a/x": "!b\n*.nested\n", "dir": "!drop\n"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{".gitignore", ".devignore"} {
					if err := os.WriteFile(filepath.Join(root, dir, name), []byte(text), 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			// Query both nonexistent file paths and real directories: git infers type
			// from disk, while our public API takes it explicitly.
			for _, dir := range []string{"dir", "foo", "a", "sub", "directory.log"} {
				os.MkdirAll(filepath.Join(root, dir), 0755)
			}
			input := strings.Join(append(append([]string{}, paths...), "dir/", "foo/", "a/", "sub/", "directory.log/"), "\x00") + "\x00"
			c := exec.Command(git, "check-ignore", "--no-index", "-z", "--stdin")
			c.Dir = root
			c.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(root, "no-config"))
			c.Stdin = strings.NewReader(strings.ReplaceAll(input, "/\x00", "\x00"))
			out, e := c.Output()
			if e != nil {
				if x, ok := e.(*exec.ExitError); !ok || x.ExitCode() != 1 {
					t.Fatal(e)
				}
			}
			ignored := map[string]bool{}
			for _, p := range strings.Split(string(out), "\x00") {
				ignored[p] = true
			}
			m, e := Load(root, nil)
			if e != nil {
				t.Fatal(e)
			}
			for _, p := range strings.Split(strings.TrimSuffix(input, "\x00"), "\x00") {
				if got := m.Match(strings.TrimSuffix(p, "/"), strings.HasSuffix(p, "/")); got != ignored[strings.TrimSuffix(p, "/")] {
					t.Errorf("%q: got %v, git %v", p, got, ignored[strings.TrimSuffix(p, "/")])
				}
			}
			if e := m.Err(); e != nil {
				t.Fatal(e)
			}
		})
	}
}
