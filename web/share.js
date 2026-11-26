// A shared experiment travels in the URL fragment, so no server stores it:
// "#w=" + base64url(deflate-raw(JSON)).

const PREFIX = "#w=";
const VERSION = 1;

export async function encodeShare({ mode, example, files }) {
  const json = JSON.stringify({ v: VERSION, mode, example, files });
  const stream = new Blob([json]).stream().pipeThrough(new CompressionStream("deflate-raw"));
  const bytes = new Uint8Array(await new Response(stream).arrayBuffer());
  let binary = "";
  for (const b of bytes) {
    binary += String.fromCharCode(b);
  }
  return PREFIX + btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

export async function decodeShare(hash) {
  if (!hash.startsWith(PREFIX)) {
    return null;
  }
  const b64 = hash.slice(PREFIX.length).replace(/-/g, "+").replace(/_/g, "/");
  const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
  const stream = new Blob([bytes]).stream().pipeThrough(new DecompressionStream("deflate-raw"));
  const data = JSON.parse(await new Response(stream).text());
  if (data.v !== VERSION || typeof data.files !== "object" || data.files === null) {
    throw new Error("unsupported shared workspace");
  }
  const files = {};
  for (const [name, content] of Object.entries(data.files)) {
    if (/^[\w.-]+$/.test(name) && typeof content === "string") {
      files[name] = content;
    }
  }
  return { mode: data.mode, example: data.example, files };
}
