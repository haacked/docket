// Package claudetrust records in claude's own config that the user trusts a
// directory, so claude neither shows its trust prompt there nor refuses a
// background session.
//
// claude keeps the answer to the prompt as projects["<dir>"].hasTrustDialogAccepted
// in the .claude.json of the account a session runs under (verified on
// 2.1.341). Running claude sessions rewrite that file all the time. Grant
// therefore changes that one key and keeps every other member in its place.
package claudetrust

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haacked/docket/internal/core/filemark"
)

const (
	trustKey    = "hasTrustDialogAccepted"
	projectsKey = "projects"
)

// lockWait is how long Grant waits for claude to release the config lock.
// claude holds it for about a second while it saves. A lock held longer than
// this is one docket leaves for claude to clear, because only the holder knows
// whether it is stale.
var lockWait = 5 * time.Second

// beforeRename runs just before replace checks the file and renames over it.
// Tests set it to save the file the way a running claude session would.
var beforeRename = func() {}

// attempts is how many times Grant starts over when the file changes between
// its read and its rename.
const attempts = 5

// Grant marks dir as trusted in the .claude.json at file. It writes nothing
// when dir is already trusted, and nothing when file does not exist, because
// claude has never run under that account and will ask the user to sign in
// first. A symlinked file stays a symlink, because the rename replaces its
// target. The file it writes is readable by its owner alone, as claude's own
// saves leave it, because mode bits cannot carry the group or an ACL that gave
// the old mode its meaning.
//
// The key is dir as claude resolves it. claude keys trust on the directory's
// real path, with every symlink followed and each name in the case the
// filesystem stores. An entry under another spelling does not count.
func Grant(file, dir string) error {
	resolved, err := filepath.EvalSymlinks(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve %s: %w", file, err)
	}
	file = resolved
	key, err := canonical(dir)
	if err != nil {
		return err
	}

	// Most launches find the directory already trusted. Checking before the
	// lock keeps them from waiting while a claude session saves.
	if data, err := os.ReadFile(file); err == nil {
		if updated, err := trust(data, key); err == nil && updated == nil {
			return nil
		}
	}

	unlock, err := lock(file)
	if err != nil {
		return err
	}
	defer unlock()

	for range attempts {
		if err := grantOnce(file, key); !errors.Is(err, errChanged) {
			return err
		}
	}
	return fmt.Errorf("%s kept changing while docket wrote to it", file)
}

// errChanged reports that another process saved the file between Grant's read
// and its rename.
var errChanged = errors.New("changed since it was read")

