use std::io::{Read, Write};
use std::net::TcpStream;
use std::process::{Command, Stdio};
use std::time::Duration;

#[test]
fn binary_serves_mjs_and_records_a_touch() {
    let dir = std::env::temp_dir().join(format!("simserve-test-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let jpeg = dir.join("frame.jpg");
    let log = dir.join("touch.log");
    let url_file = dir.join("simserve.url");
    std::fs::write(&jpeg, [0xff, 0xd8, 0xff, 0xd9]).unwrap();

    let mut child = Command::new(env!("CARGO_BIN_EXE_simserve"))
        .args([
            "--listen",
            "127.0.0.1:0",
            "--fixture",
            jpeg.to_str().unwrap(),
            "--touch-log",
            log.to_str().unwrap(),
            "--url-file",
            url_file.to_str().unwrap(),
        ])
        .stdout(Stdio::piped())
        .stderr(Stdio::null())
        .spawn()
        .unwrap();
    let mut stdout = child.stdout.take().unwrap();
    let url = std::thread::scope(|scope| {
        let handle = scope.spawn(|| {
            let mut buf = Vec::new();
            let mut byte = [0u8; 1];
            while stdout.read(&mut byte).unwrap_or(0) == 1 {
                if byte[0] == b'\n' {
                    break;
                }
                buf.push(byte[0]);
                if buf.len() > 200 {
                    break;
                }
            }
            String::from_utf8(buf).unwrap_or_default()
        });
        let _ = handle.join();
        // scope returns the string via the join above. Rebuild by reading the file.
        String::new()
    });
    let _ = url;
    let deadline = std::time::Instant::now() + Duration::from_secs(3);
    let mut base = String::new();
    while std::time::Instant::now() < deadline {
        if let Ok(text) = std::fs::read_to_string(&url_file) {
            base = text.trim().to_string();
            if !base.is_empty() {
                break;
            }
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    assert!(base.starts_with("http://127.0.0.1:"), "{base}");

    let host = base.trim_start_matches("http://");
    let mut stream = TcpStream::connect(host).unwrap();
    stream
        .write_all(b"GET /app.mjs HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
        .unwrap();
    let mut page = Vec::new();
    stream.read_to_end(&mut page).unwrap();
    let text = String::from_utf8_lossy(&page);
    assert!(text.contains("200"));
    assert!(text.contains("pointerdown"));
    assert!(!text.contains("typescript"));

    let body = r#"{"type":"begin","x":0.5,"y":0.25}"#;
    let req = format!(
        "POST /input HTTP/1.1\r\nHost: {host}\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    );
    let mut stream = TcpStream::connect(host).unwrap();
    stream.write_all(req.as_bytes()).unwrap();
    let mut resp = Vec::new();
    stream.read_to_end(&mut resp).unwrap();
    assert!(String::from_utf8_lossy(&resp).contains("204"), "{resp:?}");

    let logged = std::fs::read_to_string(&log).unwrap();
    assert_eq!(logged.trim(), "begin 0.5 0.25");

    let mut stream = TcpStream::connect(host).unwrap();
    stream
        .write_all(b"GET /frame.jpg HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
        .unwrap();
    let mut resp = Vec::new();
    stream.read_to_end(&mut resp).unwrap();
    let text = String::from_utf8_lossy(&resp);
    assert!(text.contains(" 200 "), "{text}");
    assert!(text.to_ascii_lowercase().contains("x-gen: 1"), "{text}");
    assert!(resp.ends_with(&[0xff, 0xd8, 0xff, 0xd9]), "{resp:?}");

    let _ = child.kill();
    let _ = child.wait();
    let _ = std::fs::remove_dir_all(&dir);
}
