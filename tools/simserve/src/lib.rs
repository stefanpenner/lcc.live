//! A frame is JPEG bytes. A touch is a phase plus x and y in 0..=1.
//! The page is plain MJS. This crate does not serve TypeScript.

use std::fmt::Write as _;

pub mod frame;

pub const PAGE_HTML: &str = include_str!("../ui/index.html");
pub const PAGE_JS: &str = include_str!("../ui/app.mjs");

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Phase {
    Begin,
    Move,
    End,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Input {
    Touch { phase: Phase, x: f64, y: f64 },
    Button { name: String },
    Text { text: String },
}

#[derive(Debug, PartialEq)]
pub enum Outcome {
    Bytes {
        status: u16,
        content_type: &'static str,
        body: Vec<u8>,
    },
    /// The newest JPEG after this generation. The page asks for one at a time.
    Frame {
        after: u64,
    },
    Apply(Input),
}

/// The terminal copies the whole phone on each paint.
/// One drag published 41 pictures about 17 ms apart, and the page showed each one.
pub const FRAME_GAP_MS: u64 = 40;

/// copy_due is true when the last copy is old enough to paint again.
pub fn copy_due(since_ms: u64) -> bool {
    since_ms >= FRAME_GAP_MS
}

/// parse_input reads one JSON object from the page or the agent.
pub fn parse_input(raw: &[u8]) -> Result<Input, &'static str> {
    if raw.len() > 65_536 {
        return Err("touch JSON is too large");
    }
    let text = std::str::from_utf8(raw).map_err(|_| "touch JSON is not valid")?;
    let mut p = Parser {
        s: text.trim(),
        i: 0,
    };
    p.skip();
    let map = p.object()?;
    p.skip();
    if p.i != p.s.len() {
        return Err("touch JSON is not valid");
    }
    let kind = map.get("type").ok_or("touch JSON is not valid")?;
    match kind.as_str() {
        "begin" | "move" | "end" => {
            let x = num(&map, "x")?;
            let y = num(&map, "y")?;
            if !(0.0..=1.0).contains(&x) || !(0.0..=1.0).contains(&y) {
                return Err("touch point is outside the screen");
            }
            let phase = match kind.as_str() {
                "begin" => Phase::Begin,
                "move" => Phase::Move,
                _ => Phase::End,
            };
            Ok(Input::Touch { phase, x, y })
        }
        "button" => {
            let name = map.get("name").ok_or("touch JSON is not valid")?;
            if name != "home" {
                return Err("button is not supported");
            }
            Ok(Input::Button { name: name.clone() })
        }
        "text" => {
            let text = map.get("text").ok_or("touch JSON is not valid")?;
            if text.is_empty() || text.chars().count() > 256 {
                return Err("text length is not supported");
            }
            Ok(Input::Text { text: text.clone() })
        }
        _ => Err("touch JSON is not valid"),
    }
}

/// respond chooses the page, the script, the health check, or one input.
pub fn respond(method: &str, path: &str, body: &[u8]) -> Result<Outcome, &'static str> {
    let route = path.split('?').next().unwrap_or(path);
    match (method, route) {
        ("GET", "/") => Ok(html(PAGE_HTML.as_bytes())),
        ("GET", "/app.mjs") => Ok(Outcome::Bytes {
            status: 200,
            content_type: "text/javascript; charset=utf-8",
            body: PAGE_JS.as_bytes().to_vec(),
        }),
        ("GET", "/health") => Ok(Outcome::Bytes {
            status: 200,
            content_type: "text/plain; charset=utf-8",
            body: b"ok\n".to_vec(),
        }),
        ("GET", "/frame.jpg") => Ok(Outcome::Frame {
            after: query_after(path),
        }),
        ("POST", "/input") => Ok(Outcome::Apply(parse_input(body)?)),
        ("GET", _) => Ok(Outcome::Bytes {
            status: 404,
            content_type: "text/plain; charset=utf-8",
            body: b"path is missing\n".to_vec(),
        }),
        _ => Ok(Outcome::Bytes {
            status: 405,
            content_type: "text/plain; charset=utf-8",
            body: b"method is not supported\n".to_vec(),
        }),
    }
}

