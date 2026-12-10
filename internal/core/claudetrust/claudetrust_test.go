package claudetrust

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const claudeJSON = `{
  "numStartups": 12,
  "tipsHistory": {
    "a<b": 1
  },
  "projects": {
    "/elsewhere": {
      "allowedTools": [],
      "hasTrustDialogAccepted": true
    }
  },
  "userID": "abc"
}`

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func reviewDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func read(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func trusted(t *testing.T, file, dir string) bool {
	t.Helper()
	var cfg struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal([]byte(read(t, file)), &cfg); err != nil {
		t.Fatalf("%s no longer parses: %v", file, err)
	}
	return cfg.Projects[dir].HasTrustDialogAccepted
}

func TestGrantAddsTheEntryAndKeepsEverythingElse(t *testing.T) {
	file := writeConfig(t, claudeJSON)
	dir := reviewDir(t)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}

	keyJSON, _ := json.Marshal(dir)
	want := strings.Replace(claudeJSON, `      "hasTrustDialogAccepted": true
    }
  },`, `      "hasTrustDialogAccepted": true
    },
    `+string(keyJSON)+`: {
      "hasTrustDialogAccepted": true
    }
  },`, 1)
	if got := read(t, file); got != want {
		t.Errorf("file =\n%s\nwant\n%s", got, want)
	}
}

func TestGrantSetsTheKeyOnAnEntryClaudeAlreadyKeeps(t *testing.T) {
	dir := reviewDir(t)
	keyJSON, _ := json.Marshal(dir)
	file := writeConfig(t, `{"projects":{`+string(keyJSON)+`:{"lastSessionId":"s1","hasTrustDialogAccepted":false}}}`)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, dir) {
		t.Error("the entry is not trusted")
	}
	if !strings.Contains(read(t, file), `"lastSessionId": "s1"`) {
		t.Errorf("the entry lost claude's own field:\n%s", read(t, file))
	}
}

func TestGrantAddsProjectsWhenTheFileHasNone(t *testing.T) {
	file := writeConfig(t, `{"userID":"abc"}`)
	dir := reviewDir(t)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, dir) {
		t.Error("the entry is not trusted")
	}
}

func TestGrantWritesNothingForATrustedDirectory(t *testing.T) {
	dir := reviewDir(t)
	keyJSON, _ := json.Marshal(dir)
	content := `{"projects":{` + string(keyJSON) + `:{"hasTrustDialogAccepted":true}}}`
	file := writeConfig(t, content)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	if got := read(t, file); got != content {
		t.Errorf("file changed to %s", got)
	}
}

// A directory claude already trusts needs no write, so the launch does not wait
// while a claude session holds the lock to save.
func TestGrantDoesNotWaitForTheLockWhenTrusted(t *testing.T) {
	old := lockWait
	lockWait = time.Minute
	t.Cleanup(func() { lockWait = old })
	dir := reviewDir(t)
	keyJSON, _ := json.Marshal(dir)
	file := writeConfig(t, `{"projects":{`+string(keyJSON)+`:{"hasTrustDialogAccepted":true}}}`)
	if err := os.Mkdir(file+".lock", 0o755); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- Grant(file, dir) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Grant waited for the lock with nothing to write")
	}
}

func TestGrantSkipsAnAccountWithNoConfigFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".claude.json")

	if err := Grant(file, reviewDir(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("Grant created the config file")
	}
}

func TestGrantRefusesAFileItCannotEditSafely(t *testing.T) {
	for name, content := range map[string]string{
		"projects is a list":  `{"projects":[]}`,
		"entry is a string":   `{"projects":{"DIR":"yes"}}`,
		"not JSON":            `{"projects":`,
		"not an object":       `[]`,
		"trailing data":       `{} {}`,
		"top level is string": `"x"`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := reviewDir(t)
			keyJSON, _ := json.Marshal(dir)
			content = strings.ReplaceAll(content, `"DIR"`, string(keyJSON))
			file := writeConfig(t, content)

			if err := Grant(file, dir); err == nil {
				t.Fatal("Grant succeeded, want an error")
			}
			if got := read(t, file); got != content {
				t.Errorf("file changed to %s", got)
			}
		})
	}
}

