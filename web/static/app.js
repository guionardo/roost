const app = document.getElementById("app");

class AuthError extends Error {}
class MaintenanceError extends Error {}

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
    if (response.status === 503 && message === "maintenance mode") throw new MaintenanceError(message);
    throw new Error(message);
  }
  if (response.status === 204) return null;
  return response.json();
}

const api = {
  health: () => request("/healthz"),
  server: () => request("/api/server"),
  authConfig: () => request("/api/auth/config"),
  me: () => request("/api/me"),
  maintenance: (enabled) => request("/api/maintenance", { method: "POST", body: JSON.stringify({ enabled }) }),
  login: (username, password) =>
    request("/api/login", { method: "POST", body: JSON.stringify({ username, password }) }),
  logout: () => request("/api/logout", { method: "POST" }),
  changePassword: (current, next) =>
    request("/api/password", { method: "POST", body: JSON.stringify({ current_password: current, new_password: next }) }),
  machines: () => request("/api/machines"),
  machine: (id) => request("/api/machines/" + encodeURIComponent(id)),
  processes: (id, params = {}) => {
    const query = new URLSearchParams();
    if (params.q) query.set("q", params.q);
    if (params.offset) query.set("offset", String(params.offset));
    if (params.limit) query.set("limit", String(params.limit));
    const suffix = query.toString() ? "?" + query.toString() : "";
    return request("/api/machines/" + encodeURIComponent(id) + "/processes" + suffix);
  },
  logs: (id, maxBytes = 64 * 1024) =>
    request("/api/machines/" + encodeURIComponent(id) + "/logs?max_bytes=" + maxBytes),
  createMachine: (name) => request("/api/machines", { method: "POST", body: JSON.stringify({ name }) }),
  deleteMachine: (id) => request("/api/machines/" + encodeURIComponent(id), { method: "DELETE" }),
  regenerateToken: (id) => request("/api/machines/" + encodeURIComponent(id) + "/token", { method: "POST" }),
  setTerminalAllowed: (id, allowed) =>
    request("/api/machines/" + encodeURIComponent(id), {
      method: "PATCH",
      body: JSON.stringify({ terminal_allowed: allowed }),
    }),
  closeTerminalSession: (id, token) =>
    request("/api/machines/" + encodeURIComponent(id) + "/terminal/close", {
      method: "POST",
      body: JSON.stringify({ token }),
    }),
  checkUpdate: (id) => request("/api/machines/" + encodeURIComponent(id) + "/update", { method: "POST" }),
  checkAllUpdates: () => request("/api/agents/update", { method: "POST" }),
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
let serverVersion = "";
let authConfig = { mode: "local" };
let authMode = "local";
let providerName = "SSO";
let currentUser = null;
let pollTimer = null;
let pollGeneration = 0;
let liveSocket = null;
let liveRefresh = null;
let liveTimer = null;
let liveReconnect = null;

function canManageMachines() {
  return currentUser?.role === "operator" || currentUser?.role === "admin";
}

function isAdmin() {
  return currentUser?.role === "admin";
}

function applyAuthConfig(config) {
  if (!config) return;
  authConfig = config;
  authMode = config.mode || "local";
  providerName = config.provider || "SSO";
}

async function loadCurrentUser() {
  const me = await api.me();
  currentUser = me;
  if (me.mode) {
    authMode = me.mode;
    authConfig.mode = me.mode;
  }
  return me;
}

function stopPolling() {
  pollGeneration++;
  if (pollTimer !== null) {
    clearInterval(pollTimer);
    pollTimer = null;
  }
  liveRefresh = null;
  if (liveTimer !== null) {
    clearTimeout(liveTimer);
    liveTimer = null;
  }
}

function connectLive() {
  if (!session || liveSocket) return;
  if (liveReconnect !== null) {
    clearTimeout(liveReconnect);
    liveReconnect = null;
  }
  const scheme = location.protocol === "https:" ? "wss" : "ws";
  const ws = new WebSocket(`${scheme}://${location.host}/api/ws`);
  liveSocket = ws;
  ws.onmessage = (event) => {
    try {
      if (JSON.parse(event.data).type === "refresh") requestLiveRefresh();
    } catch {}
  };
  ws.onerror = () => {
    try {
      ws.close();
    } catch {}
  };
  ws.onclose = () => {
    if (liveSocket === ws) liveSocket = null;
    if (!session) return;
    if (liveReconnect !== null) clearTimeout(liveReconnect);
    liveReconnect = setTimeout(() => {
      liveReconnect = null;
      connectLive();
    }, 3000);
  };
}

function disconnectLive() {
  if (liveReconnect !== null) {
    clearTimeout(liveReconnect);
    liveReconnect = null;
  }
  if (liveSocket) {
    liveSocket.onclose = null;
    try {
      liveSocket.close();
    } catch {}
    liveSocket = null;
  }
}

function requestLiveRefresh() {
  if (!liveRefresh || document.hidden) return;
  if (liveTimer !== null) clearTimeout(liveTimer);
  liveTimer = setTimeout(() => {
    liveTimer = null;
    if (liveRefresh) liveRefresh();
  }, 250);
}

function startPolling(refresh, interval = 15000) {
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
      if (error instanceof MaintenanceError) {
        renderMaintenance();
        return;
      }
      showError(error.message || String(error));
    }
  };
  liveRefresh = tick;
  tick();
  pollTimer = setInterval(tick, interval);
  connectLive();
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

function fmtUptime(seconds) {
  if (!seconds || seconds < 0) return "—";
  const days = Math.floor(seconds / 86400);
  const hours = Math.floor((seconds % 86400) / 3600);
  const minutes = Math.floor((seconds % 3600) / 60);
  if (days > 0) return `${days}d ${hours}h`;
  if (hours > 0) return `${hours}h ${minutes}m`;
  if (minutes > 0) return `${minutes}m`;
  return `${Math.floor(seconds)}s`;
}

