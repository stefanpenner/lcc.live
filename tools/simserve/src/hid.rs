//! Touch path for a booted simulator.
//! The symbols belong to SimulatorKit. Rust calls them. There is no TypeScript.

use std::ffi::{c_char, c_int, c_void, CStr, CString};
use std::process::Command;

use simserve::{Input, Phase};

const RTLD_NOW: c_int = 2;
const RTLD_GLOBAL: c_int = 8;
const TOUCH_TARGET: u32 = 0x32;
const EDGE_BOTTOM: u32 = 3;

#[link(name = "objc")]
unsafe extern "C" {
    fn objc_getClass(name: *const c_char) -> *mut c_void;
    fn sel_registerName(name: *const c_char) -> *mut c_void;
    fn objc_msgSend();
    fn objc_retain(obj: *mut c_void) -> *mut c_void;
    fn objc_autoreleasePoolPush() -> *mut c_void;
    fn objc_autoreleasePoolPop(pool: *mut c_void);
    fn class_getMethodImplementation(cls: *mut c_void, sel: *mut c_void) -> *mut c_void;
    fn object_getClass(obj: *mut c_void) -> *mut c_void;
}

unsafe extern "C" {
    fn dlopen(path: *const c_char, flags: c_int) -> *mut c_void;
    fn dlsym(handle: *mut c_void, symbol: *const c_char) -> *mut c_void;
}

type IdFn = unsafe extern "C" fn(*mut c_void, *mut c_void) -> *mut c_void;
type Id1Fn = unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> *mut c_void;
type Id2Fn =
    unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void, *mut c_void) -> *mut c_void;
type CountFn = unsafe extern "C" fn(*mut c_void, *mut c_void) -> usize;
type AtFn = unsafe extern "C" fn(*mut c_void, *mut c_void, usize) -> *mut c_void;
type Utf8Fn = unsafe extern "C" fn(*mut c_void, *mut c_void) -> *const c_char;
type MouseFn =
    unsafe extern "C" fn(*const Point, *const Point, u32, i32, f64, f64, u32) -> *mut c_void;
type KeyFn = unsafe extern "C" fn(u32, u32) -> *mut c_void;
type SendFn =
    unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void, i8, *mut c_void, *mut c_void);
type InitFn =
    unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void, *mut *mut c_void) -> *mut c_void;

#[repr(C)]
struct Point {
    x: f64,
    y: f64,
}

pub struct Hid {
    client: *mut c_void,
    send: SendFn,
    send_sel: *mut c_void,
    mouse: MouseFn,
    keyboard: Option<KeyFn>,
}

unsafe impl Send for Hid {}

pub(crate) fn open_device(udid: &str) -> Result<*mut c_void, String> {
    unsafe {
        let pool = objc_autoreleasePoolPush();
        let result = (|| {
            load_frameworks()?;
            let device = find_device(udid)?;
            objc_retain(device);
            Ok(device)
        })();
        objc_autoreleasePoolPop(pool);
        result
    }
}

pub fn connect(udid: &str) -> Result<Hid, String> {
    unsafe {
        let pool = objc_autoreleasePoolPush();
        let result = connect_in_pool(udid);
        objc_autoreleasePoolPop(pool);
        result
    }
}

unsafe fn connect_in_pool(udid: &str) -> Result<Hid, String> {
    load_frameworks()?;
    let device = find_device(udid)?;
    let cls = class("_TtC12SimulatorKit24SimDeviceLegacyHIDClient")?;
    let alloc: IdFn = std::mem::transmute(objc_msgSend as *const ());
    let obj = alloc(cls, sel("alloc"));
    if obj.is_null() {
        return Err("HID client alloc returned null".to_string());
    }
    let init_sel = sel("initWithDevice:error:");
    let init_imp = class_getMethodImplementation(cls, init_sel);
    if init_imp.is_null() {
        return Err("HID client init is missing".to_string());
    }
    let init: InitFn = std::mem::transmute(init_imp);
    let client = init(obj, init_sel, device, std::ptr::null_mut());
    if client.is_null() {
        return Err("HID client init returned null".to_string());
    }
    let mouse = sym("IndigoHIDMessageForMouseNSEvent")?;
    let keyboard = sym("IndigoHIDMessageForKeyboardArbitrary").ok();
    let send_sel = sel("sendWithMessage:freeWhenDone:completionQueue:completion:");
    let meta = object_getClass(client);
    let send_imp = class_getMethodImplementation(meta, send_sel);
    if send_imp.is_null() {
        return Err("HID send is missing".to_string());
    }
    Ok(Hid {
        client,
        send: std::mem::transmute(send_imp),
        send_sel,
        mouse: std::mem::transmute(mouse),
        keyboard: keyboard.map(|p| std::mem::transmute(p)),
    })
}

