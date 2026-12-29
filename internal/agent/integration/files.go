package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

func CoreSkills() []string {
	return []string{
		"xxmi-runtime",
		"xxmi-frame-analysis",
		"xxmi-resource-analysis",
		"xxmi-profiling",
		"xxmi-validation",
	}
}

func Skills() []string {
	return append(
		CoreSkills(),
		"ini-editing",
		"mod-diagnosis",
		"texture-render-diagnosis",
		"modding-basics",
		"blender-xxmi-workflows",
		"gimi-texfx-transparency",
		"rabbitfx-dependency-remover",
	)
}

type change struct {
	path          string
	before, after []byte
}

func (m *Manager) skill(root, name string, old registration) (State, map[string]change, error) {
	files := make(map[string]change)
	state := Installed
	err := fs.WalkDir(m.skills, "skills/"+name, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative := strings.TrimPrefix(path, "skills/")
		dest := filepath.Join(root, filepath.FromSlash(relative))
		actual, err := readFile(dest)
		if err != nil {
			return err
		}
		data, err := fs.ReadFile(m.skills, path)
		if err != nil {
			return err
		}
		files[relative] = change{dest, actual, data}
		hash, owned := old.Files[relative]
		switch {
		case actual != nil && (!owned || hash != sha256.Sum256(actual)):
			state = Conflict
		case state == Conflict:
		case actual == nil:
			state = Missing
		case state == Installed && !bytes.Equal(data, actual):
			state = Update
		}
		return nil
	})
	if err != nil {
		return state, nil, err
	}
	for path := range old.Files {
		if !strings.HasPrefix(path, name+"/") {
			continue
		}
		if _, present := files[path]; present {
			continue
		}
		local, err := filepath.Localize(path)
		if err != nil {
			return Conflict, nil, err
		}
		dest := filepath.Join(root, local)
		actual, err := readFile(dest)
		if err != nil {
			return Conflict, nil, err
		}
		files[path] = change{path: dest, before: actual}
		if state == Installed {
			state = Update
		}
	}
	return state, files, nil
}

func (c change) check(from []byte) error {
	current, err := readFile(c.path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, from) || (current == nil) != (from == nil) {
		return fmt.Errorf("file changed during registration: %s", c.path)
	}
	return nil
}

func (c change) write(from, to []byte) error {
	if err := c.check(from); err != nil {
		return err
	}
	if to == nil {
		return os.Remove(c.path)
	}
	return platform.WriteFileAtomicWithOptions(c.path, to, 0600, platform.AtomicWriteOptions{
		BeforeReplace: func(string) error { return c.check(from) },
	})
}

func checkDirectory(dir string) error {
	physical, err := platform.FinalPath(dir)
	if err != nil || platform.SamePathFold(physical, dir) {
		return err
	}
	long, err := platform.LongPath(dir)
	if err != nil {
		return err
	}
	if !platform.SamePathFold(physical, long) {
		return fmt.Errorf("linked integration directory: %s", dir)
	}
	return nil
}

func removeEmpty(dirs []string) {
	slices.SortFunc(dirs, func(a, b string) int { return len(b) - len(a) })
	for _, dir := range dirs {
		if checkDirectory(dir) == nil {
			if info, err := os.Lstat(dir); err == nil && info.IsDir() {
				_ = os.Remove(dir)
			}
		}
	}
}

// Recheck every file on the reverse pass as well. A client can save its
// configuration while Desktop is updating other files.
func apply(ctx context.Context, changes []change, commit func([]string) error) (err error) {
	applied := 0
	var created []string
	defer func() {
		if err == nil {
			return
		}
		rollback := "not-started"
		if applied > 0 {
			rollback = "rolled-back"
		}
		for j := applied - 1; j >= 0; j-- {
			c := changes[j]
			if restoreErr := c.write(c.after, c.before); restoreErr != nil {
				rollback = "rollback-failed"
				err = errors.Join(err, restoreErr)
			}
		}
		removeEmpty(created)
		err = infra.AnnotateError(err, infra.Diagnostic{Fields: map[string]any{"rollback": rollback}})
	}()
	for _, c := range changes {
		if err = ctx.Err(); err != nil {
			return err
		}
		if c.before == nil {
			dir := filepath.Dir(c.path)
			for {
				_, statErr := os.Stat(dir)
				if !os.IsNotExist(statErr) {
					break
				}
				created = append(created, dir)
				dir = filepath.Dir(dir)
			}
			if err = os.MkdirAll(filepath.Dir(c.path), 0700); err != nil {
				return err
			}
		}
		if err = c.write(c.before, c.after); err != nil {
			return err
		}
		applied++
	}
	return commit(created)
}
