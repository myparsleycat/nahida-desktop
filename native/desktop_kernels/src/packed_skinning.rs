use core::arch::x86_64::*;
use core::slice;

#[repr(C)]
pub struct FrameArgs {
    base: *const f32,
    weights: *const f32,
    bones: *const i32,
    palette0: *const f32,
    palette1: *const f32,
    positions: *mut f32,
    normals: *mut f32,
    vertex_count: usize,
    bone_count: usize,
    fraction: f64,
}

#[repr(C)]
pub struct ShapePass {
    target: *const f32,
    weight: f64,
}

const LEGACY: u32 = 0;
const OBJECT: u32 = 1;
const OBJECT_DIRECT: u32 = 2;
const EFMI_TYPED: u32 = 3;
const EFMI_COMPACT: u32 = 4;
const SHAPE_POSE: u32 = 5;

#[unsafe(no_mangle)]
pub extern "C" fn skinning_avx_supported() -> u32 {
    u32::from(is_x86_feature_detected!("avx"))
}

#[unsafe(no_mangle)]
pub extern "C" fn packed_skinning_supported() -> u32 {
    u32::from(is_x86_feature_detected!("avx") && is_x86_feature_detected!("f16c"))
}

/// # Safety
///
/// The synchronous caller supplies disjoint output buffers and pins all seven buffers across this call.
/// Each vertex has seven base floats and four prevalidated bone indices and weights.
/// Each selected palette has bone_count records of 14 floats.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn packed_skinning_frame(args: *const FrameArgs) -> isize {
    if packed_skinning_supported() == 0 {
        return -1;
    }
    // SAFETY: The Go binding validates the sizes and keeps the buffers pinned during the call.
    unsafe { skin_frame::<LEGACY>(&*args, &[]) }
}

/// # Safety
///
/// The caller must satisfy the buffer contract of `packed_skinning_frame`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn packed_skinning_variant_frame(
    args: *const FrameArgs,
    variant: u32,
) -> isize {
    if packed_skinning_supported() == 0 {
        return -1;
    }
    // SAFETY: Both variants borrow the same prevalidated buffers as the legacy kernel.
    unsafe {
        match variant {
            OBJECT => skin_frame::<OBJECT>(&*args, &[]),
            OBJECT_DIRECT => skin_frame::<OBJECT_DIRECT>(&*args, &[]),
            _ => -1,
        }
    }
}

/// # Safety
///
/// In addition to `packed_skinning_frame`'s contract, a nonempty shape array and its targets
/// must stay pinned through the call. Each target has seven floats per vertex, like the base.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn packed_skinning_efmi_frame(
    args: *const FrameArgs,
    variant: u32,
    shapes: *const ShapePass,
    shape_count: usize,
) -> isize {
    if packed_skinning_supported() == 0 {
        return -1;
    }
    // SAFETY: The Go binding keeps these arrays pinned and the target lengths match the base.
    unsafe {
        let shapes = if shape_count == 0 {
            &[]
        } else {
            slice::from_raw_parts(shapes, shape_count)
        };
        match variant {
            EFMI_TYPED => skin_frame::<EFMI_TYPED>(&*args, shapes),
            EFMI_COMPACT => skin_frame::<EFMI_COMPACT>(&*args, shapes),
            _ => -1,
        }
    }
}

struct Pose {
    scale: [f64; 3],
    bias: [f64; 3],
    matrix: [f64; 9],
    translation: [f64; 3],
}