impl Hid {
    pub fn apply(&self, input: &Input) -> Result<(), String> {
        match input {
            Input::Touch { phase, x, y } => self.touch(*phase, *x, *y, 0),
            Input::Button { name } if name == "home" => self.home(),
            Input::Button { .. } => Err("button is not supported".to_string()),
            Input::Text { text } => self.text(text),
        }
    }

    fn touch(&self, phase: Phase, x: f64, y: f64, edge: u32) -> Result<(), String> {
        let event = match phase {
            Phase::Begin | Phase::Move => 1,
            Phase::End => 2,
        };
        let point = Point { x, y };
        let msg = unsafe {
            (self.mouse)(
                &point,
                std::ptr::null(),
                TOUCH_TARGET,
                event,
                1.0,
                1.0,
                edge,
            )
        };
        if msg.is_null() {
            return Err("touch message is empty".to_string());
        }
        unsafe {
            (self.send)(
                self.client,
                self.send_sel,
                msg,
                1,
                std::ptr::null_mut(),
                std::ptr::null_mut(),
            )
        };
        Ok(())
    }

    fn home(&self) -> Result<(), String> {
        self.touch(Phase::Begin, 0.5, 0.98, EDGE_BOTTOM)?;
        for i in 1..=8 {
            let y = 0.98 + (0.40 - 0.98) * (i as f64 / 8.0);
            std::thread::sleep(std::time::Duration::from_millis(16));
            self.touch(Phase::Move, 0.5, y, EDGE_BOTTOM)?;
        }
        std::thread::sleep(std::time::Duration::from_millis(16));
        self.touch(Phase::End, 0.5, 0.40, EDGE_BOTTOM)
    }

    fn text(&self, text: &str) -> Result<(), String> {
        let Some(keys) = self.keyboard else {
            return Err("keyboard is unavailable".to_string());
        };
        for ch in text.chars() {
            let Some((usage, shift)) = usage(ch) else {
                return Err("character is not supported".to_string());
            };
            if shift {
                self.key(keys, 0xe1, 1)?;
            }
            self.key(keys, usage, 1)?;
            self.key(keys, usage, 2)?;
            if shift {
                self.key(keys, 0xe1, 2)?;
            }
        }
        Ok(())
    }

    fn key(&self, keys: KeyFn, usage: u32, direction: u32) -> Result<(), String> {
        let msg = unsafe { keys(usage, direction) };
        if msg.is_null() {
            return Err("key message is empty".to_string());
        }
        unsafe {
            (self.send)(
                self.client,
                self.send_sel,
                msg,
                1,
                std::ptr::null_mut(),
                std::ptr::null_mut(),
            )
        };
        Ok(())
    }
}

fn usage(ch: char) -> Option<(u32, bool)> {
    match ch {
        'a'..='z' => Some((ch as u32 - 'a' as u32 + 0x04, false)),
        'A'..='Z' => Some((ch as u32 - 'A' as u32 + 0x04, true)),
        '1'..='9' => Some((ch as u32 - '1' as u32 + 0x1e, false)),
        '0' => Some((0x27, false)),
        ' ' => Some((0x2c, false)),
        '\n' => Some((0x28, false)),
        _ => None,
    }
}

unsafe fn load_frameworks() -> Result<(), String> {
    let dev = developer_dir()?;
    let paths = [
        "/Library/Developer/PrivateFrameworks/CoreSimulator.framework/CoreSimulator".to_string(),
        format!("{dev}/../SharedFrameworks/SimulatorKit.framework/SimulatorKit"),
        format!("{dev}/Library/PrivateFrameworks/SimulatorKit.framework/SimulatorKit"),
    ];
    for path in paths {
        let c = CString::new(path).map_err(|_| "framework path is not valid")?;
        dlopen(c.as_ptr(), RTLD_NOW | RTLD_GLOBAL);
    }
    Ok(())
}

fn developer_dir() -> Result<String, String> {
    let out = Command::new("xcode-select")
        .arg("-p")
        .output()
        .map_err(|_| "xcode-select is missing")?;
    if !out.status.success() {
        return Err("xcode-select failed".to_string());
    }
    let text = String::from_utf8_lossy(&out.stdout);
    let dir = text.trim();
    if dir.is_empty() {
        return Err("developer directory is empty".to_string());
    }
    Ok(dir.to_string())
}