func TestGrantKeysOnTheResolvedPath(t *testing.T) {
	file := writeConfig(t, `{}`)
	real := reviewDir(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	if err := Grant(file, link); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, real) {
		t.Errorf("no entry for %s:\n%s", real, read(t, file))
	}
	if strings.Contains(read(t, file), link) {
		t.Errorf("an entry names the symlink %s", link)
	}
}

func TestGrantKeysOnTheCaseTheFilesystemStores(t *testing.T) {
	parent := reviewDir(t)
	stored := filepath.Join(parent, "PostHog", "pr-1")
	if err := os.MkdirAll(stored, 0o755); err != nil {
		t.Fatal(err)
	}
	typed := filepath.Join(parent, "posthog", "pr-1")
	if _, err := os.Stat(typed); err != nil {
		t.Skip("this filesystem is case-sensitive")
	}
	file := writeConfig(t, `{}`)

	if err := Grant(file, typed); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, stored) {
		t.Errorf("no entry for %s:\n%s", stored, read(t, file))
	}
}

func TestGrantKeepsASymlinkedConfigFile(t *testing.T) {
	target := writeConfig(t, `{}`)
	link := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	dir := reviewDir(t)

	if err := Grant(link, dir); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Error("the config file is no longer a symlink")
	}
	if !trusted(t, target, dir) {
		t.Error("the symlink's target is not trusted")
	}
}

// Mode bits cannot carry the group or an ACL that gave them their meaning, so
// a copied mode can let in a reader the old file kept out.
func TestGrantLeavesTheFileToItsOwner(t *testing.T) {
	file := writeConfig(t, `{}`)
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}

	if err := Grant(file, reviewDir(t)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", info.Mode().Perm())
	}
}

// Go's decoder reads an unpaired surrogate in a member name as U+FFFD, so a
// name written back from the decoded string would become another name.
func TestGrantKeepsMemberNamesAsWritten(t *testing.T) {
	file := writeConfig(t, `{"\ud800": 1, "\ufffd": 2, "caf\u00e9": 3, "projects": {"\ud800": {}, "/a\u0062c": {"\ud800": 4}}}`)
	dir := reviewDir(t)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}

	got := read(t, file)
	for _, want := range []string{`"\ud800": 1`, `"\ufffd": 2`, `"caf\u00e9": 3`, `"\ud800": {}`, `"/a\u0062c": {`, `"\ud800": 4`} {
		if !strings.Contains(got, want) {
			t.Errorf("the file lost %s:\n%s", want, got)
		}
	}
	if !trusted(t, file, dir) {
		t.Error("the directory is not trusted")
	}
}

// An entry claude wrote with an escape in its name is still the directory's
// entry, and Grant sets the key there.
func TestGrantFindsAnEntryWhoseNameIsEscaped(t *testing.T) {
	dir := reviewDir(t)
	name, err := json.Marshal(dir)
	if err != nil {
		t.Fatal(err)
	}
	escaped := strings.Replace(string(name), "/", `\u002f`, 1)
	file := writeConfig(t, `{"projects": {`+escaped+`: {"allowedTools": []}}}`)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}

	got := read(t, file)
	var cfg struct {
		Projects map[string]map[string]json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal([]byte(got), &cfg); err != nil {
		t.Fatalf("%s no longer parses: %v", file, err)
	}
	entry := cfg.Projects[dir]
	if string(entry[trustKey]) != "true" || entry["allowedTools"] == nil {
		t.Errorf("the entry claude reads does not hold both the key and allowedTools:\n%s", got)
	}
	if strings.Count(got, `"projects"`) != 1 || strings.Count(got, "allowedTools") != 1 || strings.Count(got, trustKey) != 1 || !strings.Contains(got, escaped) {
		t.Errorf("Grant did not set the key on the existing entry:\n%s", got)
	}
}

func TestGrantWaitsForClaudesLock(t *testing.T) {
	file := writeConfig(t, `{}`)
	lockDir := file + ".lock"
	if err := os.Mkdir(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		os.Remove(lockDir)
	}()
	dir := reviewDir(t)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, dir) {
		t.Error("the entry is not trusted")
	}
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Error("Grant left its lock behind")
	}
}

