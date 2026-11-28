// yggstore in a tab: boots Linux (unkernel) in this tab, runs Yggdrasil in
// it (yggstack: no IPv6 needed), peers with this box's Yggdrasil through
// the box's Wisp server (same address as this page), and opens the
// person's files on their box like any other device.
import { checkSupport, createKernel, wispBackend } from "./unkernel/web.mjs";

// The box whose files to open, over Yggdrasil. (One for now.)
const BOX = { name: "localbox-004", addr: "201:2833:bb73:58d3:efdd:9d35:aa53:d65b", port: 7490 };
// Inside the tab, Yggdrasil dials this; the Wisp server sends every
// stream to the box's own Yggdrasil, whatever address is asked for.
const PEER = "tcp://192.0.2.1:14416";

const $ = (id) => document.getElementById(id);
const show = (id, on = true) => { $(id).hidden = !on; };
function step(name, state, note = "") {
  const li = document.querySelector(`[data-step="${name}"]`);
  li.className = state;
  li.querySelector("small").textContent = note;
}
function fail(err) {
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
  for (let i = 0; i < 60 && !/Connected (in|out)bound/.test(log); i++) {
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
  const open = async () => {
    const r = await vm.fetch(url("/files"));
    return { status: r.status, html: await r.text() };
  };
  let res = await open();
  step("box", "done", `${BOX.name} answered`);
  shell(sh);
  if (res.status === 200) return files(res.html);

  show("ask");
  $("askbtn").onclick = async () => {
    $("askbtn").disabled = true;
    const body = new URLSearchParams({ name: $("devname").value, who: $("who").value });
    await vm.fetch(url("/files/ask"), {
      method: "POST", body: body.toString(),
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
    });
    show("asked");
    const start = Date.now();
    for (;;) {
      await new Promise((r) => setTimeout(r, 4000));
      $("askwait").textContent = `${Math.round((Date.now() - start) / 1000)} s`;
      res = await open();
      if (res.status === 200) { show("ask", false); return files(res.html); }
    }
  };
}

function files(html) {
  show("files");
  $("filesframe").srcdoc = html;
}

function shell(sh) {
  show("shell");
  const run = async () => {
    const cmd = $("cmd").value.trim();
    if (!cmd) return;
    $("run").disabled = true;
    try {
      const r = await sh(cmd);
      $("out").textContent += `$ ${cmd}\n${r.stdout}${r.stderr}`;
    } catch (e) {
      $("out").textContent += `$ ${cmd}\n${e}\n`;
    }
    $("out").scrollTop = $("out").scrollHeight;
    $("run").disabled = false;
  };
  $("run").onclick = run;
  $("cmd").onkeydown = (e) => { if (e.key === "Enter") run(); };
}

main().catch(fail);
