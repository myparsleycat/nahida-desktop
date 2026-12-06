//go:build windows

package platform

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows/registry"
)

const WallpaperPresetExtension = "nhdwp"

const wallpaperPresetProgID = "NahidaDesktop.WallpaperScene"

// SyncWallpaperFileAssociation repairs the installer's registration after an in-place update.
func SyncWallpaperFileAssociation() error {
	if !Packaged() || !nsisInstalled() {
		return nil
	}
	executable, err := executablePath()
	if err != nil {
		return fmt.Errorf("resolve executable for wallpaper file association: %w", err)
	}
	userClasses, _, err := registry.CreateKey(registry.CURRENT_USER, `Software\Classes`, registry.READ|registry.WRITE)
	if err != nil {
		return fmt.Errorf("open user file associations: %w", err)
	}
	defer func() { _ = userClasses.Close() }()
	machineClasses, err := registry.OpenKey(registry.LOCAL_MACHINE, `Software\Classes`, registry.READ)
	if err != nil {
		return fmt.Errorf("open machine file associations: %w", err)
	}
	defer func() { _ = machineClasses.Close() }()
	changed, err := syncWallpaperFileAssociation(userClasses, machineClasses, executable)
	if changed {
		_, _, _ = shellChangeNotify.Call(shcneAssocChanged, 0, 0, 0)
	}
	return err
}

func syncWallpaperFileAssociation(userClasses, machineClasses registry.Key, executable string) (bool, error) {
	const extension = "." + WallpaperPresetExtension
	userDefault, err := wallpaperAssociationDefault(userClasses, extension)
	if err != nil {
		return false, err
	}
	setDefault := false
	if userDefault == "" {
		machineDefault, err := wallpaperAssociationDefault(machineClasses, extension)
		if err != nil {
			return false, err
		}
		setDefault = machineDefault == ""
	}

	type registryValue struct{ path, name, value string }
	values := []registryValue{
		{wallpaperPresetProgID, "", "Nahida Live Wallpaper Scene"},
		{wallpaperPresetProgID + `\DefaultIcon`, "", fmt.Sprintf(`"%s",0`, executable)},
		{wallpaperPresetProgID + `\shell\open\command`, "", fmt.Sprintf(`"%s" "%%1"`, executable)},
		{extension + `\OpenWithProgids`, wallpaperPresetProgID, ""},
	}
	if setDefault {
		values = append(values, registryValue{extension, "", wallpaperPresetProgID})
	}
	changed := false
	for _, value := range values {
		key, _, err := registry.CreateKey(userClasses, value.path, registry.QUERY_VALUE|registry.SET_VALUE)
		if err != nil {
			return changed, fmt.Errorf("open or create wallpaper association key %s: %w", value.path, err)
		}
		if !stringValueEquals(key, value.name, value.value) {
			err = key.SetStringValue(value.name, value.value)
			changed = changed || err == nil
		}
		if err := errors.Join(err, key.Close()); err != nil {
			return changed, fmt.Errorf("sync wallpaper association key %s: %w", value.path, err)
		}
	}
	return changed, nil
}

func wallpaperAssociationDefault(classes registry.Key, extension string) (string, error) {
	key, err := registry.OpenKey(classes, extension, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("open file association for %s: %w", extension, err)
	}
	defer func() { _ = key.Close() }()
	value, _, err := key.GetStringValue("")
	if errors.Is(err, registry.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read default file association for %s: %w", extension, err)
	}
	return value, nil
}
