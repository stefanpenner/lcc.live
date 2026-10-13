//! A frame is the phone's pixels, then JPEG bytes.
//! The 7680x4320 presentation surface is not the phone.

use std::ffi::c_void;
use std::os::raw::c_char;

pub const MAX_EDGE: usize = 4096;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Screen {
    pub width: usize,
    pub height: usize,
}

/// pick_surface chooses the booted phone. A larger presentation surface loses.
pub fn pick_surface(sizes: &[Screen], expected: &[Screen]) -> Option<usize> {
    for want in expected {
        if let Some(index) = sizes.iter().position(|screen| same_screen(*screen, *want)) {
            return Some(index);
        }
    }
    sizes
        .iter()
        .enumerate()
        .filter(|(_, screen)| screen.width > 0 && screen.height > 0)
        .filter(|(_, screen)| screen.width <= MAX_EDGE && screen.height <= MAX_EDGE)
        .max_by_key(|(_, screen)| screen.width * screen.height)
        .map(|(index, _)| index)
}

fn same_screen(screen: Screen, want: Screen) -> bool {
    (screen.width == want.width && screen.height == want.height)
        || (screen.width == want.height && screen.height == want.width)
}

/// encode_bgra writes one JPEG. The pixels stay with the caller.
pub fn encode_bgra(
    pixels: &[u8],
    width: usize,
    height: usize,
    stride: usize,
) -> Result<Vec<u8>, &'static str> {
    if width == 0 || height == 0 || width > MAX_EDGE || height > MAX_EDGE {
        return Err("frame size is not valid");
    }
    if stride < width.saturating_mul(4) || pixels.len() < stride.saturating_mul(height) {
        return Err("frame bytes are short");
    }
    unsafe { encode_owned(pixels, width, height, stride) }
}

const JPEG_QUALITY: f64 = 0.55;

// The pane paints this phone at about 1300 physical pixels.
// A 2622-tall JPEG measured about 0.5 MB and 10 ms to decode.
const MAX_LONG_EDGE: usize = 1312;

fn fit_factor(width: usize, height: usize) -> usize {
    let long = width.max(height);
    if long <= MAX_LONG_EDGE {
        return 1;
    }
    let factor = long.div_ceil(MAX_LONG_EDGE);
    if width / factor == 0 || height / factor == 0 {
        return 1;
    }
    factor
}

fn shrink(pixels: &[u8], width: usize, height: usize, stride: usize, factor: usize) -> Vec<u8> {
    let dw = width / factor;
    let dh = height / factor;
    let mut out = vec![0u8; dw * dh * 4];
    let area = (factor * factor) as u32;
    for y in 0..dh {
        for x in 0..dw {
            let mut acc = [0u32; 4];
            for by in 0..factor {
                let row = (y * factor + by) * stride + x * factor * 4;
                for bx in 0..factor {
                    let pixel = row + bx * 4;
                    acc[0] += pixels[pixel] as u32;
                    acc[1] += pixels[pixel + 1] as u32;
                    acc[2] += pixels[pixel + 2] as u32;
                    acc[3] += pixels[pixel + 3] as u32;
                }
            }
            let at = (y * dw + x) * 4;
            out[at] = (acc[0] / area) as u8;
            out[at + 1] = (acc[1] / area) as u8;
            out[at + 2] = (acc[2] / area) as u8;
            out[at + 3] = (acc[3] / area) as u8;
        }
    }
    out
}

unsafe fn encode_owned(
    pixels: &[u8],
    width: usize,
    height: usize,
    stride: usize,
) -> Result<Vec<u8>, &'static str> {
    let factor = fit_factor(width, height);
    if factor == 1 {
        return encode_image(pixels, width, height, stride);
    }
    let buf = shrink(pixels, width, height, stride, factor);
    let dw = width / factor;
    let dh = height / factor;
    encode_image(&buf, dw, dh, dw * 4)
}

