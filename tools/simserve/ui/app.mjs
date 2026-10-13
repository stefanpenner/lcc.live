const screen = document.querySelector("#screen");
const home = document.querySelector("#home");

function point(ev) {
  const box = screen.getBoundingClientRect();
  const nw = screen.width || box.width;
  const nh = screen.height || box.height;
  const scale = Math.min(box.width / nw, box.height / nh);
  const w = nw * scale;
  const h = nh * scale;
  const left = box.left + (box.width - w) / 2;
  const top = box.top + (box.height - h) / 2;
  const x = (ev.clientX - left) / w;
  const y = (ev.clientY - top) / h;
  if (x < 0 || y < 0 || x > 1 || y > 1) {
    return null;
  }
  return { x, y };
}

function send(body) {
  fetch("/input", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(body),
  });
}

screen.addEventListener("pointerdown", (ev) => {
  const p = point(ev);
  if (!p) {
    return;
  }
  screen.setPointerCapture(ev.pointerId);
  send({ type: "begin", x: p.x, y: p.y });
});

screen.addEventListener("pointermove", (ev) => {
  if (!screen.hasPointerCapture(ev.pointerId)) {
    return;
  }
  const p = point(ev);
  if (!p) {
    return;
  }
  send({ type: "move", x: p.x, y: p.y });
});

function end(ev) {
  if (!screen.hasPointerCapture(ev.pointerId)) {
    return;
  }
  const p = point(ev);
  screen.releasePointerCapture(ev.pointerId);
  if (!p) {
    return;
  }
  send({ type: "end", x: p.x, y: p.y });
}

screen.addEventListener("pointerup", end);
screen.addEventListener("pointercancel", end);

home.addEventListener("click", () => {
  send({ type: "button", name: "home" });
});

let after = "0";
let slot = null;
let painting = false;

function wait(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function pull() {
  const since = after;
  return fetch("/frame.jpg?after=" + since, { cache: "no-store" }).then(async (res) => {
    if (res.status !== 200) {
      return null;
    }
    const gen = res.headers.get("x-gen");
    if (!gen || gen === since) {
      return null;
    }
    return { gen, blob: await res.blob() };
  });
}

async function paint() {
  if (painting) {
    return;
  }
  painting = true;
  const ctx = screen.getContext("2d");
  while (slot) {
    const show = slot;
    slot = null;
    let bmp;
    try {
      bmp = await createImageBitmap(show.blob);
    } catch (err) {
      continue;
    }
    if (slot) {
      const newer = slot;
      slot = null;
      bmp.close();
      try {
        bmp = await createImageBitmap(newer.blob);
      } catch (err) {
        continue;
      }
    }
    if (screen.width !== bmp.width || screen.height !== bmp.height) {
      screen.width = bmp.width;
      screen.height = bmp.height;
    }
    ctx.drawImage(bmp, 0, 0);
    bmp.close();
  }
  painting = false;
}

async function showFrames() {
  let incoming = pull();
  while (true) {
    let frame = null;
    try {
      frame = await incoming;
    } catch (err) {
      await wait(200);
      incoming = pull();
      continue;
    }
    incoming = pull();
    if (!frame) {
      continue;
    }
    after = frame.gen;
    slot = frame;
    paint();
  }
}

showFrames();
