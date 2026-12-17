package modelviewer

import (
	"runtime"
	"syscall"
	"unsafe"
)

type viewerKernels struct {
	gunzip  uintptr
	bc7     ddsDecoder
	normals uintptr
}

func (k viewerKernels) inflate(src, dst []byte) bool {
	if k.gunzip == 0 {
		return false
	}
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&src[0])
	pins.Pin(&dst[0])
	ok, _, _ := syscall.SyscallN(
		k.gunzip,
		uintptr(unsafe.Pointer(&src[0])),
		uintptr(len(src)),
		uintptr(unsafe.Pointer(&dst[0])),
		uintptr(len(dst)),
	)
	return uint32(ok) != 0
}

func (w *normalWorkspace) nativeAverage(current []float32, count, size int) bool {
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&current[0])
	pins.Pin(&w.keys[0])
	pins.Pin(&w.slots[0])
	pins.Pin(&w.groups[0])
	pins.Pin(&w.sums[0])
	pins.Pin(&w.output[0])
	ok, _, _ := syscall.SyscallN(
		w.proc,
		uintptr(unsafe.Pointer(&current[0])),
		uintptr(count),
		uintptr(unsafe.Pointer(&w.keys[0])),
		uintptr(unsafe.Pointer(&w.slots[0])),
		uintptr(size),
		uintptr(unsafe.Pointer(&w.groups[0])),
		uintptr(unsafe.Pointer(&w.sums[0])),
		uintptr(unsafe.Pointer(&w.output[0])),
	)
	return uint32(ok) != 0
}

type ddsDecoder uintptr

const goDDS ddsDecoder = 0

func (d ddsDecoder) decodeBC7Row(row []byte, width uint32, dst []byte, y uint32) {
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&row[0])
	pins.Pin(&dst[0])
	_, _, _ = syscall.SyscallN(
		uintptr(d),
		uintptr(unsafe.Pointer(&row[0])),
		uintptr(width),
		uintptr(unsafe.Pointer(&dst[0])),
		uintptr(len(dst)/4),
		uintptr(y),
	)
}
