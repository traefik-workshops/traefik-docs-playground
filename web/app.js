import { checkJspi, createKernel, DEFAULT_WISP_SERVERS, MemoryFs } from "./gen/vendor/unkernel/web.mjs";
import { CACHE_NAME, download, loadClosure } from "./nix.js";
import { decodeShare, encodeShare } from "./share.js";

const SHELL = "/bin/sh";
const SHARE = "/share";
const PLAYGROUND = `${SHARE}/playground`;
const WORKSPACE = "/workspace";
const STATE = "/tmp/playground";
const PROFILE = `${SHARE}/profile`;

const MODES = {
  file: {
    label: "File",
    config: "traefik.yml",
    starting: "Starting whoami backends and Traefik…",
    help: "<code>traefik.yml</code> is the static configuration: Apply restarts Traefik when it changes. The other files are dynamic configuration, reloaded by the file provider.",
    motd: "Traefik runs with the file provider; /workspace is copied to /etc/traefik on Apply.",
  },
  docker: {
    label: "Docker",
    config: "compose.yml",
    network: true,
    starting: "Starting dockerd and the compose project…",
    help: "Apply runs <code>docker compose up -d</code> on <code>compose.yml</code>. The playground only adds its network driver.",
    motd: "docker and docker compose are configured; the project is /workspace/compose.yml.",
  },
  kubernetes: {
    label: "Kubernetes",
    config: "values.yaml",
    network: true,
    memoryMiB: 3072,
    starting: "Starting Kubernetes and installing Traefik with Helm…",
    help: "<code>values.yaml</code> holds the Helm values of the Traefik chart. Apply upgrades the release when they change, then runs <code>kubectl apply</code> on the other files.",
    motd: "kubectl and helm are configured; values.yaml is the Traefik chart's values, the rest are manifests.",
    canDelete: true,
  },
};

const $ = (id) => document.getElementById(id);
const ui = {
  status: $("status"),
  downloads: $("downloads"),
  apply: $("apply"),
  delete: $("delete"),
  share: $("share"),
  mode: $("mode"),
  example: $("example"),
  files: $("files"),
  configFiles: $("config-files"),
  modeHelp: $("mode-help"),
  tabs: $("tabs"),
  overlay: $("overlay"),
  overlayTitle: $("overlay-title"),
  overlayStep: $("overlay-step"),
  overlayProgress: $("overlay-progress"),
  overlayDetail: $("overlay-detail"),
  shareDialog: $("share-dialog"),
  shareUrl: $("share-url"),
  shareNote: $("share-note"),
};

const MB = (n) => `${(n / 1e6).toFixed(0)} MB`;

function setStatus(text, { error = false } = {}) {
  ui.status.textContent = text;
  document.querySelector(".statusbar").classList.toggle("error", error);
}

function setStep(text, value = null, detail = "") {
  ui.overlayStep.textContent = text;
  ui.overlayDetail.textContent = detail;
  if (value === null) {
    ui.overlayProgress.removeAttribute("value");
  } else {
    ui.overlayProgress.value = value;
  }
  setStatus(text);
}

// --- terminals --------------------------------------------------------------

const termTheme = { background: "#1e1e1e", foreground: "#cccccc" };

function createTerm(element, options = {}) {
  const term = new Terminal({
    fontFamily: 'Menlo, Monaco, "Courier New", monospace',
    fontSize: 12,
    theme: termTheme,
    scrollback: 5000,
    ...options,
  });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(element);
  const refit = () => fit.fit();
  new ResizeObserver(refit).observe(element);
  refit();
  return term;
}

const terminal = createTerm($("terminal"), { cursorBlink: true });
const output = createTerm($("output"), { disableStdin: true, convertEol: true });
const logs = createTerm($("logs"), { disableStdin: true, convertEol: true, fontSize: 11 });

for (const tab of document.querySelectorAll(".panel-tab")) {
  tab.addEventListener("click", () => showPanel(tab.dataset.panel));
}

function showPanel(name) {
  for (const tab of document.querySelectorAll(".panel-tab")) {
    tab.classList.toggle("active", tab.dataset.panel === name);
  }
  // visibility, not display: xterm measures its glyphs wrong in a hidden element.
  for (const body of document.querySelectorAll(".panel-body > .term")) {
    body.classList.toggle("inactive", body.dataset.panel !== name);
  }
  (name === "terminal" ? terminal : output).focus();
}