fn query_after(path: &str) -> u64 {
    let Some(query) = path.split_once('?').map(|(_, query)| query) else {
        return 0;
    };
    for part in query.split('&') {
        if let Some(value) = part.strip_prefix("after=") {
            return value.parse().unwrap_or(0);
        }
    }
    0
}

fn html(body: &[u8]) -> Outcome {
    Outcome::Bytes {
        status: 200,
        content_type: "text/html; charset=utf-8",
        body: body.to_vec(),
    }
}

fn num(map: &Map, key: &str) -> Result<f64, &'static str> {
    let raw = map.get(key).ok_or("touch JSON is not valid")?;
    let n: f64 = raw.parse().map_err(|_| "touch JSON is not valid")?;
    if !n.is_finite() {
        return Err("touch JSON is not valid");
    }
    Ok(n)
}

type Map = std::collections::BTreeMap<String, String>;

struct Parser<'a> {
    s: &'a str,
    i: usize,
}

impl<'a> Parser<'a> {
    fn skip(&mut self) {
        while matches!(
            self.s.as_bytes().get(self.i),
            Some(b' ' | b'\n' | b'\r' | b'\t')
        ) {
            self.i += 1;
        }
    }

    fn object(&mut self) -> Result<Map, &'static str> {
        self.skip();
        if !self.eat(b'{') {
            return Err("touch JSON is not valid");
        }
        let mut map = Map::new();
        loop {
            self.skip();
            if self.eat(b'}') {
                return Ok(map);
            }
            if !map.is_empty() && !self.eat(b',') {
                return Err("touch JSON is not valid");
            }
            self.skip();
            let key = self.string()?;
            self.skip();
            if !self.eat(b':') {
                return Err("touch JSON is not valid");
            }
            self.skip();
            let value = self.value()?;
            if map.insert(key, value).is_some() {
                return Err("touch JSON is not valid");
            }
            self.skip();
        }
    }

    fn value(&mut self) -> Result<String, &'static str> {
        self.skip();
        if self.peek(b'"') {
            return self.string();
        }
        let start = self.i;
        while matches!(
            self.s.as_bytes().get(self.i),
            Some(b'0'..=b'9' | b'-' | b'+' | b'.' | b'e' | b'E')
        ) {
            self.i += 1;
        }
        if self.i == start {
            return Err("touch JSON is not valid");
        }
        Ok(self.s[start..self.i].to_string())
    }

    fn string(&mut self) -> Result<String, &'static str> {
        if !self.eat(b'"') {
            return Err("touch JSON is not valid");
        }
        let mut out = String::new();
        while self.i < self.s.len() {
            let c = self.s[self.i..].chars().next().unwrap();
            self.i += c.len_utf8();
            match c {
                '"' => return Ok(out),
                '\\' => {
                    let e = self.s[self.i..]
                        .chars()
                        .next()
                        .ok_or("touch JSON is not valid")?;
                    self.i += e.len_utf8();
                    match e {
                        '"' => out.push('"'),
                        '\\' => out.push('\\'),
                        '/' => out.push('/'),
                        'n' => out.push('\n'),
                        't' => out.push('\t'),
                        _ => return Err("touch JSON is not valid"),
                    }
                }
                c if (c as u32) < 0x20 => return Err("touch JSON is not valid"),
                c => out.push(c),
            }
        }
        Err("touch JSON is not valid")
    }

    fn eat(&mut self, b: u8) -> bool {
        if self.peek(b) {
            self.i += 1;
            true
        } else {
            false
        }
    }

    fn peek(&self, b: u8) -> bool {
        self.s.as_bytes().get(self.i) == Some(&b)
    }
}

pub fn reason(status: u16) -> &'static str {
    match status {
        200 => "OK",
        204 => "No Content",
        400 => "Bad Request",
        404 => "Not Found",
        405 => "Method Not Allowed",
        503 => "Unavailable",
        _ => "ERR",
    }
}

