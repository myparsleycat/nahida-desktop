//go:build windows

// Package d3dtest compiles compute shaders with the compiler every Windows
// install carries in System32 and runs them on WARP, the software rasterizer,
// so tests of shaders shipped in mods need no GPU, driver, SDK or game. Only
// tests import it.
package d3dtest

import (
	"encoding/binary"
	"fmt"
	"math"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	d3dCompilerDLL         = windows.NewLazySystemDLL("d3dcompiler_47.dll")
	procD3DCompileFromFile = d3dCompilerDLL.NewProc("D3DCompileFromFile")
	d3d11DLL               = windows.NewLazySystemDLL("d3d11.dll")
	procD3D11CreateDevice  = d3d11DLL.NewProc("D3D11CreateDevice")
)

// DXGI formats of typed buffer views.
const (
	FormatR32G32B32A32Float = 2
	FormatR32G32B32A32Uint  = 3
	FormatR32Float          = 41
	FormatR32Uint           = 42
)

const (
	// 3DMigoto compiles custom shaders at this level, which also decides which
	// loops must unroll.
	compileOptimizationLevel3 = 1 << 15
	// D3D_COMPILE_STANDARD_FILE_INCLUDE resolves includes against the directory
	// of the file being compiled, as 3DMigoto does.
	standardFileInclude = 1

	bindShaderResource   = 0x8
	bindUnorderedAccess  = 0x80
	miscBufferStructured = 0x40
	usageStaging         = 3
	cpuAccessRead        = 0x20000
	mapRead              = 1
	viewDimensionBuffer  = 1
)

func formatSize(format uint32) (int, bool) {
	switch format {
	case FormatR32G32B32A32Float, FormatR32G32B32A32Uint:
		return 16, true
	case FormatR32Float, FormatR32Uint:
		return 4, true
	}
	return 0, false
}

type d3dMacro struct{ name, definition *byte }

// Compile compiles the compute shader at path with entry point main, as
// 3DMigoto compiles a cs = file, and returns its bytecode or the compiler's
// messages as the error.
func Compile(path string, defines ...string) ([]byte, error) {
	if err := procD3DCompileFromFile.Find(); err != nil {
		return nil, fmt.Errorf("system shader compiler unavailable: %w", err)
	}
	file, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	entry, _ := windows.BytePtrFromString("main")
	target, _ := windows.BytePtrFromString("cs_5_0")
	macros := make([]d3dMacro, 0, len(defines)+2)
	for _, define := range append([]string{"COMPUTE_SHADER"}, defines...) {
		name, value := define, "1"
		for index := range len(define) {
			if define[index] == '=' {
				name, value = define[:index], define[index+1:]
				break
			}
		}
		namePtr, _ := windows.BytePtrFromString(name)
		valuePtr, _ := windows.BytePtrFromString(value)
		macros = append(macros, d3dMacro{namePtr, valuePtr})
	}
	macros = append(macros, d3dMacro{})

	var code, messages unsafe.Pointer
	hr, _, _ := syscall.SyscallN(
		procD3DCompileFromFile.Addr(),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(&macros[0])),
		standardFileInclude,
		uintptr(unsafe.Pointer(entry)),
		uintptr(unsafe.Pointer(target)),
		compileOptimizationLevel3,
		0,
		uintptr(unsafe.Pointer(&code)),
		uintptr(unsafe.Pointer(&messages)),
	)
	defer release(messages)
	defer release(code)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("compile %s: hr 0x%08x\n%s", path, uint32(hr), blobBytes(messages))
	}
	return blobBytes(code), nil
}

func method(object unsafe.Pointer, index int) uintptr {
	vtable := *(*unsafe.Pointer)(object)
	return *(*uintptr)(unsafe.Add(vtable, index*int(unsafe.Sizeof(uintptr(0)))))
}

func release(object unsafe.Pointer) {
	if object != nil {
		_, _, _ = syscall.SyscallN(method(object, 2), uintptr(object))
	}
}

