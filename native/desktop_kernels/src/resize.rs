use std::slice;

#[repr(C)]
pub struct Span {
    start: usize,
    offset: usize,
    count: usize,
}

/// # Safety
///
/// The caller pins a complete block-aligned BC7 image, a disjoint RGBA output
/// band, and the two filter tables. Span offsets refer to the full weight arrays.
#[unsafe(no_mangle)]
#[target_feature(enable = "avx2")]
pub unsafe extern "C" fn resize_bc7_rows(
    src: *const u8,
    width: usize,
    height: usize,
    dst: *mut f32,
    target: usize,
    count: usize,
    rows: *const Span,
    vertical: *const f32,
    columns: *const Span,
    horizontal: *const f32,
) {
    let (input, output, rows, columns) = unsafe {
        (
            slice::from_raw_parts(src, width * height),
            slice::from_raw_parts_mut(dst, target * count * 4),
            slice::from_raw_parts(rows, count),
            slice::from_raw_parts(columns, target),
        )
    };
    let last_row = &rows[count - 1];
    let last_column = &columns[target - 1];
    let vertical = unsafe { slice::from_raw_parts(vertical, last_row.offset + last_row.count) };
    let horizontal =
        unsafe { slice::from_raw_parts(horizontal, last_column.offset + last_column.count) };

    // The triangle filter advances monotonically. Keep only the block rows
    // touched by one footprint, including a possible three-row leading offset.
    let blocks = (rows.iter().map(|r| r.count).max().unwrap() + 3).div_ceil(4);
    let stride = 4 * width;
    let mut cache = vec![0f32; blocks * 4 * stride];
    let mut next = rows[0].start / 4;
    let mut row = vec![0f32; stride];
    for (span, line) in rows.iter().zip(output.chunks_exact_mut(target * 4)) {
        while next * 4 < span.start + span.count {
            let block_row = &mut cache[(next % blocks) * 4 * stride..][..4 * stride];
            let bytes = &input[next * stride..][..stride];
            let mut rgba = [0; 64];
            for (x, block) in bytes.chunks_exact(16).enumerate() {
                bcdec_rs::bc7(block, &mut rgba, 16);
                for (dest, src) in block_row
                    .chunks_exact_mut(stride)
                    .zip(rgba.chunks_exact(16))
                {
                    for (v, &u) in dest[x * 16..][..16].iter_mut().zip(src) {
                        *v = u as f32 / 255.0;
                    }
                }
            }
            next += 1;
        }
        row.fill(0.0);
        for (i, &weight) in vertical[span.offset..][..span.count].iter().enumerate() {
            let start = (span.start + i) % (blocks * 4) * stride;
            for (v, &sample) in row.iter_mut().zip(&cache[start..start + stride]) {
                *v += sample * weight;
            }
        }
        for (pixel, col) in line.chunks_exact_mut(4).zip(columns) {
            let mut sum = [0f32; 4];
            let samples = row[4 * col.start..].chunks_exact(4);
            for (sample, &weight) in samples.zip(&horizontal[col.offset..][..col.count]) {
                for c in 0..4 {
                    sum[c] += sample[c] * weight;
                }
            }
            pixel.copy_from_slice(&sum);
        }
    }
}
