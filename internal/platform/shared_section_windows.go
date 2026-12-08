//go:build windows

package platform

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SharedSection is a named, pagefile-backed file mapping that other processes of the current user open for
// reading, such as the game the in-game overlay is drawn in when it cannot open the overlay's texture.
type SharedSection struct {
	Name   string
	handle windows.Handle
	addr   uintptr
	size   int
}

// NewSharedSection creates the mapping name of size bytes. Only the current user may read or write it; a game
// that runs elevated still reads it, since reading an object of lower integrity is allowed.
func NewSharedSection(name string, size int) (*SharedSection, error) {
	if size <= 0 {
		return nil, fmt.Errorf("invalid shared section size: %d", size)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("read token user: %w", err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;GRGW;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, fmt.Errorf("build section security: %w", err)
	}
	attributes := windows.SecurityAttributes{SecurityDescriptor: descriptor}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}

	handle, err := windows.CreateFileMapping(
		windows.InvalidHandle, &attributes, windows.PAGE_READWRITE, uint32(uint64(size)>>32), uint32(size), namePtr,
	)
	if handle != 0 && errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("create section %s: %w", name, err)
	}
	if handle == 0 {
		return nil, fmt.Errorf("create section %s: %w", name, err)
	}
	addr, err := windows.MapViewOfFile(handle, windows.FILE_MAP_WRITE, 0, 0, uintptr(size))
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("map section %s: %w", name, err)
	}
	return &SharedSection{Name: name, handle: handle, addr: addr, size: size}, nil
}

// Bytes is the mapped view; it is valid until Close.
func (s *SharedSection) Bytes() []byte {
	return unsafe.Slice((*byte)(unsafe.Add(nil, s.addr)), s.size)
}

func (s *SharedSection) Close() error {
	if s == nil || s.handle == 0 {
		return nil
	}
	err := errors.Join(windows.UnmapViewOfFile(s.addr), windows.CloseHandle(s.handle))
	s.handle, s.addr = 0, 0
	return err
}
