const app = document.getElementById("app");

class AuthError extends Error {}

async function request(path, options = {}) {
  const response = await fetch(path, {
    credentials: "same-origin",
    ...options,
    headers: {
      ...(options.body ? { "Content-Type": "application/json" } : {}),
      ...(options.headers || {}),
    },
  });
  if (response.status === 401) throw new AuthError("unauthorized");
  if (!response.ok) {
    let message = response.statusText;
    try {
      const body = await response.json();
      if (body.error) message = body.error;
    } catch {}
    throw new Error(message);
  }
  if (response.status === 204) return null;
  return response.json();
}

const api = {
  me: () => request("/api/me"),
  login: (username, password) =>
    request("/api/login", { method: "POST", body: JSON.stringify({ username, password }) }),
  logout: () => request("/api/logout", { method: "POST" }),
  machines: () => request("/api/machines"),
  machine: (id) => request("/api/machines/" + encodeURIComponent(id)),
  processes: (id) => request("/api/machines/" + encodeURIComponent(id) + "/processes"),
};

function h(tag, attributes = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(attributes)) {
    if (value == null || value === false) continue;
    if (key === "class") node.className = value;
    else if (key.startsWith("on") && typeof value === "function") node.addEventListener(key.slice(2).toLowerCase(), value);
    else node.setAttribute(key, value === true ? "" : value);
  }
  for (const child of children.flat(Infinity)) {
    if (child == null || child === false) continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
  return node;
}

function render(node) {
  app.replaceChildren(node);
}

let session = false;
let pollTimer = null;
let pollGeneration = 0;

function stopPolling() {
  pollGeneration++;
  if (pollTimer !== null) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
}

function startPolling(refresh, interval = 5000) {
  stopPolling();
  const mine = pollGeneration;
  const tick = async () => {
    if (mine !== pollGeneration || document.hidden) return;
    try {
      await refresh();
    } catch (error) {
      if (error instanceof AuthError) {
        session = false;
        stopPolling();
        renderLogin("Session expired");
        return;
      }
      showError(error.message || String(error));
    }
  };
  tick();
  pollTimer = setInterval(tick, interval);
}

function showError(message) {
  const box = document.getElementById("error");
  if (!box) return;
  box.textContent = message;
  box.hidden = false;
}

function clearError() {
  const box = document.getElementById("error");
  if (box) box.hidden = true;
}

function errorBox() {
  return h("p", { class: "error", id: "error", hidden: true });
}