async function pipe(stream, term) {
  const reader = stream.getReader();
  for (;;) {
    const { value, done } = await reader.read();
    if (done) {
      return;
    }
    term.write(value);
  }
}

// --- state ------------------------------------------------------------------

const params = new URLSearchParams(location.search);
const shared = await decodeShare(location.hash).catch((err) => {
  console.warn("ignoring the shared workspace:", err);
  return null;
});
const modeName = MODES[shared?.mode] ? shared.mode : MODES[params.get("mode")] ? params.get("mode") : "kubernetes";
const mode = MODES[modeName];
let examples = {};
let exampleName = null;

// --- editor -----------------------------------------------------------------

const monacoReady = new Promise((resolve) => {
  window.MonacoEnvironment = {
    getWorkerUrl() {
      const base = new URL("gen/vendor/monaco/", location.href).href;
      const source = `self.MonacoEnvironment={baseUrl:${JSON.stringify(base)}};importScripts(${JSON.stringify(base + "vs/base/worker/workerMain.js")});`;
      return URL.createObjectURL(new Blob([source], { type: "text/javascript" }));
    },
  };
  require.config({ paths: { vs: "gen/vendor/monaco/vs" } });
  require(["vs/editor/editor.main"], () => resolve(window.monaco));
});

const workspace = new MemoryFs();
const editorState = { editor: null, models: new Map(), open: [], active: null };

function workspaceFiles() {
  return workspace
    .list("/")
    .filter((name) => workspace.stat(`/${name}`)?.type === "file")
    .sort();
}

function workspaceSnapshot() {
  return Object.fromEntries(workspaceFiles().map((name) => [name, workspace.readText(`/${name}`)]));
}

function fileItem(name) {
  const li = document.createElement("li");
  li.textContent = name;
  li.title = `${WORKSPACE}/${name}`;
  li.classList.toggle("active", name === editorState.active);
  li.addEventListener("click", () => openFile(name));
  return li;
}

function renderExplorer() {
  const files = workspaceFiles();
  const config = files.filter((name) => name === mode.config);
  const others = files.filter((name) => name !== mode.config);
  const placeholder = (text) => Object.assign(document.createElement("li"), { className: "empty", textContent: text });
  ui.configFiles.replaceChildren(...(config.length ? config.map(fileItem) : [placeholder(`no ${mode.config}`)]));
  ui.files.replaceChildren(...(others.length ? others.map(fileItem) : [placeholder("empty")]));
  ui.tabs.replaceChildren(
    ...editorState.open.map((name) => {
      const tab = document.createElement("div");
      tab.className = "tab";
      tab.textContent = name;
      tab.classList.toggle("active", name === editorState.active);
      tab.addEventListener("click", () => openFile(name));
      return tab;
    }),
  );
}

function modelFor(monaco, name) {
  let model = editorState.models.get(name);
  if (!model) {
    const language = name.endsWith(".json") ? "json" : "yaml";
    model = monaco.editor.createModel(
      workspace.readText(`/${name}`),
      language,
      monaco.Uri.parse(`file://${WORKSPACE}/${name}`),
    );
    let timer = 0;
    model.onDidChangeContent(() => {
      clearTimeout(timer);
      timer = setTimeout(() => workspace.writeFile(`/${name}`, model.getValue()), 150);
    });
    editorState.models.set(name, model);
  }
  return model;
}

async function openFile(name) {
  const monaco = await monacoReady;
  if (!editorState.open.includes(name)) {
    editorState.open.push(name);
  }
  editorState.active = name;
  editorState.editor.setModel(modelFor(monaco, name));
  renderExplorer();
}

// Keeps the editor in step with what the guest changes in /workspace (vi, cp,
// kubectl get -o yaml > …).
function syncFromGuest() {
  const files = workspaceFiles();
  for (const [name, model] of editorState.models) {
    if (!files.includes(name)) {
      model.dispose();
      editorState.models.delete(name);
      editorState.open = editorState.open.filter((n) => n !== name);
      continue;
    }
    const text = workspace.readText(`/${name}`);
    if (model.getValue() !== text) {
      model.setValue(text);
    }
  }
  if (editorState.active && !files.includes(editorState.active)) {
    editorState.active = null;
    editorState.editor.setModel(null);
    if (editorState.open.length > 0) {
      openFile(editorState.open[0]);
      return;
    }
  }
  renderExplorer();
}

