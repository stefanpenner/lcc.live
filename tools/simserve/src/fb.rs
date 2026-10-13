//! The phone framebuffer is an IOSurface. A new frame copies the pixels, then a second thread writes JPEG.
//! A simctl screenshot measured 151 ms. Reading the surface on every refresh flooded the terminal.

use std::ffi::{c_char, c_void};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicU64, Ordering};
use std::sync::{Condvar, Mutex, OnceLock};
use std::thread;
use std::time::{Duration, Instant};

use simserve::frame::{self, Screen};

use crate::hid;

const BGRA: u32 = 0x4247_5241;
const LOCK_READ: u32 = 1;

struct Raw {
    pixels: Vec<u8>,
    width: usize,
    height: usize,
    stride: usize,
}

struct Hub {
    raw: Raw,
    seq: u64,
}

struct State {
    descs: Vec<*mut c_void>,
    expected: Vec<Screen>,
    queue: *mut c_void,
    picked: AtomicU32,
    ready: AtomicBool,
    seed: AtomicU32,
    armed: AtomicBool,
    defer: AtomicBool,
    last_ms: AtomicU64,
    logged_err: AtomicBool,
    logged_size: AtomicBool,
    hub: Mutex<Hub>,
    cv: Condvar,
    publish: &'static (dyn Fn(Vec<u8>) + Send),
}

unsafe impl Send for State {}
unsafe impl Sync for State {}

pub fn watch(udid: &str, publish: impl Fn(Vec<u8>) + Send + 'static) {
    let publish: &'static (dyn Fn(Vec<u8>) + Send) = Box::leak(Box::new(publish));
    let mut told = false;
    loop {
        match attach(udid, publish) {
            Ok(()) => return,
            Err(err) => {
                if !told {
                    eprintln!("simserve: {err}");
                    told = true;
                }
                thread::sleep(Duration::from_secs(1));
            }
        }
    }
}

fn attach(udid: &str, publish: &'static (dyn Fn(Vec<u8>) + Send)) -> Result<(), String> {
    unsafe {
        let pool = objc_autoreleasePoolPush();
        let result = attach_in_pool(udid, publish);
        objc_autoreleasePoolPop(pool);
        result
    }
}

unsafe fn attach_in_pool(
    udid: &str,
    publish: &'static (dyn Fn(Vec<u8>) + Send),
) -> Result<(), String> {
    let device = hid::open_device(udid)?;
    let io = hid::msg0(device, hid::sel("io"));
    if io.is_null() {
        return Err("simulator io is missing".to_string());
    }
    let _ = hid::msg0(io, hid::sel("updateIOPorts"));
    let descs = descriptors(io)?;
    let expected = screen_size(device);
    let queue = dispatch_queue_create(c"simserve.frame".as_ptr(), std::ptr::null());
    if queue.is_null() {
        return Err("frame queue is missing".to_string());
    }
    let state = Box::leak(Box::new(State {
        descs,
        expected,
        queue,
        picked: AtomicU32::new(0),
        ready: AtomicBool::new(false),
        seed: AtomicU32::new(0),
        armed: AtomicBool::new(false),
        defer: AtomicBool::new(false),
        last_ms: AtomicU64::new(0),
        logged_err: AtomicBool::new(false),
        logged_size: AtomicBool::new(false),
        hub: Mutex::new(Hub {
            raw: Raw {
                pixels: Vec::new(),
                width: 0,
                height: 0,
                stride: 0,
            },
            seq: 0,
        }),
        cv: Condvar::new(),
        publish,
    }));
    let frame = heap_block(on_frame, state);
    let idle = heap_block(on_idle, state);
    let register: RegFn = std::mem::transmute(objc_msgSend as *const ());
    let reg = hid::sel(
        "registerScreenCallbacksWithUUID:callbackQueue:frameCallback:surfacesChangedCallback:propertiesChangedCallback:",
    );
    for desc in &state.descs {
        if !hid::responds(
            *desc,
            "registerScreenCallbacksWithUUID:callbackQueue:frameCallback:surfacesChangedCallback:propertiesChangedCallback:",
        ) {
            return Err("framebuffer callback is missing".to_string());
        }
        let uuid = hid::msg0(hid::class("NSUUID")?, hid::sel("UUID"));
        if uuid.is_null() {
            return Err("callback id is missing".to_string());
        }
        register(*desc, reg, uuid, queue, frame, frame, idle);
    }
    state.ready.store(true, Ordering::Release);
    dispatch_async(queue, frame);
    thread::spawn(move || encode_loop(state));
    loop {
        thread::park();
    }
}