unsafe fn encode_image(
    pixels: &[u8],
    width: usize,
    height: usize,
    stride: usize,
) -> Result<Vec<u8>, &'static str> {
    let space = Cf(CGColorSpaceCreateDeviceRGB());
    if space.0.is_null() {
        return Err("color space is missing");
    }
    let provider = Cf(CGDataProviderCreateWithData(
        std::ptr::null_mut(),
        pixels.as_ptr().cast(),
        stride * height,
        std::ptr::null(),
    ));
    if provider.0.is_null() {
        return Err("frame provider is missing");
    }
    // BGRA, little-endian, premultiplied. That is the simulator framebuffer.
    let image = Cf(CGImageCreate(
        width,
        height,
        8,
        32,
        stride,
        space.0,
        8194,
        provider.0,
        std::ptr::null(),
        0,
        0,
    ));
    if image.0.is_null() {
        return Err("frame image is missing");
    }
    let data = Cf(CFDataCreateMutable(std::ptr::null(), 0));
    let kind = cf_string(c"public.jpeg");
    let dest = Cf(CGImageDestinationCreateWithData(
        data.0,
        kind.0,
        1,
        std::ptr::null(),
    ));
    if data.0.is_null() || dest.0.is_null() {
        return Err("jpeg destination is missing");
    }
    let key = cf_string(c"kCGImageDestinationLossyCompressionQuality");
    let mut quality = JPEG_QUALITY;
    let number = Cf(CFNumberCreate(
        std::ptr::null(),
        6,
        (&mut quality as *mut f64).cast(),
    ));
    let keys = [key.0];
    let values = [number.0];
    let props = Cf(CFDictionaryCreate(
        std::ptr::null(),
        keys.as_ptr(),
        values.as_ptr(),
        1,
        &kCFTypeDictionaryKeyCallBacks,
        &kCFTypeDictionaryValueCallBacks,
    ));
    CGImageDestinationAddImage(dest.0, image.0, props.0);
    if CGImageDestinationFinalize(dest.0) == 0 {
        return Err("jpeg encode failed");
    }
    let len = CFDataGetLength(data.0);
    if len <= 0 {
        return Err("jpeg encode failed");
    }
    let ptr = CFDataGetBytePtr(data.0);
    if ptr.is_null() {
        return Err("jpeg encode failed");
    }
    let mut out = vec![0u8; len as usize];
    std::ptr::copy_nonoverlapping(ptr, out.as_mut_ptr(), len as usize);
    Ok(out)
}

fn cf_string(text: &std::ffi::CStr) -> Cf {
    Cf(unsafe { CFStringCreateWithCString(std::ptr::null(), text.as_ptr(), 0x0800_0100) })
}

struct Cf(*const c_void);

impl Drop for Cf {
    fn drop(&mut self) {
        if !self.0.is_null() {
            unsafe { CFRelease(self.0) }
        }
    }
}