unsafe fn find_device(udid: &str) -> Result<*mut c_void, String> {
    let dev = ns_string(&developer_dir()?)?;
    let context_cls = class("SimServiceContext")?;
    let shared: Id2Fn = std::mem::transmute(objc_msgSend as *const ());
    let context = shared(
        context_cls,
        sel("sharedServiceContextForDeveloperDir:error:"),
        dev,
        std::ptr::null_mut(),
    );
    if context.is_null() {
        return Err("simulator service is missing".to_string());
    }
    let set: Id1Fn = std::mem::transmute(objc_msgSend as *const ());
    let device_set = set(
        context,
        sel("defaultDeviceSetWithError:"),
        std::ptr::null_mut(),
    );
    if device_set.is_null() {
        return Err("simulator device set is missing".to_string());
    }
    let devices = value(device_set, "devices")?;
    let count: CountFn = std::mem::transmute(objc_msgSend as *const ());
    let mut n = count(devices, sel("count"));
    if n > 512 {
        n = 512;
    }
    let at: AtFn = std::mem::transmute(objc_msgSend as *const ());
    for i in 0..n {
        let device = at(devices, sel("objectAtIndex:"), i);
        if device.is_null() {
            continue;
        }
        let id = value(device, "UDID")?;
        if uuid_string(id) == udid {
            return Ok(device);
        }
    }
    Err(format!("simulator {udid} is missing"))
}

unsafe fn uuid_string(obj: *mut c_void) -> String {
    if obj.is_null() {
        return String::new();
    }
    if responds(obj, "UUIDString") {
        return ns_utf8(msg0(obj, sel("UUIDString")));
    }
    if responds(obj, "uuidString") {
        return ns_utf8(msg0(obj, sel("uuidString")));
    }
    if responds(obj, "UTF8String") {
        let utf8: Utf8Fn = std::mem::transmute(objc_msgSend as *const ());
        let ptr = utf8(obj, sel("UTF8String"));
        if ptr.is_null() {
            return String::new();
        }
        return CStr::from_ptr(ptr).to_string_lossy().into_owned();
    }
    String::new()
}

pub(crate) unsafe fn responds(obj: *mut c_void, name: &str) -> bool {
    type Yes = unsafe extern "C" fn(*mut c_void, *mut c_void, *mut c_void) -> i8;
    let f: Yes = std::mem::transmute(objc_msgSend as *const ());
    f(obj, sel("respondsToSelector:"), sel(name)) != 0
}

pub(crate) unsafe fn value(obj: *mut c_void, key: &str) -> Result<*mut c_void, String> {
    let key = ns_string(key)?;
    Ok(msg1(obj, sel("valueForKey:"), key))
}

pub(crate) unsafe fn class(name: &str) -> Result<*mut c_void, String> {
    let c = CString::new(name).map_err(|_| "class name is not valid")?;
    let cls = objc_getClass(c.as_ptr());
    if cls.is_null() {
        Err(format!("{name} is missing"))
    } else {
        Ok(cls)
    }
}

unsafe fn sym(name: &str) -> Result<*mut c_void, String> {
    let c = CString::new(name).map_err(|_| "symbol name is not valid")?;
    let ptr = dlsym(-2isize as usize as *mut c_void, c.as_ptr());
    if ptr.is_null() {
        Err(format!("{name} is missing"))
    } else {
        Ok(ptr)
    }
}

unsafe fn ns_string(text: &str) -> Result<*mut c_void, String> {
    let c = CString::new(text).map_err(|_| "string is not valid")?;
    let cls = class("NSString")?;
    let make: Id1Fn = std::mem::transmute(objc_msgSend as *const ());
    let s = make(cls, sel("stringWithUTF8String:"), c.as_ptr() as *mut c_void);
    if s.is_null() {
        Err("string alloc returned null".to_string())
    } else {
        Ok(s)
    }
}

pub(crate) unsafe fn ns_utf8(obj: *mut c_void) -> String {
    if obj.is_null() {
        return String::new();
    }
    let utf8: Utf8Fn = std::mem::transmute(objc_msgSend as *const ());
    let ptr = utf8(obj, sel("UTF8String"));
    if ptr.is_null() {
        return String::new();
    }
    CStr::from_ptr(ptr).to_string_lossy().into_owned()
}

pub(crate) unsafe fn msg0(obj: *mut c_void, sel: *mut c_void) -> *mut c_void {
    let f: IdFn = std::mem::transmute(objc_msgSend as *const ());
    f(obj, sel)
}

pub(crate) unsafe fn msg1(obj: *mut c_void, sel: *mut c_void, a: *mut c_void) -> *mut c_void {
    let f: Id1Fn = std::mem::transmute(objc_msgSend as *const ());
    f(obj, sel, a)
}

pub(crate) unsafe fn sel(name: &str) -> *mut c_void {
    let c = CString::new(name).unwrap_or_else(|_| CString::new("missing").unwrap());
    sel_registerName(c.as_ptr())
}