#[inline]
#[target_feature(enable = "avx")]
unsafe fn blend_pose<const VARIANT: u32, const SAMPLES: usize>(
    weights: &[f32],
    bones: &[i32],
    palettes: [*const f32; SAMPLES],
    bone_count: usize,
    fraction: f64,
) -> Option<Pose> {
    let unsigned_seed = matches!(
        VARIANT,
        OBJECT_DIRECT | EFMI_TYPED | EFMI_COMPACT | SHAPE_POSE
    );
    let zero = _mm256_setzero_pd();
    let mut scale_bias0 = zero;
    let mut scale_bias1 = zero;
    let mut real = zero;
    let mut dual = zero;
    // SAFETY: The selected records exist and all four vector loads fit in a 14-float record.
    unsafe {
        let reference = _mm256_cvtps_pd(_mm_loadu_ps(palettes[0].add(bones[0] as usize * 14 + 6)));
        for influence in 0..4 {
            let offset = bones[influence] as usize * 14;
            debug_assert!(offset < bone_count * 14);
            let weight = f64::from(weights[influence]);
            let factors = [weight * (1.0 - fraction), weight * fraction];
            for sample in 0..SAMPLES {
                let record = palettes[sample].add(offset);
                let rotation = _mm256_cvtps_pd(_mm_loadu_ps(record.add(6)));
                let products = lanes(_mm256_mul_pd(reference, rotation));
                let dot = products[0] + products[1] + products[2] + products[3];
                let weight = _mm256_set1_pd(factors[sample]);
                let signed = _mm256_set1_pd(
                    if VARIANT != LEGACY && (!unsigned_seed || influence != 0 || sample != 0) {
                        let sign = if dot > 0.0 {
                            1.0
                        } else if dot < 0.0 {
                            -1.0
                        } else {
                            dot
                        };
                        factors[sample] * sign
                    } else if dot < 0.0 {
                        -factors[sample]
                    } else {
                        factors[sample]
                    },
                );
                scale_bias0 = _mm256_add_pd(
                    scale_bias0,
                    _mm256_mul_pd(_mm256_cvtps_pd(_mm_loadu_ps(record)), weight),
                );
                scale_bias1 = _mm256_add_pd(
                    scale_bias1,
                    _mm256_mul_pd(_mm256_cvtps_pd(_mm_loadu_ps(record.add(4))), weight),
                );
                real = _mm256_add_pd(real, _mm256_mul_pd(rotation, signed));
                dual = _mm256_add_pd(
                    dual,
                    _mm256_mul_pd(_mm256_cvtps_pd(_mm_loadu_ps(record.add(10))), signed),
                );
            }
        }
    }

    let scale_bias0 = lanes(scale_bias0);
    let scale_bias1 = lanes(scale_bias1);
    let real_parts = lanes(real);
    let dual_parts = lanes(dual);
    let [qx, qy, qz, qw] = real_parts;
    let length = (qx * qx + qy * qy + qz * qz + qw * qw).sqrt();
    if VARIANT != SHAPE_POSE
        && ((!unsigned_seed && length < 1e-8)
            || scale_bias0
                .iter()
                .chain(&scale_bias1[..2])
                .chain(&real_parts)
                .chain(&dual_parts)
                .any(|v| !v.is_finite()))
    {
        return None;
    }
    let divisor = _mm256_set1_pd(if unsigned_seed && length < 1e-6 {
        1e-6
    } else {
        length
    });
    let (matrix, translation) = transform(
        lanes(_mm256_div_pd(real, divisor)),
        lanes(_mm256_div_pd(dual, divisor)),
    );

    Some(Pose {
        scale: [scale_bias0[0], scale_bias0[1], scale_bias0[2]],
        bias: [scale_bias0[3], scale_bias1[0], scale_bias1[1]],
        matrix,
        translation,
    })
}

/// # Safety
/// Requires AVX. The caller pins four weights and four valid bone indices per vertex and a palette
/// of 14 floats per bone. The in-place position, normal and tangent streams are disjoint
/// and contain 3, 3 and 4 floats per vertex, respectively.
#[unsafe(no_mangle)]
#[target_feature(enable = "avx")]
pub unsafe extern "C" fn shape_pose_frame(
    count: usize,
    bone_count: usize,
    weights: *const f32,
    bones: *const i32,
    palette: *const f32,
    positions: *mut f32,
    normals: *mut f32,
    tangents: *mut f32,
) {
    // SAFETY: The caller validates the streams and bone indices before binding this kernel.
    unsafe {
        let weights = slice::from_raw_parts(weights, count * 4);
        let bones = slice::from_raw_parts(bones, count * 4);
        let positions = slice::from_raw_parts_mut(positions, count * 3);
        let normals = slice::from_raw_parts_mut(normals, count * 3);
        let tangents = slice::from_raw_parts_mut(tangents, count * 4);
        for i in 0..count {
            let Some(Pose {
                scale,
                bias,
                matrix,
                translation,
            }) = blend_pose::<SHAPE_POSE, 1>(
                &weights[i * 4..][..4],
                &bones[i * 4..][..4],
                [palette],
                bone_count,
                0.0,
            )
            else {
                unreachable!()
            };
            let p = &mut positions[i * 3..][..3];
            let n = &mut normals[i * 3..][..3];
            let t = &mut tangents[i * 4..][..4];
            let moved = rotate(
                matrix,
                f64::from(p[0]) * scale[0] + bias[0],
                f64::from(p[1]) * scale[1] + bias[1],
                f64::from(p[2]) * scale[2] + bias[2],
            );
            let normal = rotate(matrix, n[0].into(), n[1].into(), n[2].into());
            let tangent = rotate(matrix, t[0].into(), t[1].into(), t[2].into());
            let [x, y, z] = normal;
            let length = (x * x + y * y + z * z).sqrt();
            let divisor = if length > 1e-8 { length } else { 1.0 };
            for axis in 0..3 {
                p[axis] = (moved[axis] + translation[axis]) as f32;
                n[axis] = (normal[axis] / divisor) as f32;
                t[axis] = tangent[axis] as f32;
            }
        }
    }
}

