// yggstore's mail Worker (see docs/mail.md). Cloudflare Email Routing hands
// it each message; it seals the message for the recipient's sharing code
// and posts it to a web node through the group's tunnel. If no web node
// takes it, the Worker fails and the sending server tries again later.
//
// Settings (wrangler.jsonc vars and secrets):
//   MAILBOXES     JSON: {"you@example.org": {"node": "...", "code": "ys1..."}}
//                 ("*@example.org" catches the domain's other addresses);
//                 `yggstore mail address` prints an entry. An address not
//                 listed here is looked up in the names the group's admin
//                 has given (asked of a web node) before the catch-all.
//   INGEST_URL    https://NAME/_yggstore/mail, NAME routed to the web nodes
//   INGEST_TOKEN  secret; the web nodes' -mail-in token file holds the same
//   HELD          optional KV namespace: when no web node takes a message it
//                 is kept there, still sealed, and retried every few minutes
//                 (cron trigger) for HOLD_DAYS (default 7)
//   COPY_TOKEN    optional secret: lets a bound Worker hand over copies
//                 (POST /copy); mail-bridge-test holds the same

export default {
  async email(message, env) {
    const raw = new Uint8Array(await new Response(message.raw).arrayBuffer());
    const r = await deliver(env, message.to, message.from, raw);
    if (r === "no mailbox") message.setReject("No such mailbox here");
  },

  // Every few minutes: deliver held messages, oldest first. Stops at the
  // first one no web node takes, so the rest wait for the next run.
  async scheduled(event, env) {
    if (!env.HELD) return;
    let cursor;
    do {
      const list = await env.HELD.list({ prefix: "held/", cursor });
      for (const k of list.keys) {
        const sealed = await env.HELD.get(k.name, "arrayBuffer");
        if (sealed === null) continue;
        const { result, detail } = await post(env, k.metadata.node, k.metadata.code, sealed);
        if (result === "ok") {
          await env.HELD.delete(k.name);
          console.log(`[OK] delivered ${k.name}, ${Math.round((Date.now() - k.metadata.since) / 60000)} min late`);
          continue;
        }
        console.log(`[HELD] ${k.name} still waiting: ${detail}`);
        if (result === "down") return;
      }
      cursor = list.list_complete ? undefined : list.cursor;
    } while (cursor);
  },

  // POST /copy?to=ADDRESS&from=ADDRESS, the message as the body: a copy
  // of mail another of the account's Workers carries (mail-bridge-test,
  // for addresses still on localmail), delivered as if it had come here.
  // Only a Worker bound to this one reaches it (no workers.dev, no route),
  // and only with COPY_TOKEN. 200: delivered or held; 404: no mailbox.
  // Anything else: a quick look at how many messages are waiting.
  async fetch(request, env) {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname === "/copy") {
      if (!env.COPY_TOKEN || request.headers.get("Authorization") !== `Bearer ${env.COPY_TOKEN}`) {
        return new Response("not allowed\n", { status: 403 });
      }
      const to = url.searchParams.get("to") || "";
      const raw = new Uint8Array(await request.arrayBuffer());
      try {
        const r = await deliver(env, to, url.searchParams.get("from") || "", raw);
        if (r === "no mailbox") return new Response("no such mailbox here\n", { status: 404 });
        return new Response(r + "\n");
      } catch (e) {
        return new Response(`not delivered: ${e.message}\n`, { status: 502 });
      }
    }
    if (!env.HELD) return new Response("no holding store\n");
    let n = 0, cursor;
    do {
      const list = await env.HELD.list({ prefix: "held/", cursor });
      n += list.keys.length;
      cursor = list.list_complete ? undefined : list.cursor;
    } while (cursor);
    return new Response(`${n} message(s) waiting for a web node\n`);
  },
};

