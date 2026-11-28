// yggstore in a tab: boots Linux (unkernel) in this tab, runs Yggdrasil in
// it (yggstack: no IPv6 needed), peers with this box's Yggdrasil through
// the box's Wisp server (same address as this page), and opens the
// person's files on their box like any other device.
import { checkSupport, createKernel, wispBackend } from "./unkernel/web.mjs";
import { Terminal } from "./xterm/xterm.mjs";
import { FitAddon } from "./xterm/addon-fit.mjs";

// The box whose files to open, over Yggdrasil: box.json beside this page
// ({"name", "addr", "port"}), written when the page is put on a box.
let BOX;
// Inside the tab, Yggdrasil dials this; the Wisp server sends every
// stream to the box's own Yggdrasil, whatever address is asked for.
const PEER = "tcp://192.0.2.1:14416";

const $ = (id) => document.getElementById(id);
const show = (id, on = true) => { $(id).hidden = !on; };
// The step being done shows how long it has taken, so a slow step
// never looks like a page that has stopped.
let ticking = null;
function step(name, state, note = "") {
  const li = document.querySelector(`[data-step="${name}"]`);
  li.className = state;
  const small = li.querySelector("small");
  small.textContent = note;
  clearInterval(ticking);
  if (state === "doing") {
    const t0 = Date.now();
    ticking = setInterval(() => {
      small.textContent = `${note ? note + " · " : ""}${Math.round((Date.now() - t0) / 1000)} s`;
    }, 1000);
  }
}
// A link that drops mid-request leaves the request waiting for ever:
// give up after a while and try again, then say what failed.
function within(ms, what, p) {
  return Promise.race([p, new Promise((_, no) => setTimeout(() => no(new Error(`${what}: no answer in ${ms / 1000} s`)), ms))]);
}
async function retry(tries, what, fn) {
  for (let i = 1; ; i++) {
    try { return await fn(); } catch (e) {
      if (i >= tries) throw new Error(`${what} failed ${tries} times. Last: ${e.message}`);
      await new Promise((r) => setTimeout(r, 2000));
    }
  }
}
function fail(err) {
  clearInterval(ticking);
  show("failed");
  $("failwhy").textContent = String(err && err.stack || err);
  for (const li of document.querySelectorAll("li.doing")) li.className = "failed";
}

// The key: from #KEY once, then kept in this browser.
let token = location.hash.slice(1);
if (token) {
  localStorage.setItem("wispToken", token);
  history.replaceState(null, "", location.pathname);
} else {
  token = localStorage.getItem("wispToken") || "";
}

