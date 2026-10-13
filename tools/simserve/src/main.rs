//! simserve shows one booted iPhone at http://127.0.0.1.
//! The page is ui/app.mjs. This binary is Rust.

mod fb;
mod hid;

use std::fs::{self, File};
use std::io::{self, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Condvar, Mutex, MutexGuard};
use std::thread;
use std::time::{Duration, Instant};

use simserve::{respond, status_line, Input, Outcome, Phase};

const HELP: &str = "\
usage: simserve [--udid UDID] [--listen 127.0.0.1:0] [--fixture FILE]
       simserve tap X Y
       simserve button home
       simserve type TEXT
";

struct Frames {
    jpeg: Vec<u8>,
    gen: u64,
}

struct App {
    frames: Mutex<Frames>,
    cv: Condvar,
    hid: Mutex<Option<hid::Hid>>,
    log: Mutex<Option<File>>,
    fixture: bool,
}

struct Opt {
    udid: String,
    listen: String,
    fixture: Option<PathBuf>,
    touch_log: Option<PathBuf>,
    url_file: PathBuf,
}

fn main() {
    let code = match run() {
        Ok(()) => 0,
        Err(err) => {
            eprintln!("simserve: {err}");
            1
        }
    };
    std::process::exit(code);
}

fn run() -> Result<(), String> {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match args.first().map(String::as_str) {
        Some("tap") => client_tap(&args[1..]),
        Some("button") => client_button(&args[1..]),
        Some("type") => client_type(&args[1..]),
        Some("-h") | Some("--help") => {
            print!("{HELP}");
            Ok(())
        }
        _ => serve(&args),
    }
}

fn serve(args: &[String]) -> Result<(), String> {
    let opt = parse(args)?;
    let listener = TcpListener::bind(&opt.listen).map_err(|err| format!("bind: {err}"))?;
    let addr = listener
        .local_addr()
        .map_err(|err| format!("bind: {err}"))?;
    let app = Arc::new(App {
        frames: Mutex::new(Frames {
            jpeg: Vec::new(),
            gen: 0,
        }),
        cv: Condvar::new(),
        hid: Mutex::new(None),
        log: Mutex::new(None),
        fixture: opt.fixture.is_some(),
    });

    if let Some(path) = &opt.fixture {
        let jpeg = fs::read(path).map_err(|err| format!("fixture: {err}"))?;
        publish(&app, jpeg);
    } else {
        let udid = opt.udid.clone();
        let capture_app = Arc::clone(&app);
        thread::spawn(move || capture_loop(udid, capture_app));
        match hid::connect(&opt.udid) {
            Ok(client) => *lock(&app.hid) = Some(client),
            Err(err) => eprintln!("simserve: {err}"),
        }
    }
    if let Some(path) = &opt.touch_log {
        let file = File::create(path).map_err(|err| format!("touch log: {err}"))?;
        *lock(&app.log) = Some(file);
    }

    announce(&addr, &opt.url_file)?;
    for conn in listener.incoming() {
        let Ok(stream) = conn else { continue };
        let app = Arc::clone(&app);
        thread::spawn(move || handle(stream, app));
    }
    Ok(())
}

fn parse(args: &[String]) -> Result<Opt, String> {
    let mut opt = Opt {
        udid: String::new(),
        listen: "127.0.0.1:0".to_string(),
        fixture: None,
        touch_log: None,
        url_file: std::env::temp_dir().join("simserve.url"),
    };
    let mut i = 0;
    while i < args.len() {
        let key = &args[i];
        let val = args
            .get(i + 1)
            .ok_or_else(|| format!("{key} needs a value"))?;
        match key.as_str() {
            "--udid" => opt.udid = val.clone(),
            "--listen" => opt.listen = val.clone(),
            "--fixture" => opt.fixture = Some(PathBuf::from(val)),
            "--touch-log" => opt.touch_log = Some(PathBuf::from(val)),
            "--url-file" => opt.url_file = PathBuf::from(val),
            other => return Err(format!("{other} is not a flag")),
        }
        i += 2;
    }
    if opt.fixture.is_none() && opt.udid.is_empty() {
        return Err("udid is missing".to_string());
    }
    if !opt.listen.starts_with("127.0.0.1:") {
        return Err("listen address must be 127.0.0.1".to_string());
    }
    Ok(opt)
}