/// # Safety
/// Requires AVX. Each vertex has seven base floats, four weights and four indices.
/// Nonzero weights reference valid 12-float matrices. The caller pins all buffers
/// and supplies disjoint three-float outputs per vertex.
#[unsafe(no_mangle)]
#[target_feature(enable = "avx")]
pub unsafe extern "C" fn cyclic_skinning_frame(
    count: usize,
    weights: *const f32,
    bones: *const i32,
    palette: *const f32,
    base: *const f32,
    positions: *mut f32,
    normals: *mut f32,
) {
    // SAFETY: The Go binding validates the stream lengths before dispatch.
    let (weights, bones, base, positions, normals) = unsafe {
        (
            slice::from_raw_parts(weights, count * 4),
            slice::from_raw_parts(bones, count * 4),
            slice::from_raw_parts(base, count * 7),
            slice::from_raw_parts_mut(positions, count * 3),
            slice::from_raw_parts_mut(normals, count * 3),
        )
    };
    for i in 0..count {
        let mut rows = [_mm256_setzero_pd(); 3];
        for j in i * 4..i * 4 + 4 {
            if weights[j] == 0.0 {
                continue;
            }
            let weight = _mm256_set1_pd(f64::from(weights[j]));
            // SAFETY: Only nonzero weights have a validated matrix index.
            unsafe {
                let matrix = palette.add(bones[j] as usize * 12);
                for (r, row) in rows.iter_mut().enumerate() {
                    let values = _mm256_cvtps_pd(_mm_loadu_ps(matrix.add(r * 4)));
                    *row = _mm256_add_pd(*row, _mm256_mul_pd(values, weight));
                }
            }
        }
        let s = &base[i * 7..][..7];
        let [x, y, z, w, nx, ny, nz] = [s[0], -s[2], s[1], s[3], s[4], -s[6], s[5]].map(f64::from);
        let mut normal = [0.0; 3];
        for (row, axis) in rows.into_iter().zip([0, 2, 1]) {
            let [a, b, c, d] = lanes(row);
            let position = a * x + b * y + c * z + d * w;
            let direction = a * nx + b * ny + c * nz;
            positions[i * 3 + axis] = if axis == 2 { -position } else { position } as f32;
            normal[axis] = if axis == 2 { -direction } else { direction } as f32;
        }
        normals[i * 3..][..3].copy_from_slice(&normalize(normal));
    }
}

// Packed formats round the rotated normal to float32 before measuring its length.
#[inline]
fn normalize(normal: [f32; 3]) -> [f32; 3] {
    let [x, y, z] = normal.map(f64::from);
    let length = (x * x + y * y + z * z).sqrt();
    if length > 1e-8 {
        [
            (x / length) as f32,
            (y / length) as f32,
            (z / length) as f32,
        ]
    } else {
        normal
    }
}