let syncTimer = 0;
workspace.onChange(() => {
  clearTimeout(syncTimer);
  syncTimer = setTimeout(syncFromGuest, 200);
});

// --- examples ---------------------------------------------------------------

function motd(example) {
  const lines = ["", `  Traefik playground (${mode.label}): ${mode.motd}`, "  Edit the files on the left and press Apply, or use this terminal.", ""];
  if (example?.try) {
    lines.push("  Try:", ...example.try.trimEnd().split("\n").map((l) => `    ${l}`), "");
  }
  return lines.join("\n") + "\n";
}

async function loadWorkspace(files) {
  for (const file of workspaceFiles()) {
    workspace.rm(`/${file}`);
  }
  for (const [file, content] of Object.entries(files)) {
    workspace.writeFile(`/${file}`, content);
  }

  for (const model of editorState.models.values()) {
    model.dispose();
  }
  editorState.models.clear();
  editorState.open = [];
  editorState.active = null;
  const names = Object.keys(files).sort((a, b) => (a === mode.config ? -1 : b === mode.config ? 1 : a.localeCompare(b)));
  if (names.length > 0) {
    await openFile(names[0]);
  } else {
    renderExplorer();
  }
}

function setUrl(name) {
  const url = new URL(location.href);
  url.searchParams.set("mode", modeName);
  if (name) {
    url.searchParams.set("example", name);
  } else {
    url.searchParams.delete("example");
  }
  url.hash = "";
  history.replaceState(null, "", url);
}

async function loadExample(name, store) {
  exampleName = name;
  await loadWorkspace(examples[name].files);
  store?.writeFile("/motd", motd(examples[name]));
  setUrl(name);
}

function isPristine() {
  const example = examples[exampleName];
  if (!example) {
    return false;
  }
  const current = workspaceSnapshot();
  const keys = Object.keys(current);
  return keys.length === Object.keys(example.files).length && keys.every((k) => current[k] === example.files[k]);
}

// --- sharing ------------------------------------------------------------------

async function share() {
  const url = new URL(location.href);
  url.search = "";
  url.searchParams.set("mode", modeName);
  url.hash = await encodeShare({ mode: modeName, example: exampleName, files: workspaceSnapshot() });
  ui.shareUrl.value = url.href;
  ui.shareNote.textContent = `${(url.href.length / 1024).toFixed(1)} KiB link`;
  ui.shareDialog.showModal();
  ui.shareUrl.select();
}

$("share-copy").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(ui.shareUrl.value);
    ui.shareNote.textContent = "Copied to the clipboard";
  } catch {
    ui.shareUrl.select();
    ui.shareNote.textContent = "Select the link and copy it";
  }
});
$("share-close").addEventListener("click", () => ui.shareDialog.close());
ui.share.addEventListener("click", () => share());

ui.mode.value = modeName;
ui.mode.addEventListener("change", () => {
  const next = ui.mode.value;
  if (exampleName !== null && !isPristine() && !window.confirm(`Switching to ${MODES[next].label} restarts the playground and drops your changes. Share the workspace first to keep them. Switch?`)) {
    ui.mode.value = modeName;
    return;
  }
  const url = new URL(location.href);
  url.search = "";
  url.hash = "";
  url.searchParams.set("mode", next);
  location.assign(url);
});

// --- guest --------------------------------------------------------------------

function profile(closure) {
  const bins = closure.bin.map((dir) => `/nix/store/${dir}`).join(":");
  return [
    `export PATH="${bins}:/usr/local/bin:$PATH"`,
    `export PLAYGROUND=${PLAYGROUND} PLAYGROUND_STATE=${STATE} PLAYGROUND_WORKSPACE=${WORKSPACE} WS=${WORKSPACE}`,
    `[ -f ${PLAYGROUND}/${modeName}/profile.sh ] && . ${PLAYGROUND}/${modeName}/profile.sh`,
    `cd ${WORKSPACE} 2>/dev/null`,
    `case $- in *i*) cat ${SHARE}/motd 2>/dev/null ;; esac`,
    "",
  ].join("\n");
}

