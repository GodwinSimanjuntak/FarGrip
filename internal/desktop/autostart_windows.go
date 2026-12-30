package desktop

import (
	"os"

	"fargrip/internal/migrate"
	"fargrip/internal/winapi"

	"golang.org/x/sys/windows/registry"
)

func AutostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, winapi.RunKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue(migrate.AutostartName())
	return err == nil && v != ""
}

func SetAutostart(on bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, winapi.RunKeyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		err := k.DeleteValue(migrate.AutostartName())
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(migrate.AutostartName(), migrate.AutostartCmd(exe))
}