func grantOnce(file, key string) error {
	info, err := os.Stat(file)
	if err != nil {
		return fmt.Errorf("stat %s: %w", file, err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read %s: %w", file, err)
	}
	updated, err := trust(data, key)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if updated == nil {
		return nil
	}
	return replace(file, updated, info)
}

// replace writes data through a temporary file and a rename, so a reader never
// sees half a file. It renames only when its last look finds the file Grant
// read, because claude does not wait for the lock forever and may have saved
// anyway. claude saves through a rename, so a save gives the file a new inode
// even when its size and mtime stay the same.
//
// No rename can depend on what it replaces. A save that lands between that
// last look and the rename is therefore lost, so nothing runs between the two.
func replace(file string, data []byte, before os.FileInfo) error {
	f, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".docket.*")
	if err != nil {
		return fmt.Errorf("create temp file beside %s: %w", file, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write temp file beside %s: %w", file, err)
	}

	beforeRename()
	now, err := os.Stat(file)
	if err != nil {
		return fmt.Errorf("stat %s: %w", file, err)
	}
	if !os.SameFile(now, before) || !markOf(now).Equal(markOf(before)) {
		return errChanged
	}
	if err := os.Rename(tmp, file); err != nil {
		return fmt.Errorf("replace %s: %w", file, err)
	}
	return nil
}

// lock takes the lock claude takes before it saves file: a directory named
// file plus ".lock", created with mkdir (verified on 2.1.341). claude saves
// without the lock when it cannot get the lock in time. Holding it makes a
// concurrent save less likely, and replace's check catches one that happens.
func lock(file string) (func(), error) {
	dir := file + ".lock"
	deadline := time.Now().Add(lockWait)
	for {
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return func() { os.Remove(dir) }, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("lock %s: %w", file, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("lock %s: %s is still held after %s", file, dir, lockWait)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// trust sets projects[key].hasTrustDialogAccepted to true in the JSON object
// data. It returns nil when the key was already true. Every other member keeps
// its place, its value, and its name as the file spells it.
func trust(data []byte, key string) ([]byte, error) {
	root, err := decodeObject(data)
	if err != nil {
		return nil, err
	}
	projects, at, err := root.object(projectsKey)
	if err != nil {
		return nil, err
	}
	entry, entryAt, err := projects.object(key)
	if err != nil {
		return nil, err
	}
	i := entry.index(trustKey)
	if i >= 0 && string(entry[i].value) == "true" {
		return nil, nil
	}
	entry = entry.setAt(i, trustKey, json.RawMessage("true"))
	projects = projects.setAt(entryAt, key, entry.encode())
	root = root.setAt(at, projectsKey, projects.encode())

	var out bytes.Buffer
	if err := json.Indent(&out, root.encode(), "", "  "); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// member keeps name, the quoted name as the file spells it, beside the decoded
// key. Go's decoder reads an unpaired surrogate as U+FFFD, so a name encoded
// again from key could collide with another member's name.
type member struct {
	key   string
	name  json.RawMessage
	value json.RawMessage
}

// object is a JSON object with its members in the order the file lists them.
// A map would sort them and rewrite the order of the whole file.
type object []member

func decodeObject(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if tok != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var obj object
	for dec.More() {
		start := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name := bytes.TrimLeft(data[start:dec.InputOffset()], ", \t\r\n")
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		obj = append(obj, member{key: tok.(string), name: name, value: value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data after the JSON object")
	}
	return obj, nil
}

// index is the position of the last member named key, or -1. JSON.parse keeps
// the last of two members with one name, so that is the one claude reads.
func (o object) index(key string) int {
	for i := len(o) - 1; i >= 0; i-- {
		if o[i].key == key {
			return i
		}
	}
	return -1
}

// object returns the member named key as an object and its position. A
// missing member, or one that is null, reads as an empty object at -1 or its
// own position. A member of any other type is an error, because replacing it
// would lose what claude stored there.
func (o object) object(key string) (object, int, error) {
	i := o.index(key)
	if i < 0 {
		return nil, -1, nil
	}
	raw := o[i].value
	if string(raw) == "null" {
		return nil, i, nil
	}
	if raw[0] != '{' {
		return nil, 0, fmt.Errorf("%q is not a JSON object", key)
	}
	inner, err := decodeObject(raw)
	return inner, i, err
}

// setAt replaces the member at i, or appends one when i is -1.
func (o object) setAt(i int, key string, value json.RawMessage) object {
	if i < 0 {
		return append(o, member{key: key, name: encodeKey(key), value: value})
	}
	o[i].value = value
	return o
}

func (o object) encode() json.RawMessage {
	var b strings.Builder
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(m.name)
		b.WriteByte(':')
		b.Write(m.value)
	}
	b.WriteByte('}')
	return json.RawMessage(b.String())
}

// encodeKey quotes a member name without escaping <, >, and &, which
// json.Marshal would turn into \u003c and the like.
func encodeKey(key string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(key)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// canonical is dir as claude keys its trust: absolute, every symlink followed,
// and each name in the case the filesystem stores it. On a case-insensitive
// filesystem such as the default on macOS, docket can name a clone
// posthog/posthog while the directory on disk is PostHog/posthog, and claude
// keys the entry on the latter.
func canonical(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", dir, err)
	}
	vol := filepath.VolumeName(resolved)
	parts := strings.Split(strings.TrimPrefix(resolved[len(vol):], string(filepath.Separator)), string(filepath.Separator))
	cur := vol + string(filepath.Separator)
	for _, name := range parts {
		if name == "" {
			continue
		}
		cur = filepath.Join(cur, storedName(cur, name))
	}
	return cur, nil
}

// storedName is name as the directory parent lists it. It keeps name when the
// listing holds it exactly or cannot be read, and otherwise takes the one entry
// that differs from it only in case.
func storedName(parent, name string) string {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return name
	}
	match := ""
	for _, e := range entries {
		if e.Name() == name {
			return name
		}
		if strings.EqualFold(e.Name(), name) {
			if match != "" {
				return name
			}
			match = e.Name()
		}
	}
	return cmp.Or(match, name)
}

func markOf(info os.FileInfo) filemark.Mark {
	return filemark.Mark{ModTime: info.ModTime(), Size: info.Size()}
}