// deliver seals one message for its mailbox and hands it to a web node, or
// holds it when none answers: "delivered", "held" or "no mailbox". It
// throws when a web node refuses it, or none answers and there is nowhere
// to hold it, so the sender tries again.
async function deliver(env, toAddr, from, raw) {
  const boxes = JSON.parse(env.MAILBOXES || "{}");
  const to = toAddr.toLowerCase();
  const box = boxes[to] ?? (await lookup(env, to)) ?? boxes["*@" + to.split("@").pop()];
  if (!box) return "no mailbox";
  const clean = (s) => s.replace(/[\r\n<>]/g, "");
  const added = new TextEncoder().encode(
    `Delivered-To: ${clean(to)}\r\nReturn-Path: <${clean(from)}>\r\n`,
  );
  const sealed = await seal(box.code, concat(added, raw));
  const { result, detail } = await post(env, box.node, box.code, sealed);
  if (result === "ok") return "delivered";
  if (result === "refused" || !env.HELD) throw new Error(detail);
  // No web node could take it: keep it (sealed, so only the recipient can
  // read it) and try again from the scheduled run, for HOLD_DAYS.
  const since = Date.now();
  const key = `held/${String(since).padStart(15, "0")}-${crypto.randomUUID()}`;
  await env.HELD.put(key, sealed, {
    expiration: Math.floor(since / 1000) + holdDays(env) * 86400,
    metadata: { node: box.node, code: box.code, since, error: detail.slice(0, 200) },
  });
  console.log(`[HELD] for ${box.node}: ${detail}; kept as ${key}`);
  return "held";
}

// post hands a sealed message to a web node: ok, refused (a web node said
// no, so holding it won't help) or down (none answered, or the tunnel had
// no web node behind it).
// code, the sharing code it's sealed for, lets the web node add it to the
// mailbox's log too (package maillog); older web nodes ignore it.
async function post(env, node, code, sealed) {
  let res;
  try {
    const q = `node=${encodeURIComponent(node)}` + (code ? `&code=${encodeURIComponent(code)}` : "");
    res = await fetch(`${env.INGEST_URL}?${q}`, {
      method: "POST",
      headers: { Authorization: `Bearer ${env.INGEST_TOKEN}`, "Content-Type": "application/octet-stream" },
      body: sealed,
    });
  } catch (e) {
    return { result: "down", detail: `no web node answered: ${e.message}` };
  }
  if (res.ok) return { result: "ok", detail: "" };
  const detail = `web node answered ${res.status}: ${(await res.text()).slice(0, 200)}`;
  if (res.status >= 500 || res.status === 404 || res.status === 429) return { result: "down", detail };
  return { result: "refused", detail };
}

function holdDays(env) {
  return Number(env.HOLD_DAYS) > 0 ? Number(env.HOLD_DAYS) : 7;
}

// lookup asks a web node whose address this is, from the group's names:
// {node, code}, or undefined if it is no one's. A web node that can't be
// reached fails the message, so the sender retries.
async function lookup(env, to) {
  const url = new URL(env.INGEST_URL);
  url.pathname = "/_yggstore/mailbox";
  url.search = "?to=" + encodeURIComponent(to);
  const res = await fetch(url, { headers: { Authorization: `Bearer ${env.INGEST_TOKEN}` } });
  if (res.status === 404) return undefined;
  if (!res.ok) {
    throw new Error(`web node answered ${res.status} to the lookup: ${(await res.text()).slice(0, 200)}`);
  }
  return await res.json();
}

// seal encrypts a message for a sharing code, as yggstore's mail.Seal does:
// "ygm1", an ephemeral X25519 public key, a nonce, then AES-256-GCM with a
// key from HKDF-SHA256 (salt: both public keys, info: "yggstore mail v1").
export async function seal(code, raw) {
  if (!code.startsWith("ys1")) throw new Error("not a sharing code");
  const to = fromB64url(code.slice(3));
  const subtle = crypto.subtle;
  const eph = await subtle.generateKey({ name: "X25519" }, true, ["deriveBits"]);
  const toKey = await subtle.importKey("raw", to, { name: "X25519" }, false, []);
  const shared = await subtle.deriveBits({ name: "X25519", public: toKey }, eph.privateKey, 256);
  const ephPub = new Uint8Array(await subtle.exportKey("raw", eph.publicKey));
  const hkdf = await subtle.importKey("raw", shared, "HKDF", false, ["deriveKey"]);
  const key = await subtle.deriveKey(
    { name: "HKDF", hash: "SHA-256", salt: concat(ephPub, to), info: new TextEncoder().encode("yggstore mail v1") },
    hkdf, { name: "AES-GCM", length: 256 }, false, ["encrypt"],
  );
  const nonce = crypto.getRandomValues(new Uint8Array(12));
  const header = concat(new TextEncoder().encode("ygm1"), ephPub, nonce);
  const ct = await subtle.encrypt({ name: "AES-GCM", iv: nonce, additionalData: header }, key, raw);
  return concat(header, new Uint8Array(ct));
}

function concat(...parts) {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let i = 0;
  for (const p of parts) {
    out.set(p, i);
    i += p.length;
  }
  return out;
}

function fromB64url(s) {
  const bin = atob(s.replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}