fn announce(addr: &std::net::SocketAddr, url_file: &Path) -> Result<(), String> {
    let url = format!("http://{addr}");
    let tmp = url_file.with_extension("url.tmp");
    fs::write(&tmp, format!("{url}\n")).map_err(|err| err.to_string())?;
    fs::rename(&tmp, url_file).map_err(|err| err.to_string())?;
    let mut out = io::stdout().lock();
    writeln!(out, "{url}").map_err(|err| err.to_string())?;
    out.flush().map_err(|err| err.to_string())?;
    Ok(())
}

fn capture_loop(udid: String, app: Arc<App>) {
    fb::watch(&udid, move |jpeg| publish(&app, jpeg));
}

fn publish(app: &App, jpeg: Vec<u8>) {
    let mut frames = lock(&app.frames);
    frames.jpeg = jpeg;
    frames.gen = frames.gen.wrapping_add(1);
    app.cv.notify_all();
}

fn handle(mut stream: TcpStream, app: Arc<App>) {
    let _ = stream.set_nodelay(true);
    let _ = stream.set_read_timeout(Some(Duration::from_secs(5)));
    let req = match read_req(&mut stream) {
        Ok(req) => req,
        Err(()) => {
            let _ = stream.write_all(&status_line(
                400,
                "text/plain; charset=utf-8",
                b"request is not valid\n",
            ));
            return;
        }
    };
    let outcome = match respond(&req.method, &req.path, &req.body) {
        Ok(outcome) => outcome,
        Err(err) => {
            let _ = stream.write_all(&status_line(
                400,
                "text/plain; charset=utf-8",
                err.as_bytes(),
            ));
            return;
        }
    };
    match outcome {
        Outcome::Frame { after } => {
            let (gen, jpeg) = next_jpeg(&app, after);
            let _ = stream.write_all(&frame_response(gen, &jpeg));
        }
        Outcome::Apply(input) => match apply(&app, input) {
            Ok(()) => {
                let _ = stream.write_all(&status_line(204, "text/plain", b""));
            }
            Err(err) => {
                let _ = stream.write_all(&status_line(
                    503,
                    "text/plain; charset=utf-8",
                    err.as_bytes(),
                ));
            }
        },
        Outcome::Bytes {
            status,
            content_type,
            body,
        } => {
            let _ = stream.write_all(&status_line(status, content_type, &body));
        }
    }
}

fn apply(app: &App, input: Input) -> Result<(), String> {
    if let Some(file) = lock(&app.log).as_mut() {
        writeln!(file, "{}", log_line(&input)).map_err(|err| err.to_string())?;
        file.flush().map_err(|err| err.to_string())?;
    }
    if let Some(client) = lock(&app.hid).as_ref() {
        return client.apply(&input);
    }
    if app.fixture {
        return Ok(());
    }
    Err("touch is unavailable".to_string())
}

fn log_line(input: &Input) -> String {
    match input {
        Input::Touch { phase, x, y } => {
            let name = match phase {
                Phase::Begin => "begin",
                Phase::Move => "move",
                Phase::End => "end",
            };
            format!("{name} {x} {y}")
        }
        Input::Button { name } => format!("button {name}"),
        Input::Text { text } => format!("text {text}"),
    }
}

fn next_jpeg(app: &App, after: u64) -> (u64, Vec<u8>) {
    let wait_for = if after == 0 {
        Duration::from_secs(2)
    } else {
        Duration::from_millis(400)
    };
    let deadline = Instant::now() + wait_for;
    let mut frames = lock(&app.frames);
    loop {
        if !frames.jpeg.is_empty() && frames.gen != after {
            return (frames.gen, frames.jpeg.clone());
        }
        let now = Instant::now();
        if now >= deadline {
            return (frames.gen, Vec::new());
        }
        let (guard, _) = app
            .cv
            .wait_timeout(frames, deadline - now)
            .unwrap_or_else(|err| err.into_inner());
        frames = guard;
    }
}

fn frame_response(gen: u64, jpeg: &[u8]) -> Vec<u8> {
    if jpeg.is_empty() {
        return status_line(204, "text/plain", b"");
    }
    let mut out = format!(
        "HTTP/1.1 200 OK\r\nContent-Type: image/jpeg\r\nContent-Length: {}\r\nX-Gen: {gen}\r\nConnection: close\r\nCache-Control: no-store\r\n\r\n",
        jpeg.len()
    )
    .into_bytes();
    out.extend_from_slice(jpeg);
    out
}