async function boot() {
  await window.isolated;
  const jspi = await checkJspi();
  if (!jspi.ok) {
    throw new Error(`this browser cannot run the guest (${jspi.why ?? "no JSPI"}); use a recent Chrome`);
  }
  ui.overlayTitle.textContent = `Booting the ${mode.label} playground`;
  ui.modeHelp.innerHTML = mode.help;
  ui.delete.hidden = !mode.canDelete;
  document.title = `Traefik Playground · ${mode.label}`;

  const [closure, examplesJson, playgroundFiles, imagesJson] = await Promise.all([
    fetch(`gen/closure-${modeName}.json`).then((r) => r.json()),
    fetch("gen/examples.json").then((r) => r.json()),
    fetch("gen/playground/files.json").then((r) => r.json()),
    fetch("gen/images.json").then((r) => r.json()),
  ]);
  const images = imagesJson[modeName] ?? [];
  examples = examplesJson[modeName];
  const names = Object.keys(examples).sort();
  ui.example.replaceChildren(...names.map((name) => new Option(name, name)));
  if (shared) {
    ui.example.prepend(new Option("shared workspace", ""));
  }

  const monaco = await monacoReady;
  editorState.editor = monaco.editor.create($("editor"), {
    theme: "vs-dark",
    automaticLayout: true,
    minimap: { enabled: false },
    fontSize: 13,
    scrollBeyondLastLine: false,
  });
  editorState.editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => runApply("apply"));

  let firstMotd;
  if (shared) {
    ui.example.value = "";
    await loadWorkspace(shared.files);
    firstMotd = motd(examples[shared.example]);
  } else {
    const requested = params.get("example");
    const name = examples[requested] ? requested : names[0];
    ui.example.value = name;
    await loadExample(name, null);
    firstMotd = motd(examples[name]);
  }

  const cpus = crossOriginIsolated
    ? Math.max(1, Math.min(4, Math.floor((navigator.hardwareConcurrency || 2) / 2)))
    : 1;
  const kernelReady = createKernel({
    kernel: new URL("gen/vendor/unkernel/unkernel.wasm", location.href).href,
    memoryMiB: mode.memoryMiB ?? 2048,
    memoryFallbackMiB: [2048, 1024].filter((m) => m < (mode.memoryMiB ?? 2048)),
    cpus,
    worker: crossOriginIsolated === true,
    net: mode.network ? { kind: "net", backend: { kind: "wisp", servers: [...DEFAULT_WISP_SERVERS] } } : undefined,
    log: (msg) => console.debug("[unkernel]", msg),
  });

  const store = new MemoryFs();
  const started = performance.now();
  setStep(`Downloading the ${mode.label} playground's packages`, 0);
  const totals = await loadClosure(closure, store, (p) => {
    const done = p.downloaded + p.cached;
    ui.overlayProgress.value = done / p.total;
    ui.overlayDetail.textContent = `${MB(done)} / ${MB(p.total)} · ${p.unpacked}/${p.paths} store paths unpacked${p.cached ? ` · ${MB(p.cached)} from the browser cache` : ""}`;
  });
  console.info(`closure ready in ${Math.round(performance.now() - started)} ms`, totals);

  if (images.length > 0) {
    const imageTotal = images.reduce((n, img) => n + img.fileSize, 0);
    let imageDone = 0;
    setStep("Downloading the container images", 0);
    const cache = await caches.open(CACHE_NAME);
    await Promise.all(
      images.map(async (img) => {
        const bytes = await download(cache, img, (n, fromCache) => {
          totals[fromCache ? "cached" : "downloaded"] += n;
          imageDone += n;
          ui.overlayProgress.value = imageDone / imageTotal;
          ui.overlayDetail.textContent = `${MB(imageDone)} / ${MB(imageTotal)} · ${images.map((i) => i.ref.split("/").pop()).join(", ")}`;
        });
        store.writeFile(`/playground/images/${img.basename}`, new Uint8Array(bytes));
      }),
    );
  }
  ui.downloads.textContent = totals.downloaded
    ? `Downloaded ${MB(totals.downloaded)} (kept for the next visit)`
    : `All ${MB(totals.cached)} from the browser cache`;

  await Promise.all(
    playgroundFiles[modeName].map(async (file) => {
      const res = await fetch(`gen/playground/${file}`);
      if (!res.ok) {
        throw new Error(`gen/playground/${file}: HTTP ${res.status}`);
      }
      const executable = file.endsWith(".sh") || file.endsWith("/pgnet");
      store.writeFile(`/playground/${file}`, new Uint8Array(await res.arrayBuffer()), { mode: executable ? 0o755 : 0o644 });
    }),
  );
  store.writeFile("/profile", profile(closure));
  store.writeFile("/motd", firstMotd);

  setStep("Booting the Linux guest", null);
  const kernel = await kernelReady;
  await kernel.mount(SHARE, store, { readOnly: true, requestTimeout: 0 });
  await kernel.mount(WORKSPACE, workspace);
  const linked = await kernel.exec(SHELL, ["-c", `ln -sfn ${SHARE}/nix /nix`]);
  if (linked.exitCode !== 0) {
    throw new Error(`linking /nix: ${linked.stderr}`);
  }

  ui.overlay.hidden = true;
  setStatus(mode.starting);
  showPanel("output");
  startLogs(kernel);
  startTerminal(kernel);
  const ok = await runScript(kernel, `${PLAYGROUND}/${modeName}/up.sh`);
  if (!ok) {
    setStatus("The playground did not start; see the Output panel", { error: true });
    return;
  }

  wireActions(kernel, store);

  setStatus(`${mode.label} playground ready in ${Math.round((performance.now() - started) / 1000)} s · ${cpus} CPU${cpus > 1 ? "s" : ""}`);
  showPanel("terminal");
}

