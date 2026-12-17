package modelviewer

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/cpu"

	"nahida.live/desktop/internal/nativecompute"
)

type packedSkinningVariant uintptr

const (
	packedSkinningLegacy packedSkinningVariant = iota
	packedSkinningObject
	packedSkinningObjectDirect
	packedSkinningEFMITyped
	packedSkinningEFMICompact
)

type skinningProcs struct {
	shapePose, shapeBlend, cyclic uintptr
	legacy, variants, efmi        uintptr
}

func lookupSkinningFrames(library *nativecompute.Library) (skinningProcs, error) {
	var procs skinningProcs
	if !cpu.X86.HasAVX {
		return procs, nil
	}

	supported := func(symbol string) (bool, error) {
		proc, err := library.Lookup(symbol)
		if err != nil || proc == 0 {
			return false, err
		}
		ok, _, _ := syscall.SyscallN(proc)
		return uint32(ok) != 0, nil
	}
	avx, avxErr := supported("skinning_avx_supported")
	if avx {
		var shapeErr, blendErr, cyclicErr error
		procs.shapeBlend, blendErr = library.Lookup("blend_shape_rows")
		procs.shapePose, shapeErr = library.Lookup("shape_pose_frame")
		procs.cyclic, cyclicErr = library.Lookup("cyclic_skinning_frame")
		avxErr = errors.Join(shapeErr, blendErr, cyclicErr)
	}
	if !cpu.X86.HasF16C {
		return procs, avxErr
	}

	packed, packedErr := supported("packed_skinning_supported")
	if packed {
		var legacyErr, variantsErr, efmiErr error
		procs.legacy, legacyErr = library.Lookup("packed_skinning_frame")
		procs.variants, variantsErr = library.Lookup("packed_skinning_variant_frame")
		procs.efmi, efmiErr = library.Lookup("packed_skinning_efmi_frame")
		packedErr = errors.Join(legacyErr, variantsErr, efmiErr)
	}
	return procs, errors.Join(avxErr, packedErr)
}

func (k *shapePoseKernel) blendNativeShapes(phase float64) {
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&k.base[0])
	pins.Pin(&k.nativeShapes[0])
	pins.Pin(&k.frame.Positions[0])
	pins.Pin(&k.frame.Normals[0])
	if k.frame.Tangents != nil {
		pins.Pin(&k.frame.Tangents[0])
	}
	for i, pass := range k.passes {
		pins.Pin(k.nativeShapes[i].target)
		k.nativeShapes[i].weight = computeShapePassWeight(pass, phase)
	}

	workers := min(runtime.GOMAXPROCS(0), max(1, k.vertexCount/16384))
	if workers == 1 {
		k.blendShapeRange(0, k.vertexCount)
		return
	}
	var group sync.WaitGroup
	for i := 1; i < workers; i++ {
		group.Go(func() { k.blendShapeRange(k.vertexCount*i/workers, k.vertexCount*(i+1)/workers) })
	}
	k.blendShapeRange(0, k.vertexCount/workers)
	group.Wait()
}

func (k *shapePoseKernel) blendShapeRange(first, end int) {
	var tangent *float32
	if k.frame.Tangents != nil {
		tangent = &k.frame.Tangents[first*4]
	}
	_, _, _ = syscall.SyscallN(k.nativeBlend,
		uintptr(unsafe.Pointer(&k.base[0])), uintptr(first), uintptr(end-first),
		uintptr(unsafe.Pointer(&k.nativeShapes[0])), uintptr(len(k.nativeShapes)),
		uintptr(unsafe.Pointer(&k.frame.Positions[first*3])), uintptr(unsafe.Pointer(&k.frame.Normals[first*3])),
		uintptr(unsafe.Pointer(tangent)))
}

func (k *shapePoseKernel) applyNativePose(palette []float32) {
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&k.blend.weights[0])
	pins.Pin(&k.blend.bones[0])
	pins.Pin(&palette[0])
	pins.Pin(&k.frame.Positions[0])
	pins.Pin(&k.frame.Normals[0])
	pins.Pin(&k.frame.Tangents[0])
	_, _, _ = syscall.SyscallN(k.native, uintptr(k.vertexCount), uintptr(k.boneCount),
		uintptr(unsafe.Pointer(&k.blend.weights[0])), uintptr(unsafe.Pointer(&k.blend.bones[0])),
		uintptr(unsafe.Pointer(&palette[0])), uintptr(unsafe.Pointer(&k.frame.Positions[0])),
		uintptr(unsafe.Pointer(&k.frame.Normals[0])), uintptr(unsafe.Pointer(&k.frame.Tangents[0])),
	)
}

func (b computeBlend) applyCyclicPose(proc uintptr, palette, base []float32, frame ComputeFrame) {
	var pins runtime.Pinner
	defer pins.Unpin()
	pins.Pin(&b.weights[0])
	pins.Pin(&b.bones[0])
	pins.Pin(&palette[0])
	pins.Pin(&base[0])
	pins.Pin(&frame.Positions[0])
	pins.Pin(&frame.Normals[0])
	_, _, _ = syscall.SyscallN(proc, uintptr(len(b.weights)/4),
		uintptr(unsafe.Pointer(&b.weights[0])), uintptr(unsafe.Pointer(&b.bones[0])),
		uintptr(unsafe.Pointer(&palette[0])), uintptr(unsafe.Pointer(&base[0])),
		uintptr(unsafe.Pointer(&frame.Positions[0])), uintptr(unsafe.Pointer(&frame.Normals[0])),
	)
}

// packedSkinningFrameArgs follows the C layout of FrameArgs in native/desktop_kernels/src/packed_skinning.rs.
type packedSkinningFrameArgs struct {
	base, weights      *float32
	bones              *int32
	palette0, palette1 *float32
	positions, normals *float32
	vertexCount        uintptr
	boneCount          uintptr
	fraction           float64
}

type packedSkinningShape struct {
	target *float32
	weight float64
}

func runPackedSkinningFrame(
	proc uintptr,
	variant packedSkinningVariant,
	args packedSkinningFrameArgs,
	shapes []packedSkinningShape,
) error {
	var pins runtime.Pinner
	// The address of args must survive Go callback reentry, including a stack move.
	pins.Pin(&args)
	pins.Pin(args.base)
	pins.Pin(args.weights)
	pins.Pin(args.bones)
	pins.Pin(args.palette0)
	pins.Pin(args.palette1)
	pins.Pin(args.positions)
	pins.Pin(args.normals)
	if len(shapes) != 0 {
		pins.Pin(&shapes[0])
		for _, shape := range shapes {
			pins.Pin(shape.target)
		}
	}
	defer pins.Unpin()

	var result uintptr
	switch variant {
	case packedSkinningLegacy:
		result, _, _ = syscall.SyscallN(proc, uintptr(unsafe.Pointer(&args)))
	case packedSkinningEFMITyped, packedSkinningEFMICompact:
		result, _, _ = syscall.SyscallN(
			proc,
			uintptr(unsafe.Pointer(&args)),
			uintptr(variant),
			uintptr(unsafe.Pointer(unsafe.SliceData(shapes))),
			uintptr(len(shapes)),
		)
	default:
		result, _, _ = syscall.SyscallN(proc, uintptr(unsafe.Pointer(&args)), uintptr(variant))
	}
	switch code := int(result); {
	case code == 0:
		return nil
	case code == -2:
		return errors.New("packed dual-quaternion position exceeds finite float16 range")
	case code > 0:
		return fmt.Errorf("invalid packed dual-quaternion pose at vertex %d", code-1)
	default:
		return fmt.Errorf("packed skinning returned status %d", code)
	}
}