function statusDot(online) {
  return h("span", { class: `dot ${online ? "on" : ""}`, title: online ? "online" : "offline" });
}

function badge(online) {
  return h("span", { class: `badge ${online ? "on" : ""}` }, online ? "online" : "offline");
}

const ACTIVITY_IDLE_SECONDS = 300;
function activityOf(m) {
  const idle = m && m.online && m.metrics ? m.metrics.idle_seconds : null;
  if (idle == null || idle < 0) return { state: "unknown", detail: "no activity data" };
  return {
    state: idle < ACTIVITY_IDLE_SECONDS ? "active" : "inactive",
    detail: `idle ${fmtUptime(idle)}`,
  };
}
function activityBadge(m) {
  const a = activityOf(m);
  return h("span", { class: `badge activity ${a.state}`, title: a.detail }, a.state);
}

function updateHint(m) {
  const u = m && m.update;
  if (u && u.status === "failed") {
    return { label: "failed", cls: "danger", title: `update failed: ${u.error || "unknown error"}` };
  }
  if (u && u.status === "updating") {
    return { label: "updating", cls: "warn", title: `updating to ${u.target || "?"}` };
  }
  if (m && m.update_available && m.latest_version) {
    return { label: "update", cls: "warn", title: `latest ${m.latest_version} (update available)` };
  }
  return null;
}

function topbar() {
  const actions = h("div", { class: "actions" });
  if (currentUser) {
    actions.append(h("span", { class: "muted user-label", title: currentUser.name || currentUser.username }, `${currentUser.username} (${currentUser.role})`));
  }
  if (currentUser?.maintenance) {
    actions.append(h("span", { class: "badge maintenance" }, "maintenance"));
  }
  if (isAdmin()) {
    actions.append(
      h(
        "button",
        { class: currentUser.maintenance ? "warning" : "ghost", onClick: toggleMaintenance },
        currentUser.maintenance ? "Disable maintenance" : "Enable maintenance",
      ),
    );
  }
  if (authMode !== "oidc") {
    actions.append(h("button", { class: "ghost", onClick: openPassword }, "Password"));
  }
  actions.append(h("button", { class: "ghost", onClick: signOut }, "Sign out"));
  return h(
    "header",
    { class: "topbar", id: "topbar" },
    h(
      "a",
      { class: "brand", href: "#/" },
      "Roost",
      serverVersion ? h("span", { class: "brand-version" }, " " + serverVersion) : null,
    ),
    actions,
  );
}

function maintenanceBanner() {
  return h(
    "p",
    { class: "notice maintenance-banner", id: "maintenance-banner", role: "status", hidden: !currentUser?.maintenance },
    "Maintenance mode is active. Only administrators can access Roost.",
  );
}

function refreshMaintenanceUI() {
  const old = document.getElementById("topbar");
  if (old) old.replaceWith(topbar());
  const banner = document.getElementById("maintenance-banner");
  if (banner) banner.hidden = !currentUser?.maintenance;
}

async function toggleMaintenance() {
  if (!isAdmin()) return;
  try {
    const result = await api.maintenance(!currentUser.maintenance);
    currentUser.maintenance = Boolean(result.maintenance);
    authConfig.maintenance = currentUser.maintenance;
    refreshMaintenanceUI();
  } catch (error) {
    if (error instanceof MaintenanceError) return;
    alert(error.message);
  }
}

function renderMaintenance() {
  session = false;
  stopPolling();
  disconnectLive();
  closeTerminal();
  render(
    h(
      "div",
      { class: "center" },
      h(
        "div",
        { class: "card login" },
        h("h1", {}, "Roost"),
        h("p", { class: "notice" }, "Maintenance mode is active. Roost is temporarily unavailable; please try again later."),
        h("button", { class: "primary", onClick: () => route() }, "Retry"),
        h("button", { class: "ghost", onClick: signOut }, "Sign out"),
      ),
    ),
  );
}

async function signOut() {
  try {
    await api.logout();
  } catch {}
  session = false;
  currentUser = null;
  stopPolling();
  disconnectLive();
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
    await loadCurrentUser();
    go("#/");
  } catch (error) {
    const box = document.getElementById("error");
    box.textContent = error instanceof AuthError ? "Invalid credentials" : error.message;
    box.hidden = false;
    form.elements.password.value = "";
    form.elements.password.focus();
  }
}

