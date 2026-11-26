import { Decompress } from "./gen/vendor/fzstd/index.mjs";

// fzstd's one-shot decompress() throws "Invalid string length" on large NARs
// (kubernetes: 372 MB); its streaming decoder does not.
const CHUNK = 1 << 20;

self.onmessage = ({ data: { id, bytes, size } }) => {
  try {
    const input = new Uint8Array(bytes);
    const out = new Uint8Array(size);
    let offset = 0;
    const stream = new Decompress((chunk) => {
      out.set(chunk, offset);
      offset += chunk.length;
    });
    for (let i = 0; i < input.length; i += CHUNK) {
      stream.push(input.subarray(i, i + CHUNK), i + CHUNK >= input.length);
    }
    if (offset !== size) {
      throw new Error(`decompressed ${offset} bytes, expected ${size}`);
    }
    self.postMessage({ id, out }, [out.buffer]);
  } catch (err) {
    self.postMessage({ id, error: String(err) });
  }
};