func blobBytes(blob unsafe.Pointer) []byte {
	if blob == nil {
		return nil
	}
	pointer, _, _ := syscall.SyscallN(method(blob, 3), uintptr(blob))
	size, _, _ := syscall.SyscallN(method(blob, 4), uintptr(blob))
	if size == 0 {
		return nil
	}
	data := make([]byte, size)
	copy(data, unsafe.Slice((*byte)(unsafe.Pointer(pointer)), size)) //nolint:govet // a blob's buffer is not Go memory
	return data
}

func hresult(operation string, hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("%s: hr 0x%08x", operation, uint32(hr))
	}
	return nil
}

// Device is a D3D11 device on WARP with its immediate context. Every object
// it creates is released when the test ends.
type Device struct {
	t       testing.TB
	device  unsafe.Pointer
	context unsafe.Pointer
	objects []unsafe.Pointer
}

func NewDevice(tb testing.TB) *Device {
	tb.Helper()
	if err := procD3D11CreateDevice.Find(); err != nil {
		tb.Fatalf("D3D11 unavailable: %v", err)
	}
	const driverWARP, featureLevel11 = 5, 0xb000
	levels := []uint32{featureLevel11}
	var device, context unsafe.Pointer
	var level uint32
	hr, _, _ := syscall.SyscallN(
		procD3D11CreateDevice.Addr(),
		0, driverWARP, 0, 0,
		uintptr(unsafe.Pointer(&levels[0])), 1, 7,
		uintptr(unsafe.Pointer(&device)),
		uintptr(unsafe.Pointer(&level)),
		uintptr(unsafe.Pointer(&context)),
	)
	if err := hresult("create WARP device", hr); err != nil {
		tb.Fatal(err)
	}
	d := &Device{t: tb, device: device, context: context}
	tb.Cleanup(func() {
		for index := len(d.objects) - 1; index >= 0; index-- {
			release(d.objects[index])
		}
		release(d.context)
		release(d.device)
	})
	return d
}

func (d *Device) keep(object unsafe.Pointer, operation string, hr uintptr) unsafe.Pointer {
	d.t.Helper()
	if err := hresult(operation, hr); err != nil {
		d.t.Fatal(err)
	}
	d.objects = append(d.objects, object)
	return object
}

type bufferDesc struct {
	byteWidth, usage, bindFlags, cpuAccess, misc, stride uint32
}

type subresourceData struct {
	data       unsafe.Pointer
	pitch      uint32
	slicePitch uint32
}

type bufferViewDesc struct {
	format, dimension uint32
	first, count      uint32
	flags             uint32
	_                 uint32
}

// Buffer is a GPU buffer with a shader resource view and an unordered access
// view over it.
type Buffer struct {
	resource, srv, uav unsafe.Pointer
	size               int
}

// SRV and UAV return the views for binding.
func (b Buffer) SRV() unsafe.Pointer { return b.srv }
func (b Buffer) UAV() unsafe.Pointer { return b.uav }

// Structured creates a structured buffer of stride-byte elements holding data.
func (d *Device) Structured(data []byte, stride int) Buffer {
	d.t.Helper()
	if stride <= 0 || len(data) == 0 || len(data)%stride != 0 {
		d.t.Fatalf("structured buffer of %d bytes does not hold %d-byte elements", len(data), stride)
	}
	return d.buffer(data, stride, 0, len(data)/stride)
}

// Typed creates a buffer whose views read and write elements of format.
func (d *Device) Typed(data []byte, format uint32) Buffer {
	d.t.Helper()
	size, ok := formatSize(format)
	if !ok || len(data) == 0 || len(data)%size != 0 {
		d.t.Fatalf("typed buffer of %d bytes does not hold elements of format %d", len(data), format)
	}
	return d.buffer(data, 0, format, len(data)/size)
}