async function renderLogin(message = "") {
  session = false;
  currentUser = null;
  stopPolling();
  disconnectLive();
  closeTerminal();
  try {
    applyAuthConfig(await api.authConfig());
  } catch {}
  const maintenance =
    Boolean(authConfig.maintenance) || new URLSearchParams(location.search).get("maintenance") === "1";
  const intro = [
    h("h1", {}, "Roost"),
    h("p", { class: "muted" }, "Sign in to monitor your machines."),
  ];
  if (maintenance) {
    intro.push(h("p", { class: "notice", role: "status" }, "Maintenance mode is active. Only administrators can sign in."));
  }
  let login;
  if (authMode === "oidc") {
    login = h(
      "div",
      { class: "card login" },
      ...intro,
      h("a", { class: "primary", href: "/auth/login" }, `Sign in with ${providerName}`),
      h("p", { class: "error", id: "error", hidden: !message }, message),
    );
  } else {
    login = h(
      "form",
      { class: "card login", onSubmit: signIn },
      ...intro,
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
  }
  render(h("div", { class: "center" }, login));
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
    h("span", {}, "Agent"),
    h("span", { class: "num" }, "CPU"),
    h("span", { class: "num" }, "Mem"),
    h("span", { class: "num" }, "Disk"),
    h("span", { class: "num" }, "Last seen"),
    h("span", {}, "Activity"),
  );
  const rows = machines.map((m) => {
    const met = m.metrics || {};
    const memPct = pct(met.mem_used, met.mem_total);
    const diskPct = pct(met.disk_used, met.disk_total);
    const hint = updateHint(m);
    return h(
      "a",
      { class: "row", href: "#/m/" + encodeURIComponent(m.id) },
      statusDot(m.online),
      h("span", { class: "truncate" }, m.name || m.hostname || m.id.slice(0, 8)),
      h("span", { class: "muted truncate" }, m.hostname || "—"),
      h("span", { class: "muted truncate" }, [m.os, m.arch].filter(Boolean).join("/") || "—"),
      h(
        "span",
        { class: "agent-cell", title: hint ? hint.title : "" },
        h("span", { class: "truncate" }, m.version || "—"),
        hint ? h("span", { class: `badge ${hint.cls} tiny` }, hint.label) : null,
      ),
      h("span", { class: "num" }, met.cpu != null ? fmtPct(met.cpu) : "—"),
      h("span", { class: "num" }, met.mem_total ? fmtPct(memPct) : "—"),
      h("span", { class: "num" }, met.disk_total ? fmtPct(diskPct) : "—"),
      h("span", { class: "muted num" }, relTime(m.last_seen)),
      h("span", {}, activityBadge(m)),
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

function disksOf(met) {
  if (Array.isArray(met.disks) && met.disks.length) return met.disks;
  if (met.disk_total) {
    const used = met.disk_used || 0;
    return [{ mount: "/", device: "", fstype: "", used, free: Math.max(0, met.disk_total - used), total: met.disk_total }];
  }
  return [];
}

function fmtDiskBytes(value) {
  return value === 0 ? "0 B" : fmtBytes(value);
}

function storageTable(disks) {
  if (!disks.length) return null;
  const head = h(
    "div",
    { class: "diskrow head" },
    h("span", {}, "Mount"),
    h("span", {}, "Device"),
    h("span", { class: "num" }, "Used / Total"),
    h("span", { class: "num" }, "Free"),
    h("span", {}, "Usage"),
  );
  const rows = disks.map((d) =>
    h(
      "div",
      { class: "diskrow" },
      h("span", { class: "truncate" }, d.mount || "—"),
      h("span", { class: "muted truncate" }, [d.device, d.fstype].filter(Boolean).join(" · ") || "—"),
      h("span", { class: "num" }, `${fmtDiskBytes(d.used || 0)} / ${fmtDiskBytes(d.total || 0)}`),
      h("span", { class: "num" }, fmtDiskBytes(d.free || 0)),
      bar(pct(d.used || 0, d.total || 0)),
    ),
  );
  return h(
    "div",
    { class: "card storage" },
    h("h2", {}, `Mounted filesystems · ${disks.length}`),
    h("div", { class: "disk-table" }, head, ...rows),
  );
}

function smartCard(smart) {
  const body = [];
  if (!smart) {
    body.push(h("p", { class: "muted" }, "SMART status not collected yet"));
  } else {
    if (smart.state !== "ok" || smart.message || smart.remedy) {
      body.push(
        h(
          "div",
          { class: "notice smart-callout", role: "status" },
          smart.message ? h("p", {}, smart.message) : null,
          smart.remedy ? h("p", { class: "muted" }, "Fix: " + smart.remedy) : null,
        ),
      );
    }
    const drives = Array.isArray(smart.drives) ? smart.drives : [];
    if (drives.length) {
      const head = h(
        "div",
        { class: "smartrow head" },
        h("span", {}, "Device"),
        h("span", {}, "Model"),
        h("span", {}, "Health"),
        h("span", { class: "num" }, "Temp"),
        h("span", { class: "num" }, "Wear"),
        h("span", { class: "num" }, "Reallocated"),
      );
      const rows = drives.map((d) => {
        const health = d.health || "unknown";
        const badgeClass = health === "passed" ? "badge on" : health === "failed" ? "badge danger" : "badge";
        const title = [d.error, d.remedy].filter(Boolean).join(" — ");
        return h(
          "div",
          { class: "smartrow", title: title || null },
          h("span", { class: "truncate" }, d.device || "—"),
          h("span", { class: "muted truncate" }, d.model || "—"),
          h("span", {}, h("span", { class: badgeClass, title: title || null }, health)),
          h("span", { class: "num" }, d.temperature_c == null ? "—" : `${Number(d.temperature_c.toFixed(1))} °C`),
          h("span", { class: "num" }, d.wear_percent == null ? "—" : `${Number(d.wear_percent.toFixed(1))}%`),
          h("span", { class: "num" }, d.reallocated_sectors == null ? "—" : String(d.reallocated_sectors)),
        );
      });
      body.push(h("div", { class: "smart-table" }, head, ...rows));
    } else if (smart.state === "ok") {
      body.push(h("p", { class: "muted" }, smart.message || "No SMART drives reported"));
    }
  }
  return h("div", { class: "card storage smart" }, h("h2", {}, "SMART drives"), ...body);
}

function agentCardDetails(m) {
  const lines = [h("p", { class: "muted" }, "id " + (m.id || "").slice(0, 8))];
  const u = m.update;
  if (u) {
    const target = u.target ? ` → ${u.target}` : "";
    const when = u.at ? ` (${relTime(u.at)})` : "";
    lines.push(h("p", { class: u.status === "failed" ? "error" : "muted" }, `update ${u.status}${target}${when}`));
    if (u.error) lines.push(h("p", { class: "error" }, u.error));
  }
  if (m.update_available && m.latest_version) {
    lines.push(h("p", { class: "error" }, `latest ${m.latest_version} (update available)`));
  }
  return lines;
}

function detail(m) {
  const met = m.metrics || {};
  const memPct = pct(met.mem_used, met.mem_total);
  const disks = disksOf(met);
  const primary = disks.find((d) => d.mount === "/" || /^[A-Za-z]:[\\/]?$/.test(d.mount)) || disks[0];
  const primaryPct = pct(primary?.used, primary?.total);
  const cards = h(
    "div",
    { class: "grid" },
    card(
      "Status",
      badge(m.online),
      h("p", { class: "muted" }, "last seen " + relTime(m.last_seen)),
      h("p", { class: "muted" }, "host up " + fmtUptime(met.uptime_seconds)),
      h("p", { class: "muted" }, "agent up " + fmtUptime(met.agent_uptime_seconds)),
    ),
    card("Activity", activityBadge(m), h("p", { class: "muted" }, activityOf(m).detail)),
    card("CPU", met.cpu != null ? fmtPct(met.cpu) : "—", h("p", { class: "muted" }, "current usage")),
    card(
      "Memory",
      met.mem_total ? `${fmtBytes(met.mem_used)} / ${fmtBytes(met.mem_total)}` : "—",
      bar(memPct),
      h("p", { class: "muted" }, fmtPct(memPct)),
    ),
    card(
      "Storage",
      disks.length ? `${disks.length} mounted` : "—",
      disks.length ? bar(primaryPct) : null,
      h(
        "p",
        { class: "muted" },
        primary ? `${fmtDiskBytes(primary.free)} free of ${fmtDiskBytes(primary.total)} on ${primary.mount}` : "no data",
      ),
    ),
    card("Host", m.hostname || "—", h("p", { class: "muted" }, `${m.os || "—"}/${m.arch || "—"}`)),
    card("Agent", m.version || "—", ...agentCardDetails(m)),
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
  return h("div", {}, cards, storageTable(disks), smartCard(met.smart), spark);
}

let processState = {
  machineId: null,
  loading: false,
  error: null,
  items: null,
  query: "",
  loadedQuery: "",
  pageSize: 50,
  hasMore: false,
};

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
  const dirty = state.query.trim() !== state.loadedQuery;
  const search = h("input", {
    type: "search",
    class: "process-search",
    placeholder: "filter name, user or PID",
    value: state.query,
    onInput: (event) => {
      state.query = event.target.value;
    },
    onKeyDown: (event) => {
      if (event.key === "Enter") {
        event.preventDefault();
        loadProcesses(box, id, false);
      }
    },
  });
  const button = h(
    "button",
    { onClick: () => loadProcesses(box, id, false), disabled: state.loading },
    state.loading ? "Loading…" : dirty ? "Search" : state.items ? "Refresh" : "Load processes",
  );

  let body;
  if (state.error) {
    body = h("p", { class: "error" }, state.error);
  } else if (state.items && state.items.length) {
    const more =
      state.hasMore && !dirty
        ? h(
            "div",
            { class: "actions process-more" },
            h("button", { onClick: () => loadProcesses(box, id, true), disabled: state.loading }, "Load more"),
          )
        : null;
    body = h(
      "div",
      {},
      processTable(state.items),
      h(
        "p",
        { class: "muted" },
        `${state.items.length} shown${state.hasMore && !dirty ? " · more available" : " · end of list"}`,
      ),
      more,
    );
  } else if (state.items) {
    body = h("p", { class: "muted" }, state.loadedQuery ? "No processes match." : "No processes returned.");
  } else if (state.loading) {
    body = h("p", { class: "muted" }, "Collecting processes…");
  } else {
    body = h("p", { class: "muted" }, "Fetched on demand to keep agents idle.");
  }

  box.replaceChildren(
    h(
      "div",
      { class: "card" },
      h("div", { class: "section-head" }, h("h2", {}, "Processes"), h("div", { class: "actions" }, search, button)),
      body,
    ),
  );
}

async function loadProcesses(box, id, append = false) {
  const state = processState;
  const query = append ? state.loadedQuery : state.query.trim();
  const offset = append && state.items ? state.items.length : 0;
  state.loading = true;
  state.error = null;
  renderProcesses(box, id);
  try {
    const page = await api.processes(id, { q: query, offset, limit: state.pageSize });
    if (append && state.items) {
      state.items = state.items.concat(page);
    } else {
      state.items = page;
      state.loadedQuery = query;
    }
    state.hasMore = page.length === state.pageSize;
  } catch (error) {
    state.error = error.message;
  } finally {
    state.loading = false;
    renderProcesses(box, id);
  }
}

let logState = { machineId: null, loading: false, error: null, chunk: null };

function fmtLogTime(value) {
  if (!value) return "—";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return date.toLocaleString(undefined, {
    year: "2-digit",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  });
}

function parseLogLines(content) {
  return (content || "")
    .split("\n")
    .filter((line) => line.trim())
    .map((line) => {
      try {
        const entry = JSON.parse(line);
        const details = Object.entries(entry)
          .filter(([key]) => !["time", "level", "msg"].includes(key))
          .map(([key, value]) => `${key}=${typeof value === "string" ? value : JSON.stringify(value)}`)
          .join(" · ");
        return {
          time: entry.time || "",
          level: String(entry.level || "INFO").toUpperCase(),
          message: entry.msg || "",
          details,
        };
      } catch {
        return { time: "", level: "", message: line, details: "" };
      }
    });
}

function renderLogs(box, id) {
  const state = logState;
  const button = h(
    "button",
    { onClick: () => loadLogs(box, id), disabled: state.loading },
    state.loading ? "Loading…" : state.chunk ? "Refresh" : "Load logs",
  );
  let body;
  if (state.error) {
    body = h("p", { class: "error" }, state.error);
  } else if (state.loading) {
    body = h("p", { class: "muted" }, "Reading agent log…");
  } else if (state.chunk) {
    const rows = parseLogLines(state.chunk.content);
    body = h(
      "div",
      {},
      rows.length
        ? h(
            "div",
            { class: "log-table" },
            h(
              "table",
              {},
              h(
                "thead",
                {},
                h(
                  "tr",
                  {},
                  h("th", {}, "Time"),
                  h("th", {}, "Level"),
                  h("th", {}, "Message"),
                  h("th", {}, "Details"),
                ),
              ),
              h(
                "tbody",
                {},
                ...rows.map((row) =>
                  h(
                    "tr",
                    {},
                    h("td", { class: "time" }, fmtLogTime(row.time)),
                    h("td", { class: `level level-${row.level.toLowerCase()}` }, row.level || "—"),
                    h("td", { class: "message" }, row.message || "—"),
                    h("td", { class: "details" }, row.details || "—"),
                  ),
                ),
              ),
            ),
          )
        : h("p", { class: "muted" }, "No log entries yet."),
      h(
        "p",
        { class: "muted" },
        `${state.chunk.size ?? 0} bytes${state.chunk.truncated ? " · showing the requested tail" : ""}`,
      ),
    );
  } else {
    body = h("p", { class: "muted" }, "Fetched on demand from the agent.");
  }
  box.replaceChildren(
    h(
      "div",
      { class: "card" },
      h("div", { class: "section-head" }, h("h2", {}, "Agent log"), button),
      body,
    ),
  );
}

async function loadLogs(box, id) {
  logState.loading = true;
  logState.error = null;
  renderLogs(box, id);
  try {
    logState.chunk = await api.logs(id);
  } catch (error) {
    logState.error = error.message;
  } finally {
    logState.loading = false;
    renderLogs(box, id);
  }
}

function commandBlock(label, command) {
  return h(
    "div",
    { class: "command" },
    h(
      "div",
      { class: "command-head" },
      h("span", { class: "muted" }, label),
      h(
        "button",
        {
          class: "ghost",
          onClick: async () => {
            try {
              await navigator.clipboard.writeText(command);
            } catch {}
          },
        },
        "Copy",
      ),
    ),
    h("code", { class: "token" }, command),
  );
}

function showToken(name, token) {
  const origin = location.origin;
  const isLocal = ["localhost", "127.0.0.1", "::1"].includes(location.hostname);
  const shell = `curl -fsSL ${origin}/download/install-agent.sh | sudo sh -s -- --server ${origin} --token ${token}`;
  const mac = `curl -fsSL ${origin}/download/install-agent.sh | sh -s -- --server ${origin} --token ${token}`;
  const win = `irm ${origin}/download/install-agent.ps1 -OutFile $env:TEMP\\install-agent.ps1; & $env:TEMP\\install-agent.ps1 -Server ${origin} -Token ${token}`;
  const modal = h(
    "div",
    { class: "modal" },
    h(
      "div",
      { class: "modal-panel narrow" },
      h(
        "div",
        { class: "modal-head" },
        h("strong", {}, `Token for ${name}`),
        h("button", { class: "ghost", onClick: () => modal.remove() }, "Close"),
      ),
      h(
        "div",
        { class: "modal-body form" },
        h("p", { class: "muted" }, "Copy this token now. It is shown only once."),
        h("h2", {}, "Machine token"),
        h("code", { class: "token" }, token),
        h(
          "button",
          {
            class: "primary",
            onClick: async () => {
              try {
                await navigator.clipboard.writeText(token);
              } catch {}
            },
          },
          "Copy token",
        ),
        isLocal
          ? h("p", { class: "muted" }, "You opened the dashboard on localhost; use the server's LAN address in these commands for other machines.")
          : null,
        commandBlock("Linux (sudo)", shell),
        commandBlock("macOS", mac),
        commandBlock("Windows PowerShell (admin)", win),
      ),
    ),
  );
  document.body.append(modal);
}

function openPassword() {
  const current = h("input", {
    name: "current",
    type: "password",
    placeholder: "current password",
    autocomplete: "current-password",
    required: true,
  });
  const next = h("input", {
    name: "next",
    type: "password",
    placeholder: "new password (min 8 characters)",
    autocomplete: "new-password",
    minlength: "8",
    required: true,
  });
  const confirm = h("input", {
    name: "confirm",
    type: "password",
    placeholder: "confirm new password",
    autocomplete: "new-password",
    required: true,
  });
  const error = h("p", { class: "error", hidden: true });
  const modal = h(
    "div",
    { class: "modal" },
    h(
      "div",
      { class: "modal-panel narrow" },
      h(
        "div",
        { class: "modal-head" },
        h("strong", {}, "Change password"),
        h("button", { class: "ghost", onClick: () => modal.remove() }, "Cancel"),
      ),
      h(
        "form",
        {
          class: "modal-body form",
          onSubmit: async (event) => {
            event.preventDefault();
            if (next.value !== confirm.value) {
              error.textContent = "new passwords do not match";
              error.hidden = false;
              return;
            }
            try {
              await api.changePassword(current.value, next.value);
              modal.remove();
              session = false;
              stopPolling();
              history.replaceState(null, "", location.pathname);
              renderLogin("Password changed. Sign in again.");
            } catch (err) {
              error.textContent = err.message;
              error.hidden = false;
            }
          },
        },
        h("label", {}, "Current password", current),
        h("label", {}, "New password", next),
        h("label", {}, "Confirm new password", confirm),
        error,
        h("p", { class: "muted" }, "All sessions are signed out when the password changes."),
        h("button", { type: "submit", class: "primary" }, "Change password"),
      ),
    ),
  );
  document.body.append(modal);
  current.focus();
}

function openAddMachine() {
  const input = h("input", { name: "name", placeholder: "machine name", required: true, autofocus: true });
  const error = h("p", { class: "error", hidden: true });
  const modal = h(
    "div",
    { class: "modal" },
    h(
      "div",
      { class: "modal-panel narrow" },
      h(
        "div",
        { class: "modal-head" },
        h("strong", {}, "Add machine"),
        h("button", { class: "ghost", onClick: () => modal.remove() }, "Cancel"),
      ),
      h(
        "form",
        {
          class: "modal-body form",
          onSubmit: async (event) => {
            event.preventDefault();
            try {
              const result = await api.createMachine(input.value.trim());
              modal.remove();
              renderList();
              showToken(result.machine.name, result.token);
            } catch (err) {
              error.textContent = err.message;
              error.hidden = false;
            }
          },
        },
        h("label", {}, "Name", input),
        error,
        h("button", { type: "submit", class: "primary" }, "Create"),
      ),
    ),
  );
  document.body.append(modal);
  input.focus();
}

async function regenerateMachineToken(id) {
  if (!confirm("Regenerate this machine's token? The agent will be disconnected.")) return;
  try {
    const result = await api.regenerateToken(id);
    const name = document.querySelector(".title-name")?.textContent || "machine";
    showToken(name, result.token);
  } catch (error) {
    alert(error.message);
  }
}

async function removeMachine(id) {
  if (!confirm("Delete this machine? Its agent will be rejected.")) return;
  try {
    await api.deleteMachine(id);
    go("#/");
  } catch (error) {
    alert(error.message);
  }
}

async function checkAgentUpdate(id) {
  try {
    const result = await api.checkUpdate(id);
    if (result.status === "up_to_date") {
      alert(`Agent is already on the latest version (${result.current || result.version}).`);
    } else if (result.status === "updating") {
      alert(`Agent is updating from ${result.current} to ${result.target}.`);
    } else {
      alert("Update check requested. The agent will report a new version after it updates.");
    }
  } catch (error) {
    alert(error.message);
  }
}

async function checkAllAgentUpdates() {
  try {
    const result = await api.checkAllUpdates();
    if (result.requested === 0 && result.up_to_date > 0) {
      alert(`All ${result.up_to_date} agent(s) are already on the latest version (${result.version}).`);
    } else {
      alert(
        `${result.requested} update check(s) requested; ${result.up_to_date} already up to date` +
          (result.version ? ` (${result.version}).` : "."),
      );
    }
  } catch (error) {
    alert(error.message);
  }
}

function renderList() {
  const content = h("div", { id: "content" }, h("p", { class: "muted" }, "Loading…"));
  const serverLine = h("p", { class: "muted" }, "");
  render(
    h(
      "div",
      {},
      topbar(),
      h(
        "main",
        { class: "page" },
        maintenanceBanner(),
        h(
          "div",
          { class: "page-head" },
          h("h1", {}, "Machines"),
          h(
            "div",
            { class: "actions" },
            h("span", { class: "muted", id: "count" }, ""),
            canManageMachines() ? h("button", { onClick: checkAllAgentUpdates }, "Check updates") : null,
            canManageMachines() ? h("button", { onClick: openAddMachine }, "Add machine") : null,
          ),
        ),
        serverLine,
        errorBox(),
        content,
      ),
    ),
  );
  startPolling(async () => {
    const machines = await api.machines();
    clearError();
    try {
      const stats = await api.server();
      serverLine.textContent = `server ${stats.version} · up ${fmtUptime(stats.uptime_seconds)} · RSS ${fmtBytes(stats.rss_bytes)} · ${stats.goroutines} goroutines · ${stats.gc_count} GCs`;
    } catch {}
    const count = document.getElementById("count");
    if (count) count.textContent = `${machines.length} registered`;
    content.replaceChildren(machines.length ? machineTable(machines) : emptyState());
  });
}

let activeTerminal = null;

function terminalStorageKey(machineId) {
  return "roost.terminal." + machineId;
}

function loadTerminalSession(machineId) {
  try {
    const raw = sessionStorage.getItem(terminalStorageKey(machineId));
    if (!raw) return null;
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed.token === "string" ? parsed : null;
  } catch {
    return null;
  }
}

function saveTerminalSession(machineId, data) {
  try {
    sessionStorage.setItem(terminalStorageKey(machineId), JSON.stringify(data));
  } catch {}
}

function clearTerminalSession(machineId) {
  try {
    sessionStorage.removeItem(terminalStorageKey(machineId));
  } catch {}
}

function toBase64(bytes) {
  let binary = "";
  for (let i = 0; i < bytes.length; i += 0x8000) {
    binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
  }
  return btoa(binary);
}

function fromBase64(value) {
  const binary = atob(value);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes;
}

function closeTerminal() {
  const active = activeTerminal;
  if (!active) return;
  activeTerminal = null;
  active.closed = true;
  active.ended = true;
  if (active.reconnectTimer) {
    clearTimeout(active.reconnectTimer);
    active.reconnectTimer = null;
  }
  window.removeEventListener("resize", active.onResize);
  clearTerminalSession(active.machineId);
  const ws = active.ws;
  if (ws && ws.readyState === WebSocket.OPEN) {
    try {
      ws.send(JSON.stringify({ type: "term_close" }));
    } catch {}
  } else if (active.token) {
    api.closeTerminalSession(active.machineId, active.token).catch(() => {});
  }
  try {
    ws?.close();
  } catch {}
  try {
    active.term.dispose();
  } catch {}
  active.modal.remove();
}

function openTerminal(machineId, resumeToken = null) {
  if (typeof Terminal !== "function" || typeof FitAddon === "undefined") {
    alert("Terminal assets are not loaded.");
    return;
  }
  const storedResume = resumeToken ? loadTerminalSession(machineId) : null;
  closeTerminal();
  const modal = h(
    "div",
    { class: "modal" },
    h(
      "div",
      { class: "modal-panel" },
      h(
        "div",
        { class: "modal-head" },
        h("strong", {}, "Terminal"),
        h("button", { class: "ghost", onClick: closeTerminal }, "Close"),
      ),
      h("div", { class: "modal-body" }),
    ),
  );
  document.body.append(modal);

  const container = modal.querySelector(".modal-body");
  const term = new Terminal({
    cursorBlink: true,
    fontSize: 14,
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace",
    theme: { background: "#0b0f14", foreground: "#e6edf3" },
  });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(container);
  try {
    fit.fit();
  } catch {}

  const scheme = location.protocol === "https:" ? "wss" : "ws";
  const state = {
    machineId,
    term,
    fit,
    modal,
    ws: null,
    onResize: null,
    token: resumeToken,
    sessionId: storedResume?.session_id || null,
    offset: 0,
    graceSeconds: Number(storedResume?.grace_seconds) || 120,
    ready: false,
    closed: false,
    ended: false,
    announceResume: false,
    reconnectTimer: null,
    reconnectDeadline: null,
    attempts: 0,
  };
  activeTerminal = state;

  const sendResize = () => {
    const ws = state.ws;
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: "term_resize", data: { cols: term.cols, rows: term.rows } }));
    }
  };

  term.onData((text) => {
    const ws = state.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    const bytes = new TextEncoder().encode(text);
    ws.send(JSON.stringify({ type: "term_data", data: { data: toBase64(bytes) } }));
  });
  term.onResize(sendResize);

  state.onResize = () => {
    try {
      fit.fit();
    } catch {}
  };
  window.addEventListener("resize", state.onResize);

  function finishDisconnected() {
    if (state.ended) return;
    state.ended = true;
    state.reconnectDeadline = null;
    if (state.reconnectTimer) {
      clearTimeout(state.reconnectTimer);
      state.reconnectTimer = null;
    }
    clearTerminalSession(machineId);
    term.write("\r\n[terminal session ended]\r\n");
  }

  function scheduleReconnect() {
    if (state.closed || state.ended || activeTerminal !== state) return;
    if (!state.token) {
      state.ended = true;
      term.write("\r\n[terminal unavailable: it may already be open on another session]\r\n");
      return;
    }
    const now = Date.now();
    if (state.reconnectDeadline == null) {
      state.reconnectDeadline = now + Math.max(1, state.graceSeconds || 120) * 1000;
      term.write("\r\n[connection lost; reconnecting...]\r\n");
    }
    if (now >= state.reconnectDeadline) {
      finishDisconnected();
      return;
    }
    const delay = Math.min(500 * 2 ** Math.min(state.attempts, 4), 5000);
    state.attempts += 1;
    if (state.reconnectTimer) clearTimeout(state.reconnectTimer);
    state.reconnectTimer = setTimeout(async () => {
      state.reconnectTimer = null;
      if (state.closed || state.ended || activeTerminal !== state) return;
      try {
        const m = await api.machine(machineId);
        if (state.closed || state.ended || activeTerminal !== state) return;
        const stored = loadTerminalSession(machineId);
        const sessionId = state.sessionId || stored?.session_id || "";
        const mismatch = m.terminal_session_id && sessionId && m.terminal_session_id !== sessionId;
        if (!m.terminal_busy || mismatch) {
          finishDisconnected();
          return;
        }
      } catch {}
      if (state.closed || state.ended || activeTerminal !== state) return;
      connect(state.token, state.offset, true);
    }, delay);
  }

  function connect(token, offset, announce) {
    if (state.closed || state.ended || activeTerminal !== state) return;
    if (state.reconnectTimer) {
      clearTimeout(state.reconnectTimer);
      state.reconnectTimer = null;
    }
    const query = new URLSearchParams({ cols: String(term.cols), rows: String(term.rows) });
    if (token) {
      query.set("token", token);
      query.set("offset", String(offset || 0));
    }
    const url = `${scheme}://${location.host}/api/machines/${encodeURIComponent(machineId)}/terminal?${query.toString()}`;
    const ws = new WebSocket(url);
    state.ws = ws;
    state.ready = false;
    state.announceResume = Boolean(announce);

    ws.onopen = () => {
      if (activeTerminal !== state || state.ws !== ws) {
        try {
          ws.close();
        } catch {}
        return;
      }
      term.focus();
      sendResize();
    };
    ws.onmessage = (event) => {
      if (activeTerminal !== state || state.ws !== ws) return;
      let env;
      try {
        env = JSON.parse(event.data);
      } catch {
        return;
      }
      if (env.type === "term_ready" && env.data) {
        state.ready = true;
        state.token = env.data.resume_token || state.token;
        state.sessionId = env.data.session_id || state.sessionId;
        state.graceSeconds = Number(env.data.grace_seconds) || state.graceSeconds;
        state.attempts = 0;
        state.reconnectDeadline = null;
        saveTerminalSession(machineId, {
          token: state.token,
          session_id: state.sessionId,
          grace_seconds: state.graceSeconds,
        });
        if (state.announceResume) term.write("\r\n[reconnected]\r\n");
        state.announceResume = false;
      } else if (env.type === "term_data" && env.data && env.data.data) {
        const bytes = fromBase64(env.data.data);
        term.write(bytes);
        if (typeof env.data.offset === "number") state.offset = env.data.offset + bytes.length;
        else state.offset += bytes.length;
      } else if (env.type === "term_exit") {
        state.ended = true;
        state.reconnectDeadline = null;
        if (state.reconnectTimer) {
          clearTimeout(state.reconnectTimer);
          state.reconnectTimer = null;
        }
        clearTerminalSession(machineId);
        const code = env.data?.code ?? 0;
        const message = env.data?.error ? `\r\n[terminal error: ${env.data.error}]\r\n` : `\r\n[session ended, code ${code}]\r\n`;
        term.write(message);
      }
    };
    ws.onerror = () => {};
    ws.onclose = (event) => {
      if (activeTerminal !== state || state.ws !== ws) return;
      if (state.closed || state.ended) return;
      if (event.code === 4001) {
        state.ended = true;
        state.reconnectDeadline = null;
        if (state.reconnectTimer) {
          clearTimeout(state.reconnectTimer);
          state.reconnectTimer = null;
        }
        clearTerminalSession(machineId);
        term.write("\r\n[session resumed in another tab]\r\n");
        return;
      }
      scheduleReconnect();
    };
  }

  connect(resumeToken, 0, false);
  term.focus();
}