#[target_feature(enable = "avx,f16c")]
fn skin_frame<const VARIANT: u32>(args: &FrameArgs, shapes: &[ShapePass]) -> isize {
    let efmi = VARIANT == EFMI_TYPED || VARIANT == EFMI_COMPACT;
    let direct = VARIANT == OBJECT_DIRECT;
    // SAFETY: Input lengths, bone indices and buffer lifetimes are part of FrameArgs' contract.
    let (base, weights, bones, palettes, positions, normals) = unsafe {
        (
            slice::from_raw_parts(args.base, args.vertex_count * 7),
            slice::from_raw_parts(args.weights, args.vertex_count * 4),
            slice::from_raw_parts(args.bones, args.vertex_count * 4),
            [args.palette0, args.palette1],
            slice::from_raw_parts_mut(args.positions, args.vertex_count * 3),
            slice::from_raw_parts_mut(args.normals, args.vertex_count * 3),
        )
    };
    let position_limit = _mm_set1_ps(65_520.0);
    let position_abs_mask = _mm_castsi128_ps(_mm_set1_epi32(0x7fff_ffff));

    for (vertex, ((source, weights), bones)) in base
        .chunks_exact(7)
        .zip(weights.chunks_exact(4))
        .zip(bones.chunks_exact(4))
        .enumerate()
    {
        // SAFETY: Both palettes contain bone_count records and all indices were validated.
        let Some(Pose {
            scale,
            bias,
            matrix,
            translation,
        }) = (unsafe {
            blend_pose::<VARIANT, 2>(weights, bones, palettes, args.bone_count, args.fraction)
        })
        else {
            return (vertex + 1) as isize;
        };

        let (base_x, base_y, base_z) = (
            f64::from(source[0]),
            f64::from(source[1]),
            f64::from(source[2]),
        );
        let (mut x, mut y, mut z) = (base_x, base_y, base_z);
        if efmi {
            for shape in shapes {
                // SAFETY: Each target has the same seven-float vertex layout and count as base.
                let target = unsafe { slice::from_raw_parts(shape.target.add(vertex * 7), 3) };
                x += (f64::from(target[0]) - base_x) * shape.weight;
                y += (f64::from(target[1]) - base_y) * shape.weight;
                z += (f64::from(target[2]) - base_z) * shape.weight;
            }
        }
        let (y, z) = if direct {
            (y, z)
        } else if efmi {
            (z, -y)
        } else {
            (-z, y)
        };
        let [x, y, z] = rotate(
            matrix,
            x * scale[0] + bias[0],
            y * scale[1] + bias[1],
            z * scale[2] + bias[2],
        );
        let (y, z) = (y + translation[1], z + translation[2]);
        let (y, z) = if direct {
            (y, z)
        } else if efmi {
            (-z, y)
        } else {
            (z, -y)
        };
        let position = _mm_setr_ps((x + translation[0]) as f32, y as f32, z as f32, 0.0);
        let position = if efmi {
            position
        } else {
            if _mm_movemask_ps(_mm_cmplt_ps(
                _mm_and_ps(position, position_abs_mask),
                position_limit,
            )) != 15
            {
                return -2;
            }
            _mm_cvtph_ps(_mm_cvtps_ph::<{ _MM_FROUND_TO_NEAREST_INT }>(position))
        };

        let (ny, nz) = if VARIANT == EFMI_COMPACT {
            (f64::from(source[6]), -f64::from(source[5]))
        } else {
            (-f64::from(source[6]), f64::from(source[5]))
        };
        let [nx, ny, nz] = rotate(matrix, f64::from(source[4]), ny, nz);
        let (ny, nz) = if direct {
            (ny, nz)
        } else if VARIANT == EFMI_COMPACT {
            (-nz, ny)
        } else {
            (nz, -ny)
        };
        let normal = _mm256_setr_pd(nx, ny, nz, 0.0);
        let normal = if efmi {
            normal
        } else {
            let rounded = _mm256_round_pd::<{ _MM_FROUND_TO_ZERO | _MM_FROUND_NO_EXC }>(normal);
            _mm256_max_pd(
                _mm256_set1_pd(-128.0),
                _mm256_min_pd(_mm256_set1_pd(127.0), rounded),
            )
        };
        let normal = _mm256_cvtpd_ps(normal);
        let mut p = [0.0f32; 4];
        let mut n = [0.0f32; 4];
        // SAFETY: Each local array contains four initialized, writable floats.
        unsafe {
            _mm_storeu_ps(p.as_mut_ptr(), position);
            _mm_storeu_ps(n.as_mut_ptr(), normal);
        }
        let start = vertex * 3;
        positions[start..start + 3].copy_from_slice(&p[..3]);
        normals[start..start + 3].copy_from_slice(&normalize([n[0], n[1], n[2]]));
    }

    0
}