fn encode_loop(state: &'static State) {
    let mut local = Raw {
        pixels: Vec::new(),
        width: 0,
        height: 0,
        stride: 0,
    };
    let mut seen = 0u64;
    loop {
        {
            let mut hub = lock(&state.hub);
            while hub.seq == seen {
                hub = state.cv.wait(hub).unwrap_or_else(|err| err.into_inner());
            }
            seen = hub.seq;
            std::mem::swap(&mut hub.raw, &mut local);
        }
        if local.pixels.is_empty() {
            continue;
        }
        match frame::encode_bgra(&local.pixels, local.width, local.height, local.stride) {
            Ok(jpeg) => (state.publish)(jpeg),
            Err(err) => {
                if !state.logged_err.swap(true, Ordering::Relaxed) {
                    eprintln!("simserve: {err}");
                }
            }
        }
    }
}

fn mono_ms() -> u64 {
    static START: OnceLock<Instant> = OnceLock::new();
    START.get_or_init(Instant::now).elapsed().as_millis() as u64
}

fn schedule_copy(state: &State, wait_ms: u64) {
    if state.defer.swap(true, Ordering::Relaxed) {
        return;
    }
    let wait_ns = (wait_ms as i64).saturating_mul(1_000_000);
    unsafe {
        let when = dispatch_time(DISPATCH_TIME_NOW, wait_ns);
        dispatch_after_f(
            when,
            state.queue,
            (state as *const State) as *mut c_void,
            deferred_copy,
        );
    }
}

unsafe extern "C" fn deferred_copy(ctx: *mut c_void) {
    let state = &*(ctx as *const State);
    state.defer.store(false, Ordering::Relaxed);
    on_frame_state(state);
}

unsafe fn on_frame_state(state: &State) {
    if !state.ready.load(Ordering::Acquire) {
        return;
    }
    let since = mono_ms().saturating_sub(state.last_ms.load(Ordering::Relaxed));
    if state.armed.load(Ordering::Relaxed) && !simserve::copy_due(since) {
        schedule_copy(state, simserve::FRAME_GAP_MS - since);
        return;
    }
    let Some(desc) = cached_desc(state) else {
        return;
    };
    let surface = hid::msg0(desc, hid::sel("framebufferSurface"));
    if surface.is_null() {
        return;
    }
    let format = IOSurfaceGetPixelFormat(surface);
    if format != BGRA {
        if !state.logged_err.swap(true, Ordering::Relaxed) {
            eprintln!("simserve: framebuffer format {format:#x} is not BGRA");
        }
        return;
    }
    let seed = IOSurfaceGetSeed(surface);
    if state.armed.load(Ordering::Relaxed) && seed == state.seed.load(Ordering::Relaxed) {
        state.last_ms.store(mono_ms(), Ordering::Relaxed);
        return;
    }
    let width = IOSurfaceGetWidth(surface);
    let height = IOSurfaceGetHeight(surface);
    let stride = IOSurfaceGetBytesPerRow(surface);
    if width == 0
        || height == 0
        || stride < width * 4
        || width > frame::MAX_EDGE
        || height > frame::MAX_EDGE
    {
        return;
    }
    let bytes = stride * height;
    if bytes > IOSurfaceGetAllocSize(surface) {
        return;
    }
    if IOSurfaceLock(surface, LOCK_READ, std::ptr::null_mut()) != 0 {
        return;
    }
    let base = IOSurfaceGetBaseAddress(surface);
    if base.is_null() {
        let _ = IOSurfaceUnlock(surface, LOCK_READ, std::ptr::null_mut());
        return;
    }
    {
        let mut hub = lock(&state.hub);
        hub.raw.pixels.resize(bytes, 0);
        std::ptr::copy_nonoverlapping(base.cast(), hub.raw.pixels.as_mut_ptr(), bytes);
        hub.raw.width = width;
        hub.raw.height = height;
        hub.raw.stride = stride;
        hub.seq = hub.seq.wrapping_add(1);
        state.cv.notify_one();
    }
    let _ = IOSurfaceUnlock(surface, LOCK_READ, std::ptr::null_mut());
    state.seed.store(seed, Ordering::Relaxed);
    state.armed.store(true, Ordering::Relaxed);
    state.last_ms.store(mono_ms(), Ordering::Relaxed);
    if !state.logged_size.swap(true, Ordering::Relaxed) {
        eprintln!("simserve: framebuffer {width}x{height}");
    }
}