#[link(name = "CoreFoundation", kind = "framework")]
#[link(name = "CoreGraphics", kind = "framework")]
#[link(name = "ImageIO", kind = "framework")]
unsafe extern "C" {
    static kCFTypeDictionaryKeyCallBacks: u8;
    static kCFTypeDictionaryValueCallBacks: u8;

    fn CFDataCreateMutable(alloc: *const c_void, cap: isize) -> *const c_void;
    fn CFDataGetBytePtr(data: *const c_void) -> *const u8;
    fn CFDataGetLength(data: *const c_void) -> isize;
    fn CFDictionaryCreate(
        alloc: *const c_void,
        keys: *const *const c_void,
        values: *const *const c_void,
        count: isize,
        key_cb: *const u8,
        value_cb: *const u8,
    ) -> *const c_void;
    fn CFNumberCreate(alloc: *const c_void, kind: i32, value: *const c_void) -> *const c_void;
    fn CFRelease(item: *const c_void);
    fn CFStringCreateWithCString(
        alloc: *const c_void,
        text: *const c_char,
        encoding: u32,
    ) -> *const c_void;

    fn CGColorSpaceCreateDeviceRGB() -> *const c_void;
    fn CGDataProviderCreateWithData(
        info: *mut c_void,
        data: *const c_void,
        size: usize,
        release: *const c_void,
    ) -> *const c_void;
    fn CGImageCreate(
        width: usize,
        height: usize,
        bits_per_component: usize,
        bits_per_pixel: usize,
        bytes_per_row: usize,
        space: *const c_void,
        bitmap_info: u32,
        provider: *const c_void,
        decode: *const f64,
        interpolate: u8,
        intent: i32,
    ) -> *const c_void;
    fn CGImageDestinationAddImage(dest: *const c_void, image: *const c_void, props: *const c_void);
    fn CGImageDestinationCreateWithData(
        data: *const c_void,
        kind: *const c_void,
        count: usize,
        options: *const c_void,
    ) -> *const c_void;
    fn CGImageDestinationFinalize(dest: *const c_void) -> i32;
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn pick_surface_prefers_the_phone() {
        let sizes = [
            Screen {
                width: 7680,
                height: 4320,
            },
            Screen {
                width: 1206,
                height: 2622,
            },
        ];
        let expected = [Screen {
            width: 1206,
            height: 2622,
        }];
        assert_eq!(pick_surface(&sizes, &expected), Some(1));
    }

    #[test]
    fn pick_surface_accepts_a_turned_phone() {
        let sizes = [Screen {
            width: 2622,
            height: 1206,
        }];
        let expected = [Screen {
            width: 1206,
            height: 2622,
        }];
        assert_eq!(pick_surface(&sizes, &expected), Some(0));
    }

    #[test]
    fn pick_surface_skips_the_presentation_surface() {
        let sizes = [Screen {
            width: 7680,
            height: 4320,
        }];
        assert_eq!(pick_surface(&sizes, &[]), None);
    }

    #[test]
    fn encode_marks_a_jpeg() {
        let pixels = [
            255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 0, 255,
        ];
        let jpeg = encode_bgra(&pixels, 2, 2, 8).unwrap();
        assert_eq!(&jpeg[..2], &[0xff, 0xd8]);
        assert_eq!(&jpeg[jpeg.len() - 2..], &[0xff, 0xd9]);
    }

    #[test]
    fn encode_rejects_a_short_buffer() {
        let err = encode_bgra(&[0; 8], 2, 2, 8).unwrap_err();
        assert_eq!(err, "frame bytes are short");
    }

    #[test]
    fn encode_rejects_the_presentation_surface() {
        let err = encode_bgra(&[0; 16], 7680, 4320, 7680 * 4).unwrap_err();
        assert_eq!(err, "frame size is not valid");
    }

    #[test]
    fn encode_fits_the_phone_to_the_pane() {
        let width = 4usize;
        let height = 1314usize;
        let stride = width * 4;
        let pixels = vec![128u8; stride * height];
        let jpeg = encode_bgra(&pixels, width, height, stride).unwrap();
        let (got_w, got_h) = jpeg_size(&jpeg);
        assert!(
            got_h <= 1312 && got_w <= 1312 && got_h < height,
            "jpeg is {got_w}x{got_h}"
        );
    }

    fn jpeg_size(jpeg: &[u8]) -> (usize, usize) {
        let mut i = 0;
        while i + 9 < jpeg.len() {
            if jpeg[i] != 0xff {
                i += 1;
                continue;
            }
            let marker = jpeg[i + 1];
            if marker == 0xd8 || marker == 0xd9 || (0xd0..=0xd7).contains(&marker) {
                i += 2;
                continue;
            }
            let len = u16::from_be_bytes([jpeg[i + 2], jpeg[i + 3]]) as usize;
            if marker == 0xc0 || marker == 0xc2 {
                let h = u16::from_be_bytes([jpeg[i + 5], jpeg[i + 6]]) as usize;
                let w = u16::from_be_bytes([jpeg[i + 7], jpeg[i + 8]]) as usize;
                return (w, h);
            }
            if len < 2 {
                break;
            }
            i += 2 + len;
        }
        panic!("jpeg size is missing");
    }
}