#[inline]
#[target_feature(enable = "avx")]
fn lanes(value: __m256d) -> [f64; 4] {
    let mut result = [0.0; 4];
    // SAFETY: The destination array has four writable doubles.
    unsafe { _mm256_storeu_pd(result.as_mut_ptr(), value) };
    result
}

#[inline]
fn transform([qx, qy, qz, qw]: [f64; 4], [dx, dy, dz, dw]: [f64; 4]) -> ([f64; 9], [f64; 3]) {
    (
        [
            1.0 - 2.0 * qy * qy - 2.0 * qz * qz,
            2.0 * (qx * qy - qw * qz),
            2.0 * (qx * qz + qw * qy),
            2.0 * (qx * qy + qw * qz),
            1.0 - 2.0 * qx * qx - 2.0 * qz * qz,
            2.0 * (qy * qz - qw * qx),
            2.0 * (qx * qz - qw * qy),
            2.0 * (qy * qz + qw * qx),
            1.0 - 2.0 * qx * qx - 2.0 * qy * qy,
        ],
        [
            2.0 * (-dw * qx + dx * qw - dy * qz + dz * qy),
            2.0 * (-dw * qy + dx * qz + dy * qw - dz * qx),
            2.0 * (-dw * qz - dx * qy + dy * qx + dz * qw),
        ],
    )
}

#[inline]
fn rotate(m: [f64; 9], x: f64, y: f64, z: f64) -> [f64; 3] {
    [
        m[0] * x + m[1] * y + m[2] * z,
        m[3] * x + m[4] * y + m[5] * z,
        m[6] * x + m[7] * y + m[8] * z,
    ]
}

/// # Safety
///
/// The caller pins the base and every target for at least first + count vertices.
/// Records have 10 floats with tangents, 11 without. Outputs cover this band only
/// and do not overlap each other, the inputs, or other workers' output bands.
#[unsafe(no_mangle)]
#[target_feature(enable = "avx")]
pub unsafe extern "C" fn blend_shape_rows(
    base: *const f32,
    first: usize,
    count: usize,
    passes: *const ShapePass,
    pass_count: usize,
    positions: *mut f32,
    normals: *mut f32,
    tangents: *mut f32,
) {
    let passes = unsafe { slice::from_raw_parts(passes, pass_count) };
    let positions = unsafe { slice::from_raw_parts_mut(positions, 3 * count) };
    let normals = unsafe { slice::from_raw_parts_mut(normals, 3 * count) };
    if tangents.is_null() {
        for i in 0..count {
            let v = unsafe { blend_vertex::<6>(base, (first + i) * 11, passes) };
            positions[3 * i..][..3].copy_from_slice(&v[..3]);
            normals[3 * i..][..3].copy_from_slice(&v[3..6]);
        }
    } else {
        let tangents = unsafe { slice::from_raw_parts_mut(tangents, 4 * count) };
        for i in 0..count {
            let v = unsafe { blend_vertex::<10>(base, (first + i) * 10, passes) };
            positions[3 * i..][..3].copy_from_slice(&v[..3]);
            normals[3 * i..][..3].copy_from_slice(&v[3..6]);
            tangents[4 * i..][..4].copy_from_slice(&v[6..]);
        }
    }
}

#[inline(always)]
unsafe fn blend_vertex<const N: usize>(
    base: *const f32,
    offset: usize,
    passes: &[ShapePass],
) -> [f32; N] {
    let original = unsafe { slice::from_raw_parts(base.add(offset), N) };
    let mut result = [0f32; N];
    result.copy_from_slice(original);
    for pass in passes {
        let target = unsafe { slice::from_raw_parts(pass.target.add(offset), N) };
        // Each pass reads the rounded output of the previous pass.
        for i in 0..N {
            let delta = (target[i] as f64 - original[i] as f64) * pass.weight;
            result[i] = (result[i] as f64 + delta) as f32;
        }
    }
    result
}
