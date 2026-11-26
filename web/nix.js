// Downloads a Nix closure from a binary cache into a MemoryFs. Every NAR is
// kept, compressed, in the Cache API, so a reload unpacks without downloading.

export const CACHE_NAME = "traefik-playground-nars-v1";
const PARALLEL_DOWNLOADS = 4;

export async function loadClosure(closure, fs, onProgress = () => {}) {
  const cache = await caches.open(CACHE_NAME);
  const progress = {
    total: closure.paths.reduce((n, p) => n + p.fileSize, 0),
    downloaded: 0,
    cached: 0,
    unpacked: 0,
    paths: closure.paths.length,
  };
  const report = () => onProgress({ ...progress });

  const decoders = decoderPool(
    Math.max(1, Math.min(4, Math.floor((navigator.hardwareConcurrency || 2) / 2))),
  );
  const bySize = [...closure.paths].sort((a, b) => b.fileSize - a.fileSize);
  try {
    await eachLimit(bySize, PARALLEL_DOWNLOADS, async (path) => {
      const compressed = await download(cache, path, (n, fromCache) => {
        progress[fromCache ? "cached" : "downloaded"] += n;
        report();
      });
      const nar =
        path.compression === "zstd"
          ? await decoders.decode(compressed, path.narSize)
          : new Uint8Array(compressed);
      unpackNar(nar, fs, `/nix/store/${path.basename}`, path.only);
      progress.unpacked++;
      report();
    });
  } finally {
    decoders.close();
  }
  return progress;
}

// download returns the bytes of path.url, from the Cache API when an earlier
// visit stored them there, after checking their size and SHA-256.
export async function download(cache, path, onBytes) {
  const hit = await cache.match(path.url);
  if (hit) {
    const bytes = await hit.arrayBuffer();
    onBytes(bytes.byteLength, true);
    return bytes;
  }

  const res = await fetch(path.url);
  if (!res.ok) {
    throw new Error(`${path.url}: HTTP ${res.status}`);
  }
  const body = new Uint8Array(path.fileSize);
  let offset = 0;
  const reader = res.body.getReader();
  for (;;) {
    const { value, done } = await reader.read();
    if (done) {
      break;
    }
    body.set(value, offset);
    offset += value.byteLength;
    onBytes(value.byteLength, false);
  }
  if (offset !== path.fileSize) {
    throw new Error(`${path.basename}: got ${offset} bytes, expected ${path.fileSize}`);
  }

  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", body));
  const hex = [...digest].map((b) => b.toString(16).padStart(2, "0")).join("");
  if (hex !== path.fileSha256) {
    throw new Error(`${path.basename}: hash mismatch`);
  }
  await cache.put(path.url, new Response(body));
  return body.buffer;
}

function decoderPool(size) {
  const workers = Array.from(
    { length: size },
    () => new Worker(new URL("./decode-worker.js", import.meta.url), { type: "module" }),
  );
  const pending = new Map();
  let nextId = 0;
  for (const worker of workers) {
    worker.onmessage = ({ data: { id, out, error } }) => {
      const { resolve, reject } = pending.get(id);
      pending.delete(id);
      error ? reject(new Error(error)) : resolve(out);
    };
  }
  return {
    decode(bytes, size) {
      const id = nextId++;
      const worker = workers[id % workers.length];
      return new Promise((resolve, reject) => {
        pending.set(id, { resolve, reject });
        worker.postMessage({ id, bytes, size }, [bytes]);
      });
    },
    close: () => workers.forEach((w) => w.terminate()),
  };
}

async function eachLimit(items, limit, fn) {
  let next = 0;
  const run = async () => {
    while (next < items.length) {
      await fn(items[next++]);
    }
  };
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, run));
}

// unpackNar writes a NAR (nix-archive-1) under root. With `only`, just those
// files (relative to root) are written, copied out of the archive so it can
// be freed.
export function unpackNar(nar, fs, root, only) {
  const keep = only ? new Set(only) : null;
  const view = new DataView(nar.buffer, nar.byteOffset, nar.byteLength);
  const text = new TextDecoder();
  let pos = 0;

  const bytes = () => {
    const len = Number(view.getBigUint64(pos, true));
    pos += 8;
    const out = nar.subarray(pos, pos + len);
    pos += (len + 7) & ~7;
    return out;
  };
  const str = () => text.decode(bytes());
  const expect = (want) => {
    const got = str();
    if (got !== want) {
      throw new Error(`${root}: bad NAR, expected "${want}", got "${got}"`);
    }
  };

  const node = (rel) => {
    const path = rel ? `${root}/${rel}` : root;
    const wanted = keep === null || keep.has(rel);
    expect("(");
    expect("type");
    switch (str()) {
      case "regular": {
        let tag = str();
        const executable = tag === "executable";
        if (executable) {
          expect("");
          tag = str();
        }
        if (tag !== "contents") {
          throw new Error(`${path}: bad NAR, expected "contents"`);
        }
        const contents = bytes();
        if (wanted) {
          fs.writeFile(path, keep ? contents.slice() : contents, {
            mode: executable ? 0o755 : 0o644,
          });
        }
        expect(")");
        return;
      }
      case "symlink":
        expect("target");
        {
          const target = str();
          if (wanted) {
            fs.writeLink(path, target);
          }
        }
        expect(")");
        return;
      case "directory":
        if (keep === null) {
          fs.mkdirp(path);
        }
        for (;;) {
          const tag = str();
          if (tag === ")") {
            return;
          }
          if (tag !== "entry") {
            throw new Error(`${path}: bad NAR, expected "entry"`);
          }
          expect("(");
          expect("name");
          const name = str();
          expect("node");
          node(rel ? `${rel}/${name}` : name);
          expect(")");
        }
      default:
        throw new Error(`${path}: bad NAR, unknown node type`);
    }
  };

  expect("nix-archive-1");
  node("");
}