struct Req {
    method: String,
    path: String,
    body: Vec<u8>,
}

fn read_req(stream: &mut TcpStream) -> Result<Req, ()> {
    let mut buf = Vec::new();
    let mut tmp = [0u8; 2048];
    let header_at = loop {
        if buf.len() > 16 * 1024 {
            return Err(());
        }
        let n = stream.read(&mut tmp).map_err(|_| ())?;
        if n == 0 {
            return Err(());
        }
        buf.extend_from_slice(&tmp[..n]);
        if let Some(at) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
            break at;
        }
    };
    let head = std::str::from_utf8(&buf[..header_at]).map_err(|_| ())?;
    let mut lines = head.split("\r\n");
    let line = lines.next().ok_or(())?;
    let mut parts = line.split(' ');
    let method = parts.next().ok_or(())?.to_string();
    let path = parts.next().ok_or(())?.to_string();
    if method.len() > 16 || path.len() > 2048 {
        return Err(());
    }
    let mut len = 0usize;
    for header in lines {
        let lower = header.to_ascii_lowercase();
        if let Some(value) = lower.strip_prefix("content-length:") {
            len = value.trim().parse().map_err(|_| ())?;
            if len > 65_536 {
                return Err(());
            }
        }
    }
    let mut body = buf[header_at + 4..].to_vec();
    while body.len() < len {
        let n = stream.read(&mut tmp).map_err(|_| ())?;
        if n == 0 {
            return Err(());
        }
        body.extend_from_slice(&tmp[..n]);
        if body.len() > 65_536 {
            return Err(());
        }
    }
    body.truncate(len);
    Ok(Req { method, path, body })
}

fn client_tap(args: &[String]) -> Result<(), String> {
    if args.len() != 2 {
        return Err("usage: simserve tap X Y".to_string());
    }
    let x: f64 = args[0]
        .parse()
        .map_err(|_| "x is not a number".to_string())?;
    let y: f64 = args[1]
        .parse()
        .map_err(|_| "y is not a number".to_string())?;
    let base = base_url()?;
    post_json(&base, &format!(r#"{{"type":"begin","x":{x},"y":{y}}}"#))?;
    thread::sleep(Duration::from_millis(40));
    post_json(&base, &format!(r#"{{"type":"end","x":{x},"y":{y}}}"#))
}

fn client_button(args: &[String]) -> Result<(), String> {
    let name = args.first().map(String::as_str).unwrap_or("home");
    post_json(
        &base_url()?,
        &format!(r#"{{"type":"button","name":"{name}"}}"#),
    )
}

fn client_type(args: &[String]) -> Result<(), String> {
    if args.is_empty() {
        return Err("usage: simserve type TEXT".to_string());
    }
    let text = args.join(" ");
    let mut escaped = String::new();
    for ch in text.chars() {
        match ch {
            '\\' => escaped.push_str("\\\\"),
            '"' => escaped.push_str("\\\""),
            c => escaped.push(c),
        }
    }
    post_json(
        &base_url()?,
        &format!(r#"{{"type":"text","text":"{escaped}"}}"#),
    )
}

fn base_url() -> Result<String, String> {
    let path = std::env::temp_dir().join("simserve.url");
    let text = fs::read_to_string(path).map_err(|_| "simserve is not running".to_string())?;
    let url = text.trim();
    if !url.starts_with("http://127.0.0.1:") {
        return Err("preview URL is not local".to_string());
    }
    Ok(url.to_string())
}

fn post_json(base: &str, body: &str) -> Result<(), String> {
    let host = base.trim_start_matches("http://");
    let mut stream = TcpStream::connect(host).map_err(|_| "simserve is not running".to_string())?;
    let req = format!(
        "POST /input HTTP/1.1\r\nHost: {host}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    );
    stream
        .write_all(req.as_bytes())
        .map_err(|err| err.to_string())?;
    let mut buf = [0u8; 256];
    let n = stream.read(&mut buf).unwrap_or(0);
    let text = String::from_utf8_lossy(&buf[..n]);
    let line = text.lines().next().unwrap_or("");
    if line.contains(" 204 ") {
        Ok(())
    } else {
        Err(format!("touch was refused: {line}"))
    }
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(|err| err.into_inner())
}