async function main() {
  const support = await checkSupport();
  if (!support.ok) {
    show("nosupport");
    $("nosupport-why").textContent = support.problems.join(" ");
    return;
  }
  if (!token) { show("needtoken"); return; }
  BOX = await (await fetch("box.json", { cache: "no-store" })).json();
  BOX.port ||= 7490;
  show("progress");

  step("download", "doing");
  const t0 = performance.now();
  const ysBytes = new Uint8Array(await (await fetch("yggstack")).arrayBuffer());
  step("download", "done", `${(ysBytes.length / 1048576).toFixed(0)} MB of tools`);

  step("boot", "doing");
  const wss = `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/wisp/${token}/`;
  const vm = await createKernel({
    distro: new URL("alpine.erofs", location.href).href,
    memoryMiB: 512,
    net: wispBackend(wss),
    mounts: { "/opt/ygg": { "yggstack": ysBytes } },
    onProgress: (p) => step("boot", "doing", p.stage || ""),
  });
  window.vm = vm; // for poking from the console
  const sh = async (cmd, input) => {
    const r = await vm.exec("sh", ["-c", cmd], input === undefined ? {} : { input });
    return r;
  };
  await sh("cp /opt/ygg/yggstack /tmp/ys && chmod +x /tmp/ys");
  step("boot", "done", `${((performance.now() - t0) / 1000).toFixed(1)} s`);

  // This tab's Yggdrasil identity: made once, kept in this browser, so
  // the tab stays the same device.
  step("ygg", "doing");
  let conf = JSON.parse(localStorage.getItem("yggConf") || "null");
  if (!conf) {
    const r = await sh("/tmp/ys -genconf -json");
    conf = JSON.parse(r.stdout);
    localStorage.setItem("yggConf", JSON.stringify({ PrivateKey: conf.PrivateKey }));
  }
  const full = {
    PrivateKey: conf.PrivateKey, Peers: [PEER], Listen: [], MulticastInterfaces: [],
    AdminListen: "none", IfName: "none", NodeInfoPrivacy: true,
  };
  await sh("cat > /tmp/ygg.json", JSON.stringify(full));
  const fwd = `127.0.0.1:${BOX.port}:[${BOX.addr}]:${BOX.port}`;
  await sh(`setsid /tmp/ys -useconffile /tmp/ygg.json -local-tcp ${fwd} > /tmp/ys.log 2>&1 < /dev/null &`);
  let log = "";
  for (let i = 0; i < 120 && !/Connected (in|out)bound/.test(log); i++) {
    await new Promise((r) => setTimeout(r, 500));
    log = (await sh("cat /tmp/ys.log")).stdout;
  }
  const addr = (log.match(/Your IPv6 address is (\S+)/) || [])[1];
  if (!/Connected (in|out)bound/.test(log)) throw new Error("Yggdrasil didn't connect:\n" + log);
  $("addr").textContent = addr || "?";
  show("device");
  step("ygg", "done", "through " + location.host);

  // The box: its hub answers only to its own address in Host, which
  // vm.fetch puts there from the URL.
  step("box", "doing", BOX.name);
  const url = (path) => `http://[${BOX.addr}]:${BOX.port}${path}`;
  const open = () => retry(4, "Reaching " + BOX.name, () => within(20000, BOX.name, (async () => {
    const r = await vm.fetch(url("/files"));
    return { status: r.status, html: await r.text() };
  })()));
  let res = await open();
  step("box", "done", `${BOX.name} answered`);
  terminal(vm);
  const box = boxFiles(url);
  if (res.status === 200) return box.show();

  show("ask");
  $("askbtn").onclick = async () => {
    $("askbtn").disabled = true;
    const body = new URLSearchParams({ name: $("devname").value, who: $("who").value });
    try {
      await retry(3, "Asking", () => within(20000, "Asking", vm.fetch(url("/files/ask"), {
        method: "POST", body: body.toString(),
        headers: { "Content-Type": "application/x-www-form-urlencoded" },
      })));
    } catch (e) { return fail(e); }
    show("asked");
    const start = Date.now();
    for (;;) {
      await new Promise((r) => setTimeout(r, 4000));
      $("askwait").textContent = `${Math.round((Date.now() - start) / 1000)} s`;
      try { res = await open(); } catch { continue; } // keep waiting
      if (res.status === 200) { show("ask", false); return box.show(); }
    }
  };
}

// The person's files, drawn here: the box's own page needs scripts and
// its own address, so this tab asks the box the same questions (the
// box's ?op= calls) through its own connection.
const esc = (t) => String(t).replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
const size = (n) => n >= 1 << 30 ? (n / (1 << 30)).toFixed(1) + " GB" : n >= 1 << 20 ? (n / (1 << 20)).toFixed(1) + " MB"
  : n >= 1024 ? Math.round(n / 1024) + " KB" : n + " bytes";
const join = (dir, name) => (dir ? dir + "/" + name : name);
const BIG = 32 << 20; // one request; bigger files: on a computer for now

