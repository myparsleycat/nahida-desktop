use core::arch::x86_64::{_mm_cvttsd_si64, _mm_set_sd};
use std::slice;

// Go supplies separate scratch arrays sized for this mesh. Only the slot indices
// need clearing between meshes, as they control access to all other scratch data.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn average_record_normals(
    src: *const [f32; 6],
    count: usize,
    keys: *mut [i64; 3],
    slots: *mut i32,
    capacity: usize,
    groups: *mut i32,
    sums: *mut [f64; 3],
    dst: *mut [f32; 3],
) -> u32 {
    if is_x86_feature_detected!("sse4.1") {
        unsafe {
            average(
                slice::from_raw_parts(src, count),
                slice::from_raw_parts_mut(keys, capacity),
                slice::from_raw_parts_mut(slots, capacity),
                slice::from_raw_parts_mut(groups, count),
                slice::from_raw_parts_mut(sums, count),
                slice::from_raw_parts_mut(dst, count),
            );
        }
        return 1;
    }
    0
}

#[target_feature(enable = "sse4.1")]
fn average(
    vertices: &[[f32; 6]],
    keys: &mut [[i64; 3]],
    slots: &mut [i32],
    groups: &mut [i32],
    sums: &mut [[f64; 3]],
    output: &mut [[f32; 3]],
) {
    let mask = slots.len() - 1;
    slots.fill(-1);
    let mut count = 0;
    for (v, p) in vertices.iter().enumerate() {
        // Match Go's amd64 float-to-int conversion for non-finite and out-of-range positions.
        let key = [0, 1, 2].map(|axis| {
            let x = (p[axis] as f64 * 1e5).round();
            _mm_cvttsd_si64(_mm_set_sd(x))
        });
        let hash = (key[0] as u64).wrapping_mul(0x9e3779b97f4a7c15)
            ^ (key[1] as u64).wrapping_mul(0xc2b2ae3d27d4eb4f)
            ^ (key[2] as u64).wrapping_mul(0x165667b19e3779f9);
        let mut slot = (hash ^ (hash >> 29)) as usize & mask;
        while slots[slot] >= 0 && keys[slot] != key {
            slot = (slot + 1) & mask;
        }
        if slots[slot] < 0 {
            keys[slot] = key;
            slots[slot] = count as i32;
            sums[count] = [0.; 3];
            count += 1;
        }
        groups[v] = slots[slot];
        let sum = &mut sums[slots[slot] as usize];
        for i in 0..3 {
            sum[i] += p[3 + i] as f64;
        }
    }
    for s in &mut sums[..count] {
        let length = (s[0] * s[0] + s[1] * s[1] + s[2] * s[2]).sqrt();
        if length > 0. {
            let scale = 1. / length;
            for x in s {
                *x *= scale;
            }
        }
    }
    for (v, group) in groups.iter().enumerate() {
        output[v] = sums[*group as usize].map(|x| x as f32);
    }
}