func (d *Device) buffer(data []byte, stride int, format uint32, elements int) Buffer {
	d.t.Helper()
	desc := bufferDesc{byteWidth: uint32(len(data)), bindFlags: bindShaderResource | bindUnorderedAccess}
	if stride > 0 {
		desc.misc, desc.stride = miscBufferStructured, uint32(stride)
	}
	initial := subresourceData{data: unsafe.Pointer(&data[0])}
	var resource unsafe.Pointer
	hr, _, _ := syscall.SyscallN(method(d.device, 3), uintptr(d.device),
		uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&initial)), uintptr(unsafe.Pointer(&resource)))
	d.keep(resource, "create buffer", hr)

	view := bufferViewDesc{format: format, dimension: viewDimensionBuffer, count: uint32(elements)}
	var srv, uav unsafe.Pointer
	hr, _, _ = syscall.SyscallN(method(d.device, 7), uintptr(d.device),
		uintptr(resource), uintptr(unsafe.Pointer(&view)), uintptr(unsafe.Pointer(&srv)))
	d.keep(srv, "create buffer SRV", hr)
	uavDesc := view
	hr, _, _ = syscall.SyscallN(method(d.device, 8), uintptr(d.device),
		uintptr(resource), uintptr(unsafe.Pointer(&uavDesc)), uintptr(unsafe.Pointer(&uav)))
	d.keep(uav, "create buffer UAV", hr)
	return Buffer{resource: resource, srv: srv, uav: uav, size: len(data)}
}

type texture1DDesc struct {
	width, mips, array, format, usage, bind, cpu, misc uint32
}

// IniParams creates the Texture1D 3DMigoto binds at t120 with the rows given
// and the rest zero, and returns its view.
func (d *Device) IniParams(rows map[int][4]float32) unsafe.Pointer {
	d.t.Helper()
	width := 256
	for row := range rows {
		width = max(width, row+1)
	}
	values := make([]float32, width*4)
	for row, value := range rows {
		copy(values[4*row:], value[:])
	}
	desc := texture1DDesc{
		width: uint32(width), mips: 1, array: 1, format: FormatR32G32B32A32Float, bind: bindShaderResource,
	}
	initial := subresourceData{data: unsafe.Pointer(&values[0]), pitch: uint32(4 * len(values))}
	var texture, srv unsafe.Pointer
	hr, _, _ := syscall.SyscallN(method(d.device, 4), uintptr(d.device),
		uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&initial)), uintptr(unsafe.Pointer(&texture)))
	d.keep(texture, "create IniParams", hr)
	hr, _, _ = syscall.SyscallN(method(d.device, 7), uintptr(d.device),
		uintptr(texture), 0, uintptr(unsafe.Pointer(&srv)))
	return d.keep(srv, "create IniParams SRV", hr)
}

// Shader creates a compute shader from bytecode.
func (d *Device) Shader(code []byte) unsafe.Pointer {
	d.t.Helper()
	var object unsafe.Pointer
	hr, _, _ := syscall.SyscallN(method(d.device, 18), uintptr(d.device),
		uintptr(unsafe.Pointer(&code[0])), uintptr(len(code)), 0, uintptr(unsafe.Pointer(&object)))
	return d.keep(object, "create compute shader", hr)
}

// Bindings maps registers to views.
type Bindings struct {
	SRV map[int]unsafe.Pointer
	UAV map[int]unsafe.Pointer
}

// Dispatch runs shader with the views bound, then unbinds them.
func (d *Device) Dispatch(shader unsafe.Pointer, views Bindings, groups [3]int) {
	d.t.Helper()
	const csSetShaderResources, csSetUAVs, csSetShader, dispatch = 67, 68, 69, 41
	for slot, view := range views.SRV {
		list := []unsafe.Pointer{view}
		_, _, _ = syscall.SyscallN(method(d.context, csSetShaderResources), uintptr(d.context),
			uintptr(slot), 1, uintptr(unsafe.Pointer(&list[0])))
	}
	for slot, view := range views.UAV {
		list := []unsafe.Pointer{view}
		_, _, _ = syscall.SyscallN(method(d.context, csSetUAVs), uintptr(d.context),
			uintptr(slot), 1, uintptr(unsafe.Pointer(&list[0])), 0)
	}
	_, _, _ = syscall.SyscallN(method(d.context, csSetShader), uintptr(d.context), uintptr(shader), 0, 0)
	_, _, _ = syscall.SyscallN(method(d.context, dispatch), uintptr(d.context),
		uintptr(groups[0]), uintptr(groups[1]), uintptr(groups[2]))
	for slot := range views.SRV {
		list := []unsafe.Pointer{nil}
		_, _, _ = syscall.SyscallN(method(d.context, csSetShaderResources), uintptr(d.context),
			uintptr(slot), 1, uintptr(unsafe.Pointer(&list[0])))
	}
	for slot := range views.UAV {
		list := []unsafe.Pointer{nil}
		_, _, _ = syscall.SyscallN(method(d.context, csSetUAVs), uintptr(d.context),
			uintptr(slot), 1, uintptr(unsafe.Pointer(&list[0])), 0)
	}
}