function fmtBytes(value) {
  if (!value) return "—";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let n = value;
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

function pct(used, total) {
  return total ? (used / total) * 100 : 0;
}

function fmtPct(value) {
  return `${(value ?? 0).toFixed(1)}%`;
}

function relTime(unix) {
  if (!unix) return "never";
  const seconds = Math.max(0, Date.now() / 1000 - unix);
  if (seconds < 60) return `${Math.floor(seconds)}s ago`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ago`;
  if (seconds < 86400) return `${Math.floor(seconds / 3600)}h ago`;
  return `${Math.floor(seconds / 86400)}d ago`;
}

function statusDot(online) {
  return h("span", { class: `dot ${online ? "on" : ""}`, title: online ? "online" : "offline" });
}

function badge(online) {
  return h("span", { class: `badge ${online ? "on" : ""}` }, online ? "online" : "offline");
}

function topbar() {
  return h(
    "header",
    { class: "topbar" },
    h("a", { class: "brand", href: "#/" }, "Roost"),
    h("button", { class: "ghost", onClick: signOut }, "Sign out"),
  );
}

async function signOut() {
  try {
    await api.logout();
  } catch {}
  session = false;
  stopPolling();
  history.replaceState(null, "", location.pathname);
  renderLogin();
}

function go(hash) {
  if (location.hash === hash) route();
  else location.hash = hash;
}

async function signIn(event) {
  event.preventDefault();
  const form = event.currentTarget;
  const username = form.elements.username.value.trim();
  const password = form.elements.password.value;
  try {
    await api.login(username, password);
    session = true;
    go("#/");
  } catch (error) {
    const box = document.getElementById("error");
    box.textContent = error instanceof AuthError ? "Invalid credentials" : error.message;
    box.hidden = false;
    form.elements.password.value = "";
    form.elements.password.focus();
  }
}

function renderLogin(message = "") {
  session = false;
  stopPolling();
  const form = h(
    "form",
    { class: "card login", onSubmit: signIn },
    h("h1", {}, "Roost"),
    h("p", { class: "muted" }, "Sign in to monitor your machines."),
    h(
      "label",
      {},
      "Username",
      h("input", { name: "username", autocomplete: "username", placeholder: "username", required: true, autofocus: true }),
    ),
    h(
      "label",
      {},
      "Password",
      h("input", { name: "password", type: "password", autocomplete: "current-password", placeholder: "password", required: true }),
    ),
    h("p", { class: "error", id: "error", hidden: !message }, message),
    h("button", { type: "submit", class: "primary" }, "Sign in"),
  );
  render(h("div", { class: "center" }, form));
}

function emptyState() {
  return h(
    "div",
    { class: "card empty" },
    h("p", {}, "No machines yet."),
    h("p", { class: "muted" }, "Create a machine token and start an agent on the host."),
    h("code", {}, `POST /api/machines {"name":"my-box"}`),
  );
}

function machineTable(machines) {
  const head = h(
    "div",
    { class: "row head" },
    h("span", {}, ""),
    h("span", {}, "Name"),
    h("span", {}, "Host"),
    h("span", {}, "OS"),
    h("span", { class: "num" }, "CPU"),
    h("span", { class: "num" }, "Mem"),
    h("span", { class: "num" }, "Disk"),
    h("span", { class: "num" }, "Last seen"),
  );
  const rows = machines.map((m) => {
    const met = m.metrics || {};
    const memPct = pct(met.mem_used, met.mem_total);
    const diskPct = pct(met.disk_used, met.disk_total);
    return h(
      "a",
      { class: "row", href: "#/m/" + encodeURIComponent(m.id) },
      statusDot(m.online),
      h("span", {}, m.name || m.hostname || m.id.slice(0, 8)),
      h("span", { class: "muted" }, m.hostname || "—"),
      h("span", { class: "muted" }, [m.os, m.arch].filter(Boolean).join("/") || "—"),
      h("span", { class: "num" }, met.cpu != null ? fmtPct(met.cpu) : "—"),
      h("span", { class: "num" }, met.mem_total ? fmtPct(memPct) : "—"),
      h("span", { class: "num" }, met.disk_total ? fmtPct(diskPct) : "—"),
      h("span", { class: "muted num" }, relTime(m.last_seen)),
    );
  });
  return h("div", { class: "table" }, head, ...rows);
}

function bar(percent) {
  const clamped = Math.max(0, Math.min(100, percent || 0));
  return h("div", { class: "bar" }, h("div", { class: "fill", style: `width:${clamped.toFixed(1)}%` }));
}

function card(title, value, ...rest) {
  return h("div", { class: "card" }, h("h2", {}, title), h("p", { class: "value" }, value), ...rest);
}

function sparkline(values) {
  const width = 640;
  const height = 100;
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", `0 0 ${width} ${height}`);
  svg.setAttribute("class", "spark");
  svg.setAttribute("preserveAspectRatio", "none");
  if (values.length < 2) {
    const text = document.createElementNS("http://www.w3.org/2000/svg", "text");
    text.setAttribute("x", width / 2);
    text.setAttribute("y", height / 2);
    text.setAttribute("text-anchor", "middle");
    text.setAttribute("class", "muted");
    text.textContent = "collecting…";
    svg.append(text);
    return svg;
  }
  const max = Math.max(20, ...values) * 1.1;
  const points = values
    .map((value, index) => {
      const x = (index / (values.length - 1)) * width;
      const y = height - (Math.min(Math.max(value, 0), max) / max) * height;
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(" ");
  const area = document.createElementNS("http://www.w3.org/2000/svg", "polygon");
  area.setAttribute("points", `0,${height} ${points} ${width},${height}`);
  area.setAttribute("class", "spark-area");
  svg.append(area);
  const line = document.createElementNS("http://www.w3.org/2000/svg", "polyline");
  line.setAttribute("points", points);
  line.setAttribute("class", "spark-line");
  svg.append(line);
  return svg;
}

function detail(m) {
  const met = m.metrics || {};
  const memPct = pct(met.mem_used, met.mem_total);
  const diskPct = pct(met.disk_used, met.disk_total);
  const cards = h(
    "div",
    { class: "grid" },
    card("Status", badge(m.online), h("p", { class: "muted" }, "last seen " + relTime(m.last_seen))),
    card("CPU", met.cpu != null ? fmtPct(met.cpu) : "—", h("p", { class: "muted" }, "current usage")),
    card(
      "Memory",
      met.mem_total ? `${fmtBytes(met.mem_used)} / ${fmtBytes(met.mem_total)}` : "—",
      bar(memPct),
      h("p", { class: "muted" }, fmtPct(memPct)),
    ),
    card(
      "Disk",
      met.disk_total ? `${fmtBytes(met.disk_used)} / ${fmtBytes(met.disk_total)}` : "—",
      bar(diskPct),
      h("p", { class: "muted" }, fmtPct(diskPct)),
    ),
    card("Host", m.hostname || "—", h("p", { class: "muted" }, `${m.os || "—"}/${m.arch || "—"}`)),
    card("Agent", m.version || "—", h("p", { class: "muted" }, "id " + (m.id || "").slice(0, 8))),
  );
  const ring = m.ring || [];
  const cpus = ring.map((sample) => sample.cpu ?? 0);
  const peak = Math.max(0, ...cpus);
  const spark = h(
    "div",
    { class: "card" },
    h("h2", {}, `CPU history · ${ring.length} samples · peak ${peak.toFixed(0)}%`),
    sparkline(cpus),
  );
  return h("div", {}, cards, spark);
}

let processState = { machineId: null, loading: false, error: null, items: null };

function processTable(items) {
  const head = h(
    "div",
    { class: "prow head" },
    h("span", {}, "PID"),
    h("span", {}, "Name"),
    h("span", { class: "num" }, "CPU"),
    h("span", { class: "num" }, "Mem"),
    h("span", {}, "User"),
  );
  const rows = items.map((p) =>
    h(
      "div",
      { class: "prow" },
      h("span", { class: "muted num" }, p.pid),
      h("span", { class: "truncate" }, p.name || "—"),
      h("span", { class: "num" }, `${(p.cpu || 0).toFixed(1)}%`),
      h("span", { class: "num" }, `${(p.mem || 0).toFixed(1)}%`),
      h("span", { class: "muted truncate" }, p.user || "—"),
    ),
  );
  return h("div", { class: "table ptable" }, head, ...rows);
}

function renderProcesses(box, id) {
  const state = processState;
  const button = h(
    "button",
    { onClick: () => loadProcesses(box, id), disabled: state.loading },
    state.loading ? "Loading…" : state.items ? "Refresh" : "Load processes",
  );
  let body;
  if (state.error) body = h("p", { class: "error" }, state.error);
  else if (state.loading) body = h("p", { class: "muted" }, "Collecting processes…");
  else if (state.items && state.items.length) body = processTable(state.items);
  else if (state.items) body = h("p", { class: "muted" }, "No processes returned.");
  else body = h("p", { class: "muted" }, "Fetched on demand to keep agents idle.");
  box.replaceChildren(
    h("div", { class: "card" }, h("div", { class: "section-head" }, h("h2", {}, "Processes"), button), body),
  );
}

async function loadProcesses(box, id) {
  processState.loading = true;
  processState.error = null;
  renderProcesses(box, id);
  try {
    processState.items = await api.processes(id);
  } catch (error) {
    processState.error = error.message;
  } finally {
    processState.loading = false;
    renderProcesses(box, id);
  }
}

function renderList() {
  const content = h("div", { id: "content" }, h("p", { class: "muted" }, "Loading…"));
  render(
    h(
      "div",
      {},
      topbar(),
      h(
        "main",
        { class: "page" },
        h("div", { class: "page-head" }, h("h1", {}, "Machines"), h("span", { class: "muted", id: "count" }, "")),
        errorBox(),
        content,
      ),
    ),
  );
  startPolling(async () => {
    const machines = await api.machines();
    clearError();
    const count = document.getElementById("count");
    if (count) count.textContent = `${machines.length} registered`;
    content.replaceChildren(machines.length ? machineTable(machines) : emptyState());
  });
}

function renderDetail(id) {
  if (processState.machineId !== id) {
    processState = { machineId: id, loading: false, error: null, items: null };
  }
  const title = h("h1", {}, "Machine");
  const content = h("div", { id: "content" }, h("p", { class: "muted" }, "Loading…"));
  const processes = h("div", { class: "processes" });
  render(
    h(
      "div",
      {},
      topbar(),
      h(
        "main",
        { class: "page" },
        h("a", { class: "back", href: "#/" }, "← Machines"),
        h("div", { class: "page-head" }, title),
        errorBox(),
        content,
        processes,
      ),
    ),
  );
  renderProcesses(processes, id);
  startPolling(async () => {
    const m = await api.machine(id);
    clearError();
    const name = m.name || m.hostname || m.id.slice(0, 8);
    title.replaceChildren(statusDot(m.online), h("span", { class: "title-name" }, name));
    content.replaceChildren(detail(m));
  });
}

async function route() {
  stopPolling();
  if (!session) {
    try {
      await api.me();
      session = true;
    } catch {
      renderLogin();
      return;
    }
  }
  const hash = location.hash || "#/";
  if (hash.startsWith("#/m/")) {
    renderDetail(decodeURIComponent(hash.slice(4)));
  } else {
    renderList();
  }
}

window.addEventListener("hashchange", route);
route();