/// status_line writes one short HTTP response.
pub fn status_line(status: u16, content_type: &str, body: &[u8]) -> Vec<u8> {
    let mut head = String::new();
    let _ = write!(
        head,
        "HTTP/1.1 {status} {}\r\nContent-Type: {content_type}\r\nContent-Length: {}\r\nConnection: close\r\nCache-Control: no-store\r\n\r\n",
        reason(status),
        if status == 204 { 0 } else { body.len() }
    );
    let mut out = head.into_bytes();
    if status != 204 {
        out.extend_from_slice(body);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_a_touch_and_rejects_the_edges() {
        let got = parse_input(br#"{"type":"begin","x":0.25,"y":1}"#).unwrap();
        assert_eq!(
            got,
            Input::Touch {
                phase: Phase::Begin,
                x: 0.25,
                y: 1.0
            }
        );
        assert!(parse_input(br#"{"type":"begin","x":1.1,"y":0}"#).is_err());
        assert!(parse_input(br#"{"type":"button","name":"home"}"#).is_ok());
        assert!(parse_input(br#"{"type":"text","text":"hi"}"#).is_ok());
        assert!(parse_input(br#"{"type":"button","name":"power"}"#).is_err());
    }

    #[test]
    fn page_is_mjs() {
        assert!(PAGE_HTML.contains(r#"type="module" src="/app.mjs""#));
        assert!(!PAGE_JS.contains("typescript"));
        assert!(!PAGE_JS.contains(".ts"));
        assert!(PAGE_JS.contains("pointerdown"));
        assert!(PAGE_JS.contains("/frame.jpg"));
        assert!(!PAGE_HTML.contains("stream.mjpeg"));
        let decode = PAGE_JS.find("createImageBitmap").expect("decode");
        assert!(
            PAGE_JS[decode..].contains("if (slot)"),
            "a newer picture replaces the one in hand"
        );
        assert!(PAGE_JS.contains("slot = frame"));
        assert!(PAGE_JS.matches("incoming = pull()").count() >= 2);
    }

    #[test]
    fn a_copy_waits_out_the_gap() {
        assert!(!copy_due(0));
        assert!(!copy_due(FRAME_GAP_MS - 1));
        assert!(copy_due(FRAME_GAP_MS));
        assert!(copy_due(FRAME_GAP_MS + 17));
    }

    #[test]
    fn routes() {
        match respond("GET", "/app.mjs", b"").unwrap() {
            Outcome::Bytes { status, body, .. } => {
                assert_eq!(status, 200);
                assert_eq!(body, PAGE_JS.as_bytes());
            }
            other => panic!("{other:?}"),
        }
        assert!(matches!(
            respond("GET", "/frame.jpg?after=4", b"").unwrap(),
            Outcome::Frame { after: 4 }
        ));
        assert!(matches!(
            respond("GET", "/frame.jpg", b"").unwrap(),
            Outcome::Frame { after: 0 }
        ));
        assert!(matches!(
            respond("POST", "/input", br#"{"type":"end","x":0,"y":0}"#).unwrap(),
            Outcome::Apply(Input::Touch {
                phase: Phase::End,
                ..
            })
        ));
        match respond("POST", "/input", b"{").unwrap_err() {
            "touch JSON is not valid" => {}
            other => panic!("{other}"),
        }
        match respond("GET", "/missing", b"").unwrap() {
            Outcome::Bytes { status: 404, .. } => {}
            other => panic!("{other:?}"),
        }
    }

    #[test]
    fn parse_never_panics() {
        let samples: &[&[u8]] = &[
            b"",
            b"{",
            b"[]",
            b"null",
            b"{\"type\":",
            b"{\"type\":\"begin\",\"x\":1e999,\"y\":0}",
            b"{\"type\":\"text\",\"text\":\"\"}",
            b"{\"type\":\"begin\",\"x\":\"a\",\"y\":0}",
            &[0xff, 0xfe],
        ];
        for sample in samples {
            let _ = parse_input(sample);
        }
        let mut buf = [0u8; 64];
        let mut state = 0x1234_5678u32;
        for _ in 0..100_000 {
            for b in &mut buf {
                state = state.wrapping_mul(1664525).wrapping_add(1013904223);
                *b = (state >> 16) as u8;
            }
            let _ = parse_input(&buf);
        }
    }
}