function renderDetail(id) {
  if (processState.machineId !== id) {
    processState = {
      machineId: id,
      loading: false,
      error: null,
      items: null,
      query: "",
      loadedQuery: "",
      pageSize: 50,
      hasMore: false,
    };
  }
  const title = h("h1", {}, "Machine");
  const content = h("div", { id: "content" }, h("p", { class: "muted" }, "Loading…"));
  const processes = h("div", { class: "processes" });
  const logs = h("div", { class: "logs" });
  if (logState.machineId !== id) {
    logState = { machineId: id, loading: false, error: null, chunk: null };
  }
  let terminalAllowed = false;
  let terminalBusy = false;
  let terminalSessionId = "";
  const terminalButton = h(
    "button",
    {
      onClick: () => {
        const stored = loadTerminalSession(id);
        if (terminalBusy) {
          if (stored?.token && stored.session_id && stored.session_id === terminalSessionId) {
            openTerminal(id, stored.token);
          } else {
            alert("A terminal session is already open for this machine.");
          }
          return;
        }
        openTerminal(id);
      },
    },
    "Open terminal",
  );
  const allowButton = h("button", { onClick: toggleTerminal }, "Allow terminal");
  terminalButton.disabled = true;
  updateTerminalActions();

  function updateTerminalActions() {
    const stored = loadTerminalSession(id);
    const canResume = Boolean(
      terminalAllowed && terminalBusy && stored?.token && stored.session_id && stored.session_id === terminalSessionId,
    );
    terminalButton.disabled = !terminalAllowed || (terminalBusy && !canResume);
    terminalButton.title = !terminalAllowed
      ? "Terminal is disabled for this machine"
      : terminalBusy
        ? canResume
          ? "Resume the existing terminal session"
          : "A terminal session is already open"
        : "";
    terminalButton.textContent = !terminalAllowed
      ? "Terminal disabled"
      : terminalBusy
        ? canResume
          ? "Resume terminal"
          : "Terminal busy"
        : "Open terminal";
    allowButton.textContent = terminalAllowed ? "Disable terminal" : "Allow terminal";
  }

  async function toggleTerminal() {
    try {
      const updated = await api.setTerminalAllowed(id, !terminalAllowed);
      terminalAllowed = Boolean(updated.terminal_allowed);
      if (!terminalAllowed) closeTerminal();
      updateTerminalActions();
    } catch (error) {
      showError(error.message);
    }
  }
  render(
    h(
      "div",
      {},
      topbar(),
      h(
        "main",
        { class: "page" },
        maintenanceBanner(),
        h("a", { class: "back", href: "#/" }, "← Machines"),
        h(
          "div",
          { class: "page-head" },
          title,
          h(
            "div",
            { class: "actions" },
            canManageMachines() ? terminalButton : null,
            canManageMachines() ? allowButton : null,
            canManageMachines() ? h("button", { onClick: () => checkAgentUpdate(id) }, "Check update") : null,
            canManageMachines() ? h("button", { onClick: () => regenerateMachineToken(id) }, "Regenerate token") : null,
            canManageMachines() ? h("button", { class: "danger", onClick: () => removeMachine(id) }, "Delete") : null,
          ),
        ),
        errorBox(),
        content,
        processes,
        logs,
      ),
    ),
  );
  renderProcesses(processes, id);
  renderLogs(logs, id);
  startPolling(async () => {
    const m = await api.machine(id);
    clearError();
    terminalAllowed = Boolean(m.terminal_allowed);
    terminalBusy = Boolean(m.terminal_busy);
    terminalSessionId = m.terminal_session_id || "";
    if (!activeTerminal) {
      const stored = loadTerminalSession(id);
      if (stored && (!terminalBusy || !stored.session_id || stored.session_id !== terminalSessionId)) {
        clearTerminalSession(id);
      }
    }
    updateTerminalActions();
    const name = m.name || m.hostname || m.id.slice(0, 8);
    title.replaceChildren(statusDot(m.online), h("span", { class: "title-name" }, name));
    content.replaceChildren(detail(m));
  });
}

async function route() {
  stopPolling();
  closeTerminal();
  if (!session) {
    try {
      await loadCurrentUser();
      session = true;
    } catch (error) {
      if (error instanceof MaintenanceError) {
        renderMaintenance();
        return;
      }
      renderLogin();
      return;
    }
  }
  if (currentUser?.maintenance && !isAdmin()) {
    renderMaintenance();
    return;
  }
  const hash = location.hash || "#/";
  if (hash.startsWith("#/m/")) {
    renderDetail(decodeURIComponent(hash.slice(4)));
  } else {
    renderList();
  }
}

window.addEventListener("hashchange", route);
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) requestLiveRefresh();
});

async function boot() {
  try {
    const info = await api.health();
    serverVersion = info.version || "";
  } catch {}
  try {
    applyAuthConfig(await api.authConfig());
  } catch {}
  await route();
}

boot();
