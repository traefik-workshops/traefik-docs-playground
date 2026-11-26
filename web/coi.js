// Adds the COOP/COEP headers that static hosts such as GitHub Pages cannot send: the guest's CPUs share memory.
if (typeof window === "undefined") {
  self.addEventListener("install", () => self.skipWaiting());
  self.addEventListener("activate", (event) => event.waitUntil(self.clients.claim()));
  self.addEventListener("fetch", (event) => {
    const req = event.request;
    if (new URL(req.url).origin !== self.location.origin) return;
    event.respondWith(
      fetch(req).then((res) => {
        if (res.status === 0) return res;
        const headers = new Headers(res.headers);
        headers.set("Cross-Origin-Opener-Policy", "same-origin");
        headers.set("Cross-Origin-Embedder-Policy", "credentialless");
        return new Response(res.body, { status: res.status, statusText: res.statusText, headers });
      }),
    );
  });
} else {
  // Never resolves when the page reloads to come under the service worker.
  window.isolated = (async () => {
    if (window.crossOriginIsolated || !window.isSecureContext || !navigator.serviceWorker) return;
    const controlled = navigator.serviceWorker.controller;
    await navigator.serviceWorker.register(document.currentScript.src);
    // Controlled yet not isolated: another reload would loop.
    if (controlled) return;
    await navigator.serviceWorker.ready;
    location.reload();
    await new Promise(() => {});
  })();
}