unsafe extern "C" fn on_frame(block: *mut Block) {
    on_frame_state(&*(*block).state);
}

unsafe extern "C" fn on_idle(_block: *mut Block) {}

unsafe fn cached_desc(state: &State) -> Option<*mut c_void> {
    let slot = state.picked.load(Ordering::Relaxed);
    if slot > 0 {
        let index = (slot - 1) as usize;
        if index < state.descs.len() {
            return Some(state.descs[index]);
        }
    }
    let desc = best_desc(state)?;
    if let Some(index) = state.descs.iter().position(|item| *item == desc) {
        state.picked.store((index + 1) as u32, Ordering::Relaxed);
    }
    Some(desc)
}

unsafe fn best_desc(state: &State) -> Option<*mut c_void> {
    let mut sizes = Vec::with_capacity(state.descs.len());
    for desc in &state.descs {
        let surface = hid::msg0(*desc, hid::sel("framebufferSurface"));
        if surface.is_null() {
            sizes.push(Screen {
                width: 0,
                height: 0,
            });
            continue;
        }
        sizes.push(Screen {
            width: IOSurfaceGetWidth(surface),
            height: IOSurfaceGetHeight(surface),
        });
    }
    let index = frame::pick_surface(&sizes, &state.expected)?;
    Some(state.descs[index])
}

unsafe fn descriptors(io: *mut c_void) -> Result<Vec<*mut c_void>, String> {
    let ports = hid::value(io, "deviceIOPorts")?;
    if ports.is_null() {
        return Err("framebuffer ports are missing".to_string());
    }
    let count: CountFn = std::mem::transmute(objc_msgSend as *const ());
    let at: AtFn = std::mem::transmute(objc_msgSend as *const ());
    let mut n = count(ports, hid::sel("count"));
    if n > 64 {
        n = 64;
    }
    let mut out = Vec::new();
    for i in 0..n {
        let port = at(ports, hid::sel("objectAtIndex:"), i);
        if port.is_null() {
            continue;
        }
        let pid = hid::msg0(port, hid::sel("portIdentifier"));
        if text(pid) != "com.apple.framebuffer.display" {
            continue;
        }
        let desc = hid::msg0(port, hid::sel("descriptor"));
        if desc.is_null() || !hid::responds(desc, "framebufferSurface") {
            continue;
        }
        objc_retain(desc);
        out.push(desc);
    }
    if out.is_empty() {
        Err("framebuffer is missing".to_string())
    } else {
        Ok(out)
    }
}

unsafe fn screen_size(device: *mut c_void) -> Vec<Screen> {
    let kind = hid::msg0(device, hid::sel("deviceType"));
    if kind.is_null() || !hid::responds(kind, "mainScreenSize") {
        return Vec::new();
    }
    let meta = object_getClass(kind);
    let imp = class_getMethodImplementation(meta, hid::sel("mainScreenSize"));
    if imp.is_null() {
        return Vec::new();
    }
    let get: SizeFn = std::mem::transmute(imp);
    let size = get(kind, hid::sel("mainScreenSize"));
    let width = size.width.round() as usize;
    let height = size.height.round() as usize;
    if width == 0 || height == 0 {
        Vec::new()
    } else {
        vec![Screen { width, height }]
    }
}