func TestGrantLeavesALockItCannotGet(t *testing.T) {
	old := lockWait
	lockWait = 100 * time.Millisecond
	t.Cleanup(func() { lockWait = old })
	file := writeConfig(t, `{}`)
	lockDir := file + ".lock"
	if err := os.Mkdir(lockDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Grant(file, reviewDir(t)); err == nil {
		t.Fatal("Grant succeeded while the lock was held")
	}
	if got := read(t, file); got != `{}` {
		t.Errorf("file changed to %s", got)
	}
	if _, err := os.Stat(lockDir); err != nil {
		t.Error("Grant removed a lock it did not hold")
	}
}

// A claude session that saves without the lock between Grant's read and its
// rename must keep its change, and Grant must still land its own.
func TestGrantKeepsASaveThatLandsMidWrite(t *testing.T) {
	file := writeConfig(t, `{"numStartups":1}`)
	saved := false
	beforeRename = func() {
		if saved {
			return
		}
		saved = true
		later := time.Now().Add(2 * time.Second)
		if err := os.WriteFile(file, []byte(`{"numStartups":2,"lastSession":"x"}`), 0o600); err != nil {
			t.Error(err)
		}
		os.Chtimes(file, later, later)
	}
	t.Cleanup(func() { beforeRename = func() {} })
	dir := reviewDir(t)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, dir) {
		t.Error("the entry is not trusted")
	}
	if !strings.Contains(read(t, file), `"lastSession": "x"`) {
		t.Errorf("claude's save was lost:\n%s", read(t, file))
	}
}

func TestGrantGivesUpWhenEverySaveChangesTheFile(t *testing.T) {
	file := writeConfig(t, `{"numStartups":1}`)
	const save = `{"numStartups":2}`
	saves := 0
	beforeRename = func() {
		saves++
		later := time.Now().Add(time.Duration(saves) * time.Second)
		if err := os.WriteFile(file, []byte(save), 0o600); err != nil {
			t.Error(err)
		}
		os.Chtimes(file, later, later)
	}
	t.Cleanup(func() { beforeRename = func() {} })
	dir := reviewDir(t)

	if err := Grant(file, dir); err == nil {
		t.Fatal("Grant succeeded while the file changed on every attempt")
	}
	if saves != attempts {
		t.Errorf("Grant tried %d times, want %d", saves, attempts)
	}
	if got := read(t, file); got != save {
		t.Errorf("Grant replaced claude's last save:\n%s", got)
	}
}

// A save can keep the file's size. On a filesystem with coarse timestamps, it
// can keep the mtime too. claude saves through a rename, so the file is a new
// one.
func TestGrantKeepsASaveWithTheSameSizeAndTime(t *testing.T) {
	file := writeConfig(t, `{"numStartups":1}`)
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	saved := false
	beforeRename = func() {
		if saved {
			return
		}
		saved = true
		tmp := file + ".claude"
		if err := os.WriteFile(tmp, []byte(`{"numStartups":2}`), 0o600); err != nil {
			t.Error(err)
		}
		os.Chtimes(tmp, info.ModTime(), info.ModTime())
		if err := os.Rename(tmp, file); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeRename = func() {} })
	dir := reviewDir(t)

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	if !trusted(t, file, dir) {
		t.Error("the entry is not trusted")
	}
	if !strings.Contains(read(t, file), `"numStartups": 2`) {
		t.Errorf("claude's save was lost:\n%s", read(t, file))
	}
}

func TestGrantLeavesHTMLCharactersAlone(t *testing.T) {
	file := writeConfig(t, `{"a<b":"c&d"}`)
	parent := reviewDir(t)
	dir := filepath.Join(parent, "x&y")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Grant(file, dir); err != nil {
		t.Fatal(err)
	}
	got := read(t, file)
	if strings.Contains(got, `\u00`) {
		t.Errorf("Grant escaped a character:\n%s", got)
	}
	if !trusted(t, file, dir) {
		t.Error("the entry is not trusted")
	}
}
