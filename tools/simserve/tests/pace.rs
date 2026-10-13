use std::io::{Read, Write};
use std::net::TcpStream;
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

/// A drag must not publish every phone refresh.
/// The terminal copies the whole phone, and a 17 ms flood falls behind the finger.
#[test]
fn preview_frames_follow_a_drag() {
    let Ok(udid) = std::env::var("SIMSERVE_UDID") else {
        return;
    };
    if udid.is_empty() {
        return;
    }
    let dir = std::env::temp_dir().join(format!("simserve-pace-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let url_file = dir.join("simserve.url");
    let mut child = Command::new(env!("CARGO_BIN_EXE_simserve"))
        .args([
            "--udid",
            &udid,
            "--listen",
            "127.0.0.1:0",
            "--url-file",
            url_file.to_str().unwrap(),
        ])
        .stdout(Stdio::null())
        .stderr(Stdio::from(std::fs::File::create(dir.join("err")).unwrap()))
        .spawn()
        .unwrap();

    let base = wait_url(&url_file);
    let gaps = frame_gaps(&base, 20);
    let _ = child.kill();
    let _ = child.wait();
    let note = std::fs::read_to_string(dir.join("err")).unwrap_or_default();
    assert!(
        gaps.len() >= 8,
        "only {} frame gaps from {base}\n{note}",
        gaps.len()
    );
    let median = median_ms(&gaps);
    assert!(
        (30..120).contains(&median),
        "median frame gap {median} ms, gaps {gaps:?}\n{note}"
    );
}

fn wait_url(path: &std::path::Path) -> String {
    let deadline = Instant::now() + Duration::from_secs(5);
    while Instant::now() < deadline {
        if let Ok(text) = std::fs::read_to_string(path) {
            let base = text.trim().to_string();
            if base.starts_with("http://127.0.0.1:") {
                return base;
            }
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    panic!("simserve did not announce a URL");
}

fn frame_gaps(base: &str, n: usize) -> Vec<u128> {
    let host = base.trim_start_matches("http://").to_string();
    let drag_host = host.clone();
    std::thread::spawn(move || {
        std::thread::sleep(Duration::from_millis(300));
        swipe(&drag_host, 0.66, 0.50);
        std::thread::sleep(Duration::from_millis(300));
        swipe(&drag_host, 0.50, 0.66);
    });
    let mut after = 0u64;
    let mut arrivals = Vec::new();
    let deadline = Instant::now() + Duration::from_secs(8);
    while arrivals.len() < n && Instant::now() < deadline {
        let req = format!(
            "GET /frame.jpg?after={after} HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"
        );
        let mut stream = TcpStream::connect(&host).unwrap();
        stream
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        stream.write_all(req.as_bytes()).unwrap();
        let mut data = Vec::new();
        loop {
            let mut buf = [0u8; 65536];
            match stream.read(&mut buf) {
                Ok(0) => break,
                Ok(k) => data.extend_from_slice(&buf[..k]),
                Err(_) => break,
            }
        }
        let Some(head_end) = data.windows(4).position(|w| w == b"\r\n\r\n") else {
            continue;
        };
        let head = String::from_utf8_lossy(&data[..head_end]);
        if head.contains(" 204 ") {
            continue;
        }
        let mut gen = 0u64;
        for line in head.split("\r\n") {
            if let Some(value) = line.to_ascii_lowercase().strip_prefix("x-gen:") {
                gen = value.trim().parse().unwrap_or(0);
            }
        }
        if gen == 0 || gen == after {
            continue;
        }
        if arrivals.is_empty() {
            let (w, h) = jpeg_size(&data[head_end + 4..]);
            assert!(w.max(h) <= 1312, "frame is {w}x{h}");
        }
        after = gen;
        arrivals.push(Instant::now());
    }
    arrivals
        .windows(2)
        .map(|pair| pair[1].duration_since(pair[0]).as_millis())
        .collect()
}

fn swipe(host: &str, y0: f64, y1: f64) {
    post(host, &format!(r#"{{"type":"begin","x":0.5,"y":{y0}}}"#));
    for step in 1..=10 {
        let y = y0 + (y1 - y0) * (step as f64 / 10.0);
        post(host, &format!(r#"{{"type":"move","x":0.5,"y":{y:.4}}}"#));
        std::thread::sleep(Duration::from_millis(24));
    }
    post(host, &format!(r#"{{"type":"end","x":0.5,"y":{y1}}}"#));
}

fn post(host: &str, body: &str) {
    let req = format!(
        "POST /input HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    );
    let mut stream = TcpStream::connect(host).unwrap();
    stream
        .set_read_timeout(Some(Duration::from_secs(2)))
        .unwrap();
    stream.write_all(req.as_bytes()).unwrap();
    let mut buf = [0u8; 1024];
    let _ = stream.read(&mut buf);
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

fn median_ms(gaps: &[u128]) -> u128 {
    let mut sorted = gaps.to_vec();
    sorted.sort_unstable();
    sorted[sorted.len() / 2]
}