unsafe fn text(obj: *mut c_void) -> String {
    if obj.is_null() {
        return String::new();
    }
    if hid::responds(obj, "UTF8String") {
        return hid::ns_utf8(obj);
    }
    let desc = hid::msg0(obj, hid::sel("description"));
    hid::ns_utf8(desc)
}

fn lock(mutex: &Mutex<Hub>) -> std::sync::MutexGuard<'_, Hub> {
    mutex.lock().unwrap_or_else(|err| err.into_inner())
}

#[repr(C)]
struct Block {
    isa: *mut c_void,
    flags: i32,
    reserved: i32,
    invoke: unsafe extern "C" fn(*mut Block),
    descriptor: *const BlockDesc,
    state: *mut State,
}

#[repr(C)]
struct BlockDesc {
    reserved: usize,
    size: usize,
    signature: *const c_char,
}

unsafe impl Sync for BlockDesc {}

unsafe fn heap_block(invoke: unsafe extern "C" fn(*mut Block), state: *mut State) -> *mut c_void {
    let block = Block {
        isa: &_NSConcreteStackBlock as *const u8 as *mut c_void,
        flags: BLOCK_HAS_SIGNATURE,
        reserved: 0,
        invoke,
        descriptor: &BLOCK_DESC,
        state,
    };
    _Block_copy((&block as *const Block).cast())
}

const BLOCK_HAS_SIGNATURE: i32 = 1 << 30;

static BLOCK_DESC: BlockDesc = BlockDesc {
    reserved: 0,
    size: std::mem::size_of::<Block>(),
    signature: c"v8@?0".as_ptr(),
};

#[repr(C)]
struct Size {
    width: f64,
    height: f64,
}

type CountFn = unsafe extern "C" fn(*mut c_void, *mut c_void) -> usize;
type AtFn = unsafe extern "C" fn(*mut c_void, *mut c_void, usize) -> *mut c_void;
type RegFn = unsafe extern "C" fn(
    *mut c_void,
    *mut c_void,
    *mut c_void,
    *mut c_void,
    *mut c_void,
    *mut c_void,
    *mut c_void,
);
type SizeFn = unsafe extern "C" fn(*mut c_void, *mut c_void) -> Size;

unsafe extern "C" {
    fn objc_msgSend();
    fn objc_retain(obj: *mut c_void) -> *mut c_void;
    fn objc_autoreleasePoolPush() -> *mut c_void;
    fn objc_autoreleasePoolPop(pool: *mut c_void);
    fn object_getClass(obj: *mut c_void) -> *mut c_void;
    fn class_getMethodImplementation(cls: *mut c_void, sel: *mut c_void) -> *mut c_void;
}

unsafe extern "C" {
    static _NSConcreteStackBlock: u8;
    fn _Block_copy(block: *const c_void) -> *mut c_void;
    fn dispatch_queue_create(label: *const c_char, attr: *const c_void) -> *mut c_void;
    fn dispatch_async(queue: *mut c_void, block: *mut c_void);
    fn dispatch_time(when: u64, delta: i64) -> u64;
    fn dispatch_after_f(
        when: u64,
        queue: *mut c_void,
        context: *mut c_void,
        work: unsafe extern "C" fn(*mut c_void),
    );
}

const DISPATCH_TIME_NOW: u64 = 0;

#[link(name = "IOSurface", kind = "framework")]
unsafe extern "C" {
    fn IOSurfaceGetPixelFormat(surface: *mut c_void) -> u32;
    fn IOSurfaceGetSeed(surface: *mut c_void) -> u32;
    fn IOSurfaceGetWidth(surface: *mut c_void) -> usize;
    fn IOSurfaceGetHeight(surface: *mut c_void) -> usize;
    fn IOSurfaceGetBytesPerRow(surface: *mut c_void) -> usize;
    fn IOSurfaceGetAllocSize(surface: *mut c_void) -> usize;
    fn IOSurfaceGetBaseAddress(surface: *mut c_void) -> *mut c_void;
    fn IOSurfaceLock(surface: *mut c_void, options: u32, seed: *mut u32) -> i32;
    fn IOSurfaceUnlock(surface: *mut c_void, options: u32, seed: *mut u32) -> i32;
}
