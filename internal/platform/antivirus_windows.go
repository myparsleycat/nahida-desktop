package platform

import (
	"errors"

	"golang.org/x/sys/windows"
)

func IsAntivirusBlockedFile(err error) bool {
	return errors.Is(err, windows.ERROR_VIRUS_INFECTED) || errors.Is(err, windows.ERROR_VIRUS_DELETED)
}
