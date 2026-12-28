package ui

import (
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
)

type viewerGPUResource[T interface{ Release() }] struct {
	value T
	refs  int
	drop  func()
}

// The cache keeps an entry only while its owners still reference it.
type viewerGPUCache[K comparable, T interface{ Release() }] struct {
	mu      sync.Mutex
	entries map[K]*viewerGPUResource[T]
}

func (c *viewerGPUCache[K, T]) acquire(key K, create func() (T, error)) (*viewerGPUResource[T], error) {
	c.mu.Lock()
	if resource := c.entries[key]; resource != nil {
		resource.refs++
		c.mu.Unlock()
		return resource, nil
	}
	c.mu.Unlock()
	value, err := create()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if resource := c.entries[key]; resource != nil {
		resource.refs++
		c.mu.Unlock()
		value.Release()
		return resource, nil
	}
	resource := &viewerGPUResource[T]{value: value, refs: 1}
	resource.drop = func() {
		c.mu.Lock()
		resource.refs--
		if resource.refs != 0 {
			c.mu.Unlock()
			return
		}
		delete(c.entries, key)
		c.mu.Unlock()
		value.Release()
	}
	if c.entries == nil {
		c.entries = make(map[K]*viewerGPUResource[T])
	}
	c.entries[key] = resource
	c.mu.Unlock()
	return resource, nil
}

func releaseViewerGPUResource[T interface{ Release() }](resource *viewerGPUResource[T], value T) {
	if resource != nil {
		resource.drop()
	} else {
		value.Release()
	}
}

func (c *viewerGPUCache[K, T]) retain(resource *viewerGPUResource[T]) {
	c.mu.Lock()
	resource.refs++
	c.mu.Unlock()
}

type viewerBufferKey struct {
	generation uint64
	content    [sha256.Size]byte
	bind       uint32
}

type viewerTextureKey struct {
	generation    uint64
	content       [sha256.Size]byte
	format        uint32
	width, height uint32
	generateMips  bool
	resample      bool
}

var (
	viewerResourceID  atomic.Uint64
	viewerBuffers     viewerGPUCache[viewerBufferKey, d3d.Buffer]
	viewerTextures    viewerGPUCache[viewerTextureKey, d3d.ShaderResourceView]
	viewerSkinWeights viewerGPUCache[viewerBufferKey, d3d.ShaderResourceView]
)

func viewerBufferHash[T uint32 | float32 | byte](data []T) [sha256.Size]byte {
	var element T
	return sha256.Sum256(
		unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(data))), len(data)*int(unsafe.Sizeof(element))),
	)
}

func uploadViewerBuffer[T uint32 | float32 | byte](
	dev d3d.Device, generation uint64, bind, usage uint32, data []T, content [sha256.Size]byte,
) (d3d.Buffer, *viewerGPUResource[d3d.Buffer], error) {
	if generation == 0 || usage != d3d.USAGE_IMMUTABLE {
		buffer, err := d3d.CreateBufferData(dev, bind, usage, data)
		return buffer, nil, err
	}
	resource, err := viewerBuffers.acquire(viewerBufferKey{generation, content, bind}, func() (d3d.Buffer, error) {
		return d3d.CreateBufferData(dev, bind, usage, data)
	})
	if err != nil {
		return d3d.Buffer{}, nil, err
	}
	return resource.value, resource, nil
}

func (t *viewerTextureData) assetKey() viewerTextureKey {
	hash := sha256.New()
	var level [12]byte
	binary.LittleEndian.PutUint32(level[:4], t.format)
	binary.LittleEndian.PutUint32(level[4:8], t.width)
	binary.LittleEndian.PutUint32(level[8:], t.height)
	_, _ = hash.Write(level[:])
	for i, mip := range t.mips {
		binary.LittleEndian.PutUint64(level[:8], uint64(len(mip)))
		binary.LittleEndian.PutUint32(level[8:], t.pitches[i])
		_, _ = hash.Write(level[:])
		_, _ = hash.Write(mip)
	}
	key := viewerTextureKey{
		format: t.format, width: t.width, height: t.height, generateMips: t.generateMips, resample: t.resample,
	}
	copy(key.content[:], hash.Sum(nil))
	return key
}

func (t *viewerTextureData) uploadAsset(g fairy.GPU, key viewerTextureKey) (viewerTextureGPU, error) {
	create := func() (d3d.ShaderResourceView, error) {
		return t.upload(g.Device, g.Context, g.Generation)
	}
	var view d3d.ShaderResourceView
	var resource *viewerGPUResource[d3d.ShaderResourceView]
	var err error
	if g.Generation == 0 {
		view, err = create()
	} else {
		key.generation = g.Generation
		resource, err = viewerTextures.acquire(key, create)
		if err == nil {
			view = resource.value
		}
	}
	if err != nil {
		return viewerTextureGPU{}, err
	}
	return viewerTextureGPU{
		view: view, resource: resource, resourceID: viewerResourceID.Add(1), flags: t.flags,
		normalMode: t.normalMode, format: t.sourceFormat, outlineMask: t.outlineMask, wwmiFTM: t.wwmiFTM,
	}, nil
}

func uploadViewerSkinBlend(dev d3d.Device, generation uint64, packed []uint32) (viewerSkinBlend, error) {
	vertices := len(packed) / 4
	create := func() (d3d.ShaderResourceView, error) {
		buffer, err := dev.CreateBuffer(&d3d.BufferDesc{
			ByteWidth: uint32(len(packed) * 4), Usage: d3d.USAGE_IMMUTABLE, BindFlags: d3d.BIND_SHADER_RESOURCE,
			MiscFlags: d3d.RESOURCE_MISC_BUFFER_STRUCTURED, StructureByteStride: 16,
		}, &d3d.SubresourceData{SysMem: unsafe.Pointer(unsafe.SliceData(packed))})
		if err != nil {
			return d3d.ShaderResourceView{}, err
		}
		defer buffer.Release()
		return structuredView(dev, buffer, vertices)
	}
	if generation == 0 {
		view, err := create()
		return viewerSkinBlend{view: view, vertices: vertices}, err
	}
	key := viewerBufferKey{generation, viewerBufferHash(packed), d3d.BIND_SHADER_RESOURCE}
	resource, err := viewerSkinWeights.acquire(key, create)
	if err != nil {
		return viewerSkinBlend{}, err
	}
	return viewerSkinBlend{view: resource.value, resource: resource, vertices: vertices}, nil
}