// runScript runs a playground script on a PTY that writes to the Output panel.
async function runScript(kernel, script, args = []) {
  const pty = await kernel.spawn(SHELL, ["-c", `. ${PROFILE} >/dev/null 2>&1; exec sh ${script} "$@"`, "sh", ...args], {
    cols: output.cols,
    rows: output.rows,
  });
  const piped = pipe(pty.output, output);
  const ended = await pty.ended;
  await piped.catch(() => {});
  return ended.type === "exit" && ended.code === 0;
}

async function startLogs(kernel) {
  const tail = await kernel.spawn(SHELL, ["-c", `. ${PROFILE} >/dev/null 2>&1; exec sh ${PLAYGROUND}/${modeName}/logs.sh`], {
    cols: logs.cols,
    rows: logs.rows,
  });
  logs.onResize(({ cols, rows }) => tail.resize(cols, rows));
  pipe(tail.output, logs);
}

async function startTerminal(kernel) {
  for (;;) {
    const pty = await kernel.spawn(SHELL, [], {
      cols: terminal.cols,
      rows: terminal.rows,
      env: { ENV: PROFILE },
    });
    const input = terminal.onData((data) => pty.write(data).catch(() => {}));
    const resize = terminal.onResize(({ cols, rows }) => pty.resize(cols, rows));
    await pipe(pty.output, terminal).catch(() => {});
    input.dispose();
    resize.dispose();
    terminal.write("\r\n[shell exited, starting a new one]\r\n");
  }
}

let runApply = () => {};

function wireActions(kernel, store) {
  let busy = false;
  runApply = async (verb) => {
    if (busy) {
      return;
    }
    busy = true;
    ui.apply.disabled = ui.delete.disabled = true;
    showPanel("output");
    output.writeln(`\r\n\x1b[1;36m▶ ${verb === "delete" ? "Delete" : "Apply"}\x1b[0m  \x1b[2m(${workspaceFiles().join(", ")})\x1b[0m`);
    setStatus(`${verb === "delete" ? "Deleting" : "Applying"}…`);
    const ok = await runScript(kernel, `${PLAYGROUND}/${modeName}/apply.sh`, verb === "delete" ? ["delete"] : []);
    setStatus(ok ? `${verb === "delete" ? "Delete" : "Apply"}: done` : `${verb === "delete" ? "Delete" : "Apply"} failed; see the Output panel`, { error: !ok });
    ui.apply.disabled = ui.delete.disabled = false;
    busy = false;
  };

  ui.apply.disabled = ui.delete.disabled = false;
  ui.apply.addEventListener("click", () => runApply("apply"));
  ui.delete.addEventListener("click", () => runApply("delete"));
  ui.example.addEventListener("change", async () => {
    if (!ui.example.value) {
      return;
    }
    await loadExample(ui.example.value, store);
    runApply("apply");
  });
}

boot().catch((err) => {
  console.error(err);
  ui.overlay.hidden = false;
  setStep(`Failed: ${err.message ?? err}`, 0);
  setStatus(`Failed: ${err.message ?? err}`, { error: true });
});
