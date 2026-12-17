use flate2::bufread::GzDecoder;
use std::{io::Read, slice};

// The caller owns disjoint pinned buffers for the duration of each call.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn gunzip_glb(src: *const u8, len: usize, dst: *mut u8, size: usize) -> u32 {
    let input = unsafe { slice::from_raw_parts(src, len) };
    let output = unsafe { slice::from_raw_parts_mut(dst, size) };
    let mut decoder = GzDecoder::new(input);
    // Reading through EOF validates the checksum. Go handles multiple members.
    (decoder.read_exact(output).is_ok()
        && matches!(decoder.read(&mut [0]), Ok(0))
        && decoder.into_inner().is_empty()) as u32
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn decode_bc7_row(
    src: *const u8,
    width: usize,
    dst: *mut u8,
    target: usize,
    y: usize,
) {
    let row = unsafe { slice::from_raw_parts(src, width.div_ceil(4) * 16) };
    let output = unsafe { slice::from_raw_parts_mut(dst, target * 4) };
    let mut block = [0; 64];
    let mut last = usize::MAX;
    for (x, pixel) in output.chunks_exact_mut(4).enumerate() {
        let sx = x * width / target;
        let offset = sx / 4 * 16;
        if offset != last {
            bcdec_rs::bc7(&row[offset..offset + 16], &mut block, 16);
            last = offset;
        }
        let k = (y * 4 + sx % 4) * 4;
        pixel.copy_from_slice(&block[k..k + 4]);
    }
}