func (d *Device) CopyToVertexBuffer(buffer Buffer, stride uint32) Buffer {
	d.t.Helper()
	const bindVertexBuffer, iaSetVertexBuffers, iaGetVertexBuffers, copyResource = 1, 18, 79, 47
	desc := bufferDesc{byteWidth: uint32(buffer.size), bindFlags: bindVertexBuffer, stride: stride}
	var vertex unsafe.Pointer
	hr, _, _ := syscall.SyscallN(method(d.device, 3), uintptr(d.device),
		uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&vertex)))
	d.keep(vertex, "create vertex buffer", hr)
	_, _, _ = syscall.SyscallN(method(d.context, copyResource), uintptr(d.context), uintptr(vertex),
		uintptr(buffer.resource))

	var offset uint32
	_, _, _ = syscall.SyscallN(method(d.context, iaSetVertexBuffers), uintptr(d.context), 0, 1,
		uintptr(unsafe.Pointer(&vertex)), uintptr(unsafe.Pointer(&stride)), uintptr(unsafe.Pointer(&offset)))
	var bound unsafe.Pointer
	var boundStride, boundOffset uint32
	_, _, _ = syscall.SyscallN(method(d.context, iaGetVertexBuffers), uintptr(d.context), 0, 1,
		uintptr(unsafe.Pointer(&bound)), uintptr(unsafe.Pointer(&boundStride)), uintptr(unsafe.Pointer(&boundOffset)))
	if bound != nil {
		release(bound)
	}
	if bound != vertex || boundStride != stride || boundOffset != offset {
		d.t.Fatalf("vertex binding got (%p, %d, %d), want (%p, %d, %d)",
			bound, boundStride, boundOffset, vertex, stride, offset)
	}
	return Buffer{resource: vertex, size: buffer.size}
}

type mappedSubresource struct {
	data       unsafe.Pointer
	rowPitch   uint32
	depthPitch uint32
}

// Read returns the contents of buffer through a staging copy.
func (d *Device) Read(buffer Buffer) []byte {
	d.t.Helper()
	const copyResource, mapMethod, unmapMethod = 47, 14, 15
	desc := bufferDesc{byteWidth: uint32(buffer.size), usage: usageStaging, cpuAccess: cpuAccessRead}
	var staging unsafe.Pointer
	hr, _, _ := syscall.SyscallN(method(d.device, 3), uintptr(d.device),
		uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&staging)))
	d.keep(staging, "create staging buffer", hr)
	_, _, _ = syscall.SyscallN(method(d.context, copyResource), uintptr(d.context), uintptr(staging),
		uintptr(buffer.resource))
	var mapped mappedSubresource
	hr, _, _ = syscall.SyscallN(method(d.context, mapMethod), uintptr(d.context), uintptr(staging), 0, mapRead,
		0, uintptr(unsafe.Pointer(&mapped)))
	if err := hresult("map staging copy", hr); err != nil {
		d.t.Fatal(err)
	}
	out := make([]byte, buffer.size)
	copy(out, unsafe.Slice((*byte)(mapped.data), buffer.size))
	_, _, _ = syscall.SyscallN(method(d.context, unmapMethod), uintptr(d.context), uintptr(staging), 0)
	return out
}

// Words returns data as little-endian 32-bit words.
func Words(data []byte) []uint32 {
	out := make([]uint32, len(data)/4)
	for index := range out {
		out[index] = binary.LittleEndian.Uint32(data[4*index:])
	}
	return out
}

// Bytes returns words as little-endian bytes.
func Bytes(words []uint32) []byte {
	data := make([]byte, 4*len(words))
	for index, word := range words {
		binary.LittleEndian.PutUint32(data[4*index:], word)
	}
	return data
}

// FloatBits returns the bit patterns of values.
func FloatBits(values ...float32) []uint32 {
	out := make([]uint32, len(values))
	for index, value := range values {
		out[index] = math.Float32bits(value)
	}
	return out
}
