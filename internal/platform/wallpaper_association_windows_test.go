//go:build windows

package platform

import (
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows/registry"
)

func TestSyncWallpaperFileAssociation(t *testing.T) {
	const extension = ".nhdwp"
	const progID = "NahidaDesktop.WallpaperScene"
	const openWith = extension + `\OpenWithProgids`
	const command = progID + `\shell\open\command`
	for _, test := range []struct {
		name, userDefault, machineDefault string
	}{
		{name: "older install"},
		{name: "user default", userDefault: "Other.User"},
		{name: "machine default", machineDefault: "Other.Machine"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := `Software\nahida-wallpaper-test-` + rand.Text()
			user, _, err := registry.CreateKey(registry.CURRENT_USER, root+`\user`, registry.READ|registry.WRITE)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				for _, path := range []string{
					`\user\` + command, `\user\` + progID + `\shell\open`, `\user\` + progID + `\shell`,
					`\user\` + progID + `\DefaultIcon`, `\user\` + progID, `\user\` + openWith, `\user\` + extension,
					`\machine\` + extension, `\machine`, `\user`, "",
				} {
					if err := registry.DeleteKey(
						registry.CURRENT_USER,
						root+path,
					); err != nil &&
						!errors.Is(err, registry.ErrNotExist) {
						t.Error(err)
					}
				}
			})
			defer func() { _ = user.Close() }()
			machine, _, err := registry.CreateKey(registry.CURRENT_USER, root+`\machine`, registry.READ|registry.WRITE)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = machine.Close() }()
			for hive, value := range map[registry.Key]string{user: test.userDefault, machine: test.machineDefault} {
				if value == "" {
					continue
				}
				key, _, err := registry.CreateKey(hive, extension, registry.SET_VALUE)
				if err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(key.SetStringValue("", value), key.Close()); err != nil {
					t.Fatal(err)
				}
			}

			executable := filepath.Join(t.TempDir(), "Nahida Desktop.exe")
			if changed, err := syncWallpaperFileAssociation(user, machine, executable); !changed || err != nil {
				t.Fatalf("syncing a missing association changed = %v, error = %v", changed, err)
			}
			assertWallpaperRegistryString(t, user, command, "", fmt.Sprintf(`"%s" "%%1"`, executable))
			assertWallpaperRegistryString(t, user, openWith, progID, "")
			if test.machineDefault != "" {
				key, err := registry.OpenKey(user, extension, registry.QUERY_VALUE)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = key.Close() }()
				value, _, err := key.GetStringValue("")
				if !errors.Is(err, registry.ErrNotExist) {
					t.Fatalf("user default = %q, want no override of the machine default, error = %v", value, err)
				}
			} else {
				wantDefault := test.userDefault
				if wantDefault == "" {
					wantDefault = progID
				}
				assertWallpaperRegistryString(t, user, extension, "", wantDefault)
			}
			if changed, err := syncWallpaperFileAssociation(user, machine, executable); changed || err != nil {
				t.Fatalf("syncing an existing association changed = %v, error = %v", changed, err)
			}
		})
	}
}

func assertWallpaperRegistryString(t *testing.T, root registry.Key, path, name, want string) {
	t.Helper()
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = key.Close() }()
	got, _, err := key.GetStringValue(name)
	if got != want || err != nil {
		t.Fatalf("%s value %q = %q, want %q, error = %v", path, name, got, want, err)
	}
}