function boxFiles(url) {
  const H = { "X-Yggstore": "1" };
  let here = "", again;
  const call = async (op, body, headers) => {
    const r = await within(120000, "The box", vm.fetch(url("/files?op=" + op), { method: "POST", body, headers }));
    const out = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(out.error || `That didn't work (${r.status})`);
    return out;
  };
  async function list(dir, quiet) {
    clearTimeout(again);
    if (!quiet) $("filelist").innerHTML = `<p class="note">Loading…</p>`;
    try {
      const out = await call("list", JSON.stringify({ path: dir }), { ...H, "Content-Type": "application/json" });
      here = out.path || "";
      const parts = here ? here.split("/") : [];
      $("crumbs").innerHTML = `<button class="link" data-dir="">Your files</button>` + parts.map((p, i) =>
        ` › <button class="link" data-dir="${esc(parts.slice(0, i + 1).join("/"))}">${esc(p)}</button>`).join("");
      const at = (n) => esc(join(here, n));
      $("filelist").innerHTML = out.entries.length ? out.entries.map((e) => e.folder
        ? `<div class="frow"><button class="link" data-dir="${at(e.name)}">📁 ${esc(e.name)}</button><span class="note">${esc(e.note || "")}</span></div>`
        : e.note
        ? `<div class="frow"><span>⏳ ${esc(e.name)}</span><span class="note">${esc(e.note)}</span></div>`
        : `<div class="frow"><button class="link" data-get="${at(e.name)}" title="Download">📄 ${esc(e.name)}</button><span class="note">${size(e.size || 0)}</span></div>`).join("")
        : `<p class="note">Nothing here yet.</p>`;
      // Something still being stored: look again shortly.
      if (out.entries.some((e) => e.note)) again = setTimeout(() => list(here, true), 5000);
    } catch (e) { $("filelist").innerHTML = ""; $("filesmsg").textContent = e.message; }
  }
  async function get(path) {
    $("filesmsg").textContent = `Downloading ${path}…`;
    try {
      const r = await within(300000, "The box", vm.fetch(url("/files?op=get&path=" + encodeURIComponent(path))));
      if (!r.ok) throw new Error(`Download failed (${r.status})`);
      const a = document.createElement("a");
      a.href = URL.createObjectURL(new Blob([await r.arrayBuffer()]));
      a.download = path.slice(path.lastIndexOf("/") + 1);
      a.click();
      setTimeout(() => URL.revokeObjectURL(a.href), 60000);
      $("filesmsg").textContent = "";
    } catch (e) { $("filesmsg").textContent = e.message; }
  }
  async function upload(files) {
    const failed = [];
    for (const f of files) {
      if (f.size > BIG) { failed.push(`${f.name} (over 32 MB: for now, upload it from a computer)`); continue; }
      $("filesmsg").textContent = `Uploading ${f.name}…`;
      try {
        await call("put", new Uint8Array(await f.arrayBuffer()), { ...H, "X-Dir": encodeURIComponent(here),
          "X-Name": encodeURIComponent(f.name), "X-Replace": "0", "Content-Type": "application/octet-stream" });
      } catch (e) { failed.push(`${f.name}: ${e.message}`); }
    }
    $("filesmsg").textContent = failed.length ? "Not uploaded: " + failed.join("; ") : "Uploaded: in your files now, and stored in the group within a minute or so.";
    list(here, true);
  }
  $("filelist").onclick = $("crumbs").onclick = (ev) => {
    const d = ev.target.closest("[data-dir]");
    if (d) { $("filesmsg").textContent = ""; return list(d.dataset.dir); }
    const g = ev.target.closest("[data-get]");
    if (g) return get(g.dataset.get);
  };
  $("upbtn").onclick = () => $("pick").click();
  $("pick").onchange = () => { const f = [...$("pick").files]; $("pick").value = ""; upload(f); };
  $("mkdir").onclick = async () => {
    const n = prompt("Name of the new folder");
    if (!n) return;
    try { await call("change", JSON.stringify({ op: "folder", path: join(here, n) }), { ...H, "Content-Type": "application/json" }); }
    catch (e) { $("filesmsg").textContent = e.message; }
    list(here);
  };
  return { show() { show("files"); list(""); } };
}

// A terminal on the machine in this tab: a login shell on its own pty.
// When it ends (exit), Enter starts a new one.
function terminal(vm) {
  show("shell");
  const term = new Terminal({ cursorBlink: true, fontSize: 13, convertEol: false,
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace", theme: { background: "#0f1215" } });
  const fit = new FitAddon();
  term.loadAddon(fit);
  term.open($("term"));
  fit.fit();
  let pty = null;
  const start = async () => {
    try {
      pty = await vm.spawn(undefined, undefined, { cols: term.cols, rows: term.rows });
    } catch (e) { term.write(`\r\nCouldn't start a shell: ${e.message}\r\n`); return; }
    const p = pty;
    p.output.pipeTo(new WritableStream({ write: (b) => term.write(b) })).catch(() => {});
    p.ended.catch(() => {}).finally(() => {
      if (pty !== p) return;
      pty = null;
      term.write("\r\n[the shell ended: press Enter for a new one]\r\n");
    });
  };
  term.onData((d) => {
    if (pty) pty.write(d).catch(() => {});
    else if (d === "\r") start();
  });
  new ResizeObserver(() => {
    fit.fit();
    if (pty) try { pty.resize(term.cols, term.rows); } catch {}
  }).observe($("term"));
  start();
}

// One tab per browser: tabs share this browser's device key, and two
// copies of one device on the network take each other's answers.
if (navigator.locks) {
  navigator.locks.request("yggstore-tab", { ifAvailable: true }, (lock) => {
    if (!lock) { show("twice"); return; }
    return main().catch(fail).then(() => new Promise(() => {})); // held while the tab is open
  });
} else {
  main().catch(fail);
}
