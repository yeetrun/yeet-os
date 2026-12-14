// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

import { popup, resizeChatArea, windowGeometry } from "./controls.js";

const $ = (selector) => document.querySelector(selector);
const dom = (tag, cls, text) => {
  const node = document.createElement(tag);
  if (cls) node.className = cls;
  if (text !== undefined) node.textContent = text;
  return node;
};
const button = (label, run, title) => {
  const node = dom("button", "", label);
  node.type = "button";
  if (title) node.title = title;
  node.onclick = (event) =>
    Promise.resolve()
      .then(() => run(event))
      .catch(report);
  return node;
};
const dash = "—";
const pct = (n) =>
  n == null ? dash : n.toFixed(2).replace(/\.?0+$/, "") + "%";
const bytes = (n) => {
  if (n == null) return dash;
  const i = Math.min(4, Math.floor(Math.log(Math.max(n, 1)) / Math.log(1024)));
  return (
    +(n / 1024 ** i).toFixed(i > 1 ? 1 : 0) +
    " " +
    ["B", "KiB", "MiB", "GiB", "TiB"][i]
  );
};
const timeOptions = { hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
const timeFormat = new Intl.DateTimeFormat(undefined, timeOptions);
const clock = (at) => timeFormat.format(at * 1000);
const kinds = {
  "docker-compose": "Docker Compose",
  systemd: "Native service",
  cron: "Cron job",
  binary: "Native binary",
  python: "Python",
  typescript: "TypeScript",
  vm: "Virtual machine",
};
function serviceActions(headers, origin) {
  const actions = headers.get("X-Yeet-Service-Actions");
  if (actions) return new Set(actions.split(" "));
  // Older Catch versions only advertise grants for their own dashboard.
  if (origin || headers.get("X-Yeet-Read-Only") === "1") return new Set();
  const local = new Set(["logs", "images"]);
  if (headers.get("X-Yeet-Can-SSH") === "1") local.add("ssh");
  if (headers.get("X-Yeet-Can-Manage") === "1") {
    local.add("restart").add("cron");
    if (local.has("ssh")) local.add("vm-ssh");
  }
  return local;
}
async function api(route, query = {}, body, origin = "") {
  const feed = ["inventory", "sample", "history", "events"].includes(route);
  if (origin && !feed) {
    const action = route.split("/")[0];
    if (
      !["logs", "images", "restart", "cron"].includes(action) ||
      !app.nodes.get(origin)?.inv.actions.has(action)
    )
      throw new Error("Service action unavailable on this host.");
  }
  const url = new URL("/dashboard/" + route, origin || location.origin);
  for (const [key, value] of Object.entries(query))
    for (const item of Array.isArray(value) ? value : [value])
      if (item != null) url.searchParams.append(key, item);
  const options =
    body === undefined
      ? {}
      : {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            "X-Yeet-Dashboard": "1",
          },
          body: JSON.stringify(body),
        };
  if (origin)
    Object.assign(options, {
      credentials: "omit",
      redirect: "error",
      signal: AbortSignal.timeout(feed ? 5000 : 125000),
    });
  const response = await fetch(url, options);
  if (!response.ok) {
    const error = new Error(
      (await response.text()).trim() || response.statusText,
    );
    error.status = response.status;
    throw error;
  }
  const result = await response.json();
  if (route === "inventory") {
    result.readOnly = response.headers.get("X-Yeet-Read-Only") === "1";
    result.actions = serviceActions(response.headers, origin);
    result.viewer = response.headers.get("X-Yeet-Viewer");
  }
  return result;
}
const chat = (action, input = {}) => api("chat", {}, { action, ...input });
let toastTimer;
function report(error, duration = 5500) {
  const out = $("#toast");
  out.textContent = error.message || error;
  out.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (out.hidden = true), duration);
}
function serviceKind(s) {
  return s.type === "systemd" && Object.hasOwn(kinds, s.info.dataType)
    ? s.info.dataType
    : s.type;
}
function tech(type) {
  const id =
    type === "docker-compose"
      ? "docker"
      : type === "vm"
        ? "vm"
        : type === "cron"
          ? "timer"
          : "binary";
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", "tech " + id);
  svg.setAttribute("role", "img");
  const title = document.createElementNS(svg.namespaceURI, "title");
  title.textContent = kinds[type] || type;
  const use = document.createElementNS(svg.namespaceURI, "use");
  use.setAttribute("href", "#" + id);
  svg.append(title, use);
  return svg;
}
const historyRanges = ["3m", "1h", "24h"];
const app = {
  host: "",
  hostFilter: "*",
  nodes: new Map(),
  services: [],
  range: historyRanges[0],
  traffic: "rate",
  trafficUnits: "bytes",
  history: null,
  sample: { values: {} },
  selected: null,
  sort: "cpu",
  asc: false,
  chats: [],
  archived: false,
};
const windows = new Map();
let layer = 10,
  viewKey = "",
  savedView = {},
  ready = false;
const orderedWindows = () =>
  [...windows.values()].sort((a, b) => +a.el.style.zIndex - +b.el.style.zIndex);
function timelineView({ range, selected, anchor, source, trafficUnits }) {
  return { range, selected, anchor, source, trafficUnits };
}
function restoreTimeline(timeline, saved) {
  if (historyRanges.includes(saved.range)) timeline.range = saved.range;
  if (
    Number.isInteger(saved.selected) &&
    saved.selected > Date.now() / 1000 - 86400
  ) {
    timeline.selected = saved.selected;
    timeline.anchor = Number.isInteger(saved.anchor) ? saved.anchor : null;
    timeline.source = saved.source;
  }
}
function saveView() {
  if (!viewKey) return;
  const selection = {
    host: app.host,
    hostFilter: app.hostFilter,
    ...timelineView(app),
  };
  // The host controls are usable while chat and saved windows are still loading.
  // Preserve their saved state if the user switches hosts and reloads early.
  if (!ready) {
    if (app.nodes.size) {
      try {
        sessionStorage.setItem(
          viewKey,
          JSON.stringify({ ...savedView, ...selection }),
        );
      } catch {}
    }
    return;
  }
  const data = {
    ...selection,
    windows: orderedWindows().map((w) => ({
      key: w.key,
      ...w.geometry.snapshot(),
      collapsed: w.el.classList.contains("collapsed"),
      tab: w.tab,
      scroll: w.scroller
        ? w.scroller.scrollHeight -
            w.scroller.scrollTop -
            w.scroller.clientHeight <
          4
          ? null
          : w.scroller.scrollTop
        : null,
      filter: w.search?.value,
      expanded: w.expanded && [...w.expanded],
      timeline: w.timeline && timelineView(w.timeline),
    })),
    chatDock: dockSnapshot(),
    pair: $("#services").dataset.pair,
    sort: app.sort,
    asc: app.asc,
    filter: $("#filter").value,
    traffic: app.traffic,
    facets: [...facets],
    archived: app.archived,
    prompt: $("#prompt").value,
    scroll: scrollY,
  };
  try {
    sessionStorage.setItem(viewKey, JSON.stringify(data));
  } catch {}
}
window.addEventListener("pagehide", saveView);
function restoreView(viewer) {
  if (!viewer) return;
  viewKey = "yeet:view:v1:" + viewer;
  try {
    savedView = JSON.parse(sessionStorage.getItem(viewKey)) || {};
  } catch {}
  restoreTimeline(app, savedView);
  app.host = savedView.host || "";
  app.hostFilter = savedView.hostFilter ?? "*";
  if (
    ["cpu", "memory", "storage", "name", "uptime", "in", "out"].includes(
      savedView.sort,
    )
  )
    app.sort = savedView.sort;
  app.asc = savedView.asc === true;
  if (["resources", "traffic", "capacity"].includes(savedView.pair))
    showPair(savedView.pair);
  else showMetricsFor(app.sort);
  app.archived = savedView.archived === true;
  app.traffic = savedView.traffic === "total" ? "total" : "rate";
  app.trafficUnits = savedView.trafficUnits === "bits" ? "bits" : "bytes";
  facets.clear();
  const restoredFacets =
    savedView.facets || (savedView.type ? [savedView.type] : []);
  for (const f of restoredFacets.flatMap((id) =>
    id === "other" ? ["stopped", "other-states"] : [id],
  ))
    if (facetOptions.some((group) => group.options.some(([id]) => id === f)))
      facets.add(f);
  $("#filter").value = savedView.filter || "";
  $("#recent").classList.toggle("current", !app.archived);
  $("#archived").classList.toggle("current", app.archived);
}
function savedWindow(key) {
  return (
    !ready &&
    Array.isArray(savedView.windows) &&
    savedView.windows.find((x) => x?.key === key)
  );
}
function replaceWindowContent(container, ...children) {
  const focused = container.contains(document.activeElement)
    ? document.activeElement
    : null;
  const label = (el) =>
    el.getAttribute("aria-label") || el.title || el.textContent;
  const name = focused && label(focused);
  container.replaceChildren(...children);
  if (focused) {
    const next = [
      ...container.querySelectorAll("a,button,summary,[tabindex]"),
    ].find((el) => el.tagName === focused.tagName && label(el) === name);
    (next || container.closest(".win"))?.focus({ preventScroll: true });
  }
}
function focusWindow(w) {
  if (+w.el.style.zIndex === layer && layer > 0) return;
  w.el.style.zIndex = ++layer;
  saveView();
}
function animateMinimize(origin, tile) {
  const reduced = matchMedia("(prefers-reduced-motion: reduce)").matches;
  const duration = reduced ? 0 : 210;
  tile.animate([{ backgroundColor: "#35483b" }, {}], {
    delay: duration,
    duration: 260,
  });
  if (reduced) return;

  const destination = tile.getBoundingClientRect();
  const icon = tile.firstElementChild.getBoundingClientRect();
  const dx = origin.left - icon.left;
  const dy = origin.top + origin.height / 2 - (icon.top + icon.height / 2);
  // Move only the title and icon. The real window can park and save immediately.
  const ghost = tile.cloneNode(true);
  ghost.inert = true;
  ghost.setAttribute("aria-hidden", "true");
  ghost.classList.add("minimize-flight");
  Object.assign(ghost.style, {
    left: destination.left + "px",
    top: destination.top + "px",
    width: destination.width + "px",
    zIndex: String(layer + 1),
  });
  document.body.append(ghost);
  const flight = ghost.animate(
    [
      { transform: `translate(${dx}px, ${dy}px)`, opacity: 0.9 },
      { transform: "translate(0, 0)", opacity: 1 },
    ],
    { duration, easing: "cubic-bezier(.4, 0, .2, 1)" },
  );
  flight.onfinish = flight.oncancel = () => ghost.remove();
  return flight;
}
function openWindow(key, title, icon, event) {
  const target = event?.target;
  const opener =
    target?.closest("button") ||
    target?.closest("tr")?.querySelector(".service");
  if (windows.has(key)) {
    const w = windows.get(key);
    w.restore();
    if (opener) w.opener = opener;
    w.el.focus({ preventScroll: true });
    return w;
  }
  const el = dom("section", "win"),
    head = dom("div", "winhead"),
    body = dom("div", "winbody");
  const name = dom("strong", "", title);
  if (key.startsWith("service/")) el.classList.add("service-window");
  el.tabIndex = -1;
  el.setAttribute("role", "dialog");
  el.setAttribute("aria-label", title);
  const tray = button(
    title,
    () => {
      w.restore();
      el.focus({ preventScroll: true });
    },
    "Restore " + title,
  );
  tray.classList.add("minimized-tile");
  let flight;
  const minimize = button("−", () => park(true), "Minimize to header");
  function paintTile() {
    const tileIcon = name.previousElementSibling.cloneNode(true);
    tileIcon.setAttribute("aria-hidden", "true");
    tray.replaceChildren(tileIcon, dom("span", "tile-title", name.textContent));
    tray.setAttribute("aria-label", "Restore " + name.textContent);
  }
  function park(interactive) {
    const origin =
      interactive && name.previousElementSibling.getBoundingClientRect();
    paintTile();
    el.classList.add("collapsed");
    el.hidden = true;
    const bar = $("#minimized");
    bar.append(tray);
    if (interactive) {
      // Reveal the destination inside the tray without scrolling the dashboard.
      bar.scrollLeft = bar.scrollWidth;
      tray.focus({ preventScroll: true });
      flight = animateMinimize(origin, tray);
    }
    saveView();
  }
  const w = {
    key,
    opener,
    el,
    head,
    body,
    name,
    minimize,
    paintTile,
    restore: () => {
      flight?.cancel();
      tray.remove();
      el.hidden = false;
      el.classList.remove("collapsed");
      w.clamp?.();
      saveView();
    },
    close: () => {
      flight?.cancel();
      windows.delete(key);
      w.dispose?.();
      w.geometry?.destroy();
      el.remove();
      tray.remove();
      const next = orderedWindows()
        .filter((item) => !item.el.hidden)
        .at(-1);
      const back = w.opener?.isConnected
        ? w.opener
        : document.getElementById(w.opener?.id);
      (next?.el || back)?.focus({ preventScroll: true });
      saveView();
    },
  };
  head.append(
    dom("span", "grip", "⠿"),
    icon,
    name,
    minimize,
    button("×", w.close, "Close window"),
  );
  el.append(head, body);
  $("#windows").append(el);
  const bounds = opener?.getBoundingClientRect();
  const x = event?.detail ? event.clientX : (bounds?.left ?? innerWidth / 2);
  const y = event?.detail ? event.clientY : (bounds?.bottom ?? innerHeight / 3);
  const width = el.offsetWidth,
    height = el.classList.contains("service-window")
      ? el.offsetHeight
      : Math.min(290, innerHeight * 0.55);
  const left = x + width + 12 <= innerWidth ? x + 8 : x - width - 8;
  el.style.left = Math.max(4, Math.min(left, innerWidth - width - 4)) + "px";
  el.style.top =
    Math.max(
      4,
      Math.min(
        y + height + 12 < innerHeight ? y + 8 : y - height - 8,
        innerHeight - height - 4,
      ),
    ) + "px";
  const saved = savedWindow(key);
  w.geometry = windowGeometry(el, head, saved, saveView);
  w.clamp = w.geometry.clamp;
  el.onfocusin = () => focusWindow(w);
  el.onpointerdown = (e) => {
    if (
      !e.target.closest("button,input,select,textarea,a,[tabindex]") ||
      e.target.closest("[tabindex]") === el
    )
      el.focus({ preventScroll: true });
    focusWindow(w);
  };
  el.onkeydown = (e) => {
    if (
      e.key !== "Escape" ||
      e.target.closest(".ssh-screen") ||
      e.isComposing ||
      e.repeat ||
      e.defaultPrevented ||
      document.querySelector(":popover-open")
    )
      return;
    e.preventDefault();
    e.stopPropagation();
    w.close();
  };
  windows.set(key, w);
  if (saved?.collapsed) park(false);
  else if (event) el.focus({ preventScroll: true });
  else focusWindow(w);
  return w;
}
window.addEventListener("resize", () => windows.forEach((w) => w.clamp()));

// Keep existing single-host window and pin keys intact.
const serviceKey = (s) =>
  s.host ? s.name + "@" + new URL(s.host).hostname : s.name;
const serviceTitle = (s) => (app.multi ? s.name + " · " + s.hostLabel : s.name);
const serviceSample = (s) => app.nodes.get(s.host)?.sample || { values: {} };
function appLink(s) {
  const a = dom("a", "pill", serviceTitle(s) + " ↗");
  a.href = s.url;
  a.target = "_blank";
  a.rel = "noopener noreferrer";
  a.title = "Open " + s.url;
  return a;
}
function networkEndpoints(net) {
  // Catch labels iso endpoints with the component name, which can itself be "service" or "vm".
  const components = new Map(
    (net.iso?.components || []).map((c) => [c.ip, c.name]),
  );
  const ips = (net.ips || []).map((p) =>
    components.has(p.ip)
      ? { ...p, label: "iso", component: components.get(p.ip) }
      : p,
  );
  if (net.svcIp && !ips.some((p) => p.ip === net.svcIp))
    ips.push({ label: "svc", ip: net.svcIp });
  return ips;
}
async function copyAddress(ip) {
  await navigator.clipboard.writeText(ip);
  report("IP copied", 1400);
}
function addressBadge(label, addresses) {
  const holder = dom("span", "net");
  const pop = dom("span", "popover");
  pop.popover = "hint";
  if (pop.popover !== "hint") pop.popover = "auto";
  const single = addresses.length === 1;
  const badge = button(label, () => {
    open();
    if (single) return copyAddress(addresses[0]);
    pop.firstElementChild.focus({ preventScroll: true });
  });
  badge.setAttribute(
    "aria-label",
    single
      ? label + ": Copy " + addresses[0]
      : label + ": Choose an IP to copy",
  );
  function open() {
    if (pop.matches(":popover-open")) return;
    pop.showPopover();
    const r = badge.getBoundingClientRect();
    pop.style.left =
      Math.max(0, Math.min(r.left, innerWidth - pop.offsetWidth - 8)) + "px";
    pop.style.top =
      (r.bottom + pop.offsetHeight <= innerHeight
        ? r.bottom
        : Math.max(0, r.top - pop.offsetHeight)) + "px";
  }
  function dismiss() {
    if (pop.matches(":popover-open")) pop.hidePopover();
  }
  for (const ip of addresses) {
    const item = button(ip + " ⧉", () => copyAddress(ip));
    item.setAttribute("aria-label", "Copy " + ip);
    pop.append(item);
  }
  holder.append(badge, pop);
  holder.onpointerenter = (e) => {
    if (e.pointerType !== "touch") open();
  };
  holder.onpointerleave = (e) => {
    if (e.pointerType !== "touch") dismiss();
  };
  badge.onfocus = () => {
    if (badge.matches(":focus-visible")) open();
  };
  holder.onfocusout = (e) => {
    if (!holder.contains(e.relatedTarget)) dismiss();
  };
  holder.onkeydown = (e) => {
    if (e.key === "Escape" && pop.matches(":popover-open")) {
      e.preventDefault();
      badge.focus({ preventScroll: true });
      dismiss();
    }
  };
  return holder;
}
function network(s) {
  const wrap = dom("span"),
    net = s.info.network || {};
  const labels = new Map();
  const ips = networkEndpoints(net);
  for (const p of ips) {
    const label = { tailscale: "ts", service: "svc" }[p.label] || p.label;
    const addresses = labels.get(label) || new Set();
    addresses.add(p.ip);
    labels.set(label, addresses);
  }
  for (const label of [...labels.keys()].sort())
    wrap.append(addressBadge(label, [...labels.get(label)]));
  if (!ips.length)
    wrap.textContent = [...(net.modes || [])].sort().join(" · ") || dash;
  return wrap;
}
function state(s) {
  if (serviceKind(s) === "cron") {
    const { timer, job } = s.schedule || {};
    if (job === "active" || job === "activating") return "running";
    if (job === "failed" || timer === "failed") return "failed";
    if (timer === "waiting" || timer === "running" || timer === "elapsed")
      return timer === "elapsed" ? "elapsed" : "scheduled";
    return timer === "dead" ? "stopped" : timer || "unavailable";
  }
  const values = [
    ...new Set((s.info.status?.components || []).map((p) => p.status)),
  ];
  return values.length === 1
    ? values[0]
    : values.length
      ? "mixed"
      : s.info.status?.error
        ? "unavailable"
        : "unknown";
}
const facets = new Set();
const facetOptions = [
  {
    label: "Type",
    options: [
      ["docker-compose", "Docker Compose"],
      ["systemd", "Systemd"],
      ["cron", "Cron job"],
      ["vm", "VM"],
    ],
    test: (s, id) =>
      serviceKind(s) === "cron" ? id === "cron" : s.type === id,
  },
  {
    label: "Status",
    options: [
      ["running", "Running"],
      ["scheduled", "Scheduled"],
      ["stopped", "Stopped"],
      ["other-states", "Other states"],
    ],
    test: (s, id) =>
      id === "other-states"
        ? !["running", "scheduled", "stopped"].includes(state(s))
        : state(s) === id,
  },
  {
    label: "Show",
    options: [
      ["web", "Web UI"],
      ["pinned", "Pinned"],
    ],
    test: (s, id) => (id === "web" ? !!s.url : pins().includes(serviceKey(s))),
  },
];
const filters = popup("Filter services", "Filters", "filter-trigger");
$("#service-filters").append(filters.root);
for (const group of facetOptions) {
  const field = dom("fieldset"),
    legend = dom("legend", "", group.label),
    choices = dom("div", "facet-choices");
  field.append(legend, choices);
  for (const [id, label] of group.options) {
    const option = dom("label", "facet-option"),
      input = dom("input");
    input.type = "checkbox";
    input.dataset.facet = id;
    input.onchange = () => {
      if (input.checked) facets.add(id);
      else facets.delete(id);
      renderRows();
    };
    option.append(input, dom("span", "", label));
    choices.append(option);
  }
  filters.panel.append(field);
}
const clearFacets = button("Clear filters", () => {
  facets.clear();
  renderRows();
  filters.panel.querySelector("input")?.focus();
});
clearFacets.className = "filter-clear";
filters.panel.append(clearFacets);
filters.panel.classList.add("filter-panel");
function matchesFacets(s) {
  return facetOptions.every((group) => {
    const selected = group.options.filter(([id]) => facets.has(id));
    return !selected.length || selected.some(([id]) => group.test(s, id));
  });
}
function updateFacets() {
  for (const input of filters.panel.querySelectorAll("[data-facet]"))
    input.checked = facets.has(input.dataset.facet);
  filters.trigger.textContent = facets.size
    ? "Filters · " + facets.size
    : "Filters";
  clearFacets.hidden = !facets.size;
}
function setSort(key) {
  app.asc = app.sort === key ? !app.asc : key === "name";
  app.sort = key;
  if (key !== "name") showMetricsFor(key);
  renderRows();
}
let appIcons = new Map();
let nextCatalogCheck = 0;
async function refreshIconCatalog() {
  if (Date.now() < nextCatalogCheck) return;
  nextCatalogCheck = Date.now() + 5 * 60_000;
  try {
    const res = await fetch("/dashboard/icons/catalog.json");
    if (!res.ok) return;
    appIcons = new Map(Object.entries(await res.json()));
    nextCatalogCheck = Date.now() + 60 * 60_000;
    renderRows();
    for (const w of windows.values()) w.updateIcon?.();
  } catch {
    // Keep the current icons when the host is offline.
  }
}
function iconKey(s) {
  if (s.name === "catch" && s.type === "systemd") return "@yeet";
  if (appIcons.has(s.name)) return appIcons.get(s.name);
  const images = Object.values(serviceSample(s).values[s.name]?.details || {})
    .map((p) => p.image)
    .filter(Boolean);
  if (!images.length) images.push(...(s.info.images || []).map((i) => i.repo));
  const names = new Set(
    images.map((ref) => ref.split("@")[0].split("/").at(-1).split(":")[0]),
  );
  if (names.size !== 1) return "";
  const [name] = names;
  return appIcons.get(name) || "";
}
function serviceIcon(s) {
  const key = iconKey(s);
  if (!key) return tech(serviceKind(s));
  const img = dom("img", "tech app-icon");
  img.alt = "";
  if (key === "@yeet") img.classList.add("yeet-icon");
  img.title = kinds[serviceKind(s)] || s.type;
  img.src =
    key === "@yeet"
      ? "/dashboard/mark.svg"
      : "/dashboard/icons/" + key + ".webp";
  img.onerror = () => {
    const fallback = tech(serviceKind(s));
    fallback.dataset.retryIconAt = String(Date.now() + 5 * 60_000);
    img.replaceWith(fallback);
  };
  return img;
}
function usageAt(s, sample = serviceSample(s)) {
  const r = sample.values[s.name] || {},
    parts = Object.values(r.details || {});
  const complete = (key) => parts.length && parts.every((p) => p[key] != null);
  const sum = (key) =>
    complete(key) ? parts.reduce((a, p) => a + p[key], 0) : null;
  const start = complete("started")
    ? Math.max(...parts.map((p) => p.started))
    : null;
  return {
    ...r,
    uptime: start != null ? Math.max(0, sample.at - start) : null,
    in: sum("in"),
    out: sum("out"),
    inBytes: sum("inBytes"),
    outBytes: sum("outBytes"),
  };
}
function uptime(n) {
  if (n == null) return dash;
  if (n < 60) return Math.floor(n) + "s";
  if (n < 3600) return Math.floor(n / 60) + "m";
  if (n < 86400)
    return Math.floor(n / 3600) + "h " + Math.floor((n % 3600) / 60) + "m";
  return Math.floor(n / 86400) + "d " + Math.floor((n % 86400) / 3600) + "h";
}
function formatTraffic(n, perSecond, units = app.trafficUnits) {
  if (n == null) return dash;
  let value = bytes(n);
  if (units === "bits") {
    const bits = n * 8;
    const i = Math.min(4, Math.floor(Math.log10(Math.max(bits, 1)) / 3));
    value =
      +(bits / 1000 ** i).toFixed(i > 0 ? 1 : 0) +
      " " +
      ["bit", "kbit", "Mbit", "Gbit", "Tbit"][i];
  }
  return value + (perSecond ? "/s" : "");
}
const rate = (n) => formatTraffic(n, true);
const trafficReadings = new WeakMap();
function paintTrafficReading(reading) {
  const { value, perSecond, scope } = trafficReadings.get(reading);
  const [amount, unit] = formatTraffic(
    value,
    perSecond,
    scope.trafficUnits,
  ).split(" ");
  reading.firstElementChild.textContent = amount;
  const toggle = reading.lastElementChild;
  toggle.hidden = !unit;
  toggle.textContent = unit || "";
  const next = scope.trafficUnits === "bits" ? "bytes" : "bits";
  toggle.title = "Show network traffic in " + next;
  toggle.setAttribute(
    "aria-label",
    unit ? unit + " · " + toggle.title : toggle.title,
  );
}
function updateTrafficReading(reading, value, perSecond, scope = app) {
  trafficReadings.set(reading, { value, perSecond, scope });
  paintTrafficReading(reading);
}
function trafficReading(value, perSecond, scope = app) {
  const reading = dom("span", "traffic-reading");
  const toggle = button("", () => {
    scope.trafficUnits = scope.trafficUnits === "bits" ? "bytes" : "bits";
    for (const element of document.querySelectorAll(".traffic-reading"))
      if (trafficReadings.get(element)?.scope === scope)
        paintTrafficReading(element);
    saveView();
  });
  toggle.className = "traffic-unit";
  reading.append(dom("span"), toggle);
  updateTrafficReading(reading, value, perSecond, scope);
  return reading;
}
function trafficKey(key) {
  return app.traffic === "total" && (key === "in" || key === "out")
    ? key + "Bytes"
    : key;
}
function serviceRow(s) {
  const row = dom("tr"),
    inspect = (event) => serviceWindow(row.service, event);
  row.dataset.service = serviceKey(s);
  const name = button("", inspect, "Inspect " + s.name);
  name.className = "service";
  name.append(
    serviceIcon(s),
    dom("span", "service-name", s.name),
    dom("span", "service-state"),
  );
  for (let i = 0; i < 8; i++) row.append(dom("td"));
  const actions = dom("div", "service-row-actions");
  actions.append(name);
  row.cells[0].append(actions);
  row.onclick = (event) => {
    if (!event.target.closest("button,a")) inspect(event).catch(report);
  };
  return row;
}
function updateServiceRow(row, s) {
  const actions = row.cells[0].firstChild;
  const name = actions.firstChild;
  if (row.service?.url !== s.url) {
    actions.querySelector("a")?.remove();
    if (s.url) {
      const launch = appLink(s);
      launch.className = "service-launch";
      launch.textContent = "↗";
      launch.setAttribute("aria-label", "Open " + s.name + " in a new tab");
      actions.append(launch);
    }
  }
  const icon = iconKey(s) || serviceKind(s);
  if (
    row.service &&
    (row.icon !== icon ||
      Date.now() >= Number(name.firstChild.dataset.retryIconAt))
  )
    name.firstChild.replaceWith(serviceIcon(s));
  row.icon = icon;
  row.service = s;
  const status = s.historical ? "historical" : state(s);
  const indicator = name.lastChild;
  if (indicator.dataset.state !== status) {
    const label = status[0].toUpperCase() + status.slice(1);
    indicator.dataset.state = status;
    indicator.hidden = status === "running" || status === "scheduled";
    indicator.textContent = indicator.hidden ? "" : label;
    indicator.setAttribute("aria-hidden", "true");
    name.title = "Inspect " + serviceTitle(s) + " · " + label;
    name.setAttribute("aria-label", serviceTitle(s) + " · " + label);
  }
  const net = JSON.stringify(s.info.network);
  if (!row.cells[1].firstChild || net !== row.networkSignature) {
    row.cells[1].replaceChildren(network(s));
    row.networkSignature = net;
  }
  const r = usageAt(s);
  [
    uptime(r.uptime),
    pct(r.cpu),
    bytes(r.memory),
    r[trafficKey("in")],
    r[trafficKey("out")],
    bytes(s.storage),
  ].forEach((value, i) => {
    const cell = row.cells[i + 2];
    if (i === 3 || i === 4) {
      const perSecond = app.traffic === "rate";
      const reading = cell.firstElementChild;
      if (reading) updateTrafficReading(reading, value, perSecond);
      else cell.append(trafficReading(value, perSecond));
    } else if (cell.textContent !== value) cell.textContent = value;
  });
}
// Prefer a contiguous spelling, then allow skipped characters in order.
function serviceMatch(name, query) {
  if (!query) return [];
  const value = name.toLowerCase();
  const start = value.indexOf(query);
  if (start >= 0) return [[start, start + query.length]];
  const runs = [];
  let offset = 0;
  for (const ch of query) {
    const i = value.indexOf(ch, offset);
    if (i < 0) return null;
    if (runs.length && i === offset) runs[runs.length - 1][1]++;
    else runs.push([i, i + 1]);
    offset = i + 1;
  }
  return runs;
}
function highlightMatch(row, name, query, runs) {
  if ((row.query || "") === query) return;
  row.query = query;
  let offset = 0;
  const label = row.querySelector(".service-name");
  label.replaceChildren();
  for (const [start, end] of runs) {
    label.append(
      name.slice(offset, start),
      dom("mark", "", name.slice(start, end)),
    );
    offset = end;
  }
  label.append(name.slice(offset));
}
function matchRank(name, query, runs) {
  if (name.length === query.length) return 0;
  if (runs.length > 1) return 3;
  return runs[0][0] === 0 ? 1 : 2;
}
function showPair(pair) {
  $("#services").dataset.pair = pair;
  for (const b of document.querySelectorAll("button[data-pair]")) {
    const active = pair === b.dataset.pair;
    b.classList.toggle("current", active);
    b.setAttribute("aria-pressed", String(active));
  }
}
function showMetricsFor(key) {
  showPair(
    ["in", "out"].includes(key)
      ? "traffic"
      : ["uptime", "storage"].includes(key)
        ? "capacity"
        : "resources",
  );
}
for (const b of document.querySelectorAll("button[data-pair]"))
  b.onclick = () => showPair(b.dataset.pair);
showMetricsFor(app.sort);

const sampleDate = new Intl.DateTimeFormat(undefined, {
  ...timeOptions,
  month: "short",
  day: "numeric",
  second: "2-digit",
});
const snapshot = $("#snapshot");

function renderSnapshot(filtered) {
  snapshot.hidden = !app.selected;
  if (snapshot.hidden) return;
  const metric = {
    cpu: "CPU",
    memory: "Memory",
    in: "Ingress",
    out: "Egress",
    name: "Name",
    storage: "Storage",
    uptime: "Uptime",
  }[app.sort];
  const network = [app.source, app.sort].some((key) =>
    ["in", "out"].includes(key),
  );
  const scope = network
    ? filtered
      ? "Matching services"
      : "All services"
    : "Storage & status are live";
  const context = snapshot.querySelector("span");
  context.title = network
    ? "Traffic includes all service interfaces. Storage and status are live."
    : "";
  const stamp =
    "Snapshot · " + sampleDate.format((app.sample.at || app.selected) * 1000);
  const label = snapshot.querySelector("strong");
  if (label.textContent !== stamp) label.textContent = stamp;
  const detail = metric + (app.asc ? " ↑" : " ↓") + " · " + scope;
  if (context.textContent !== detail) context.textContent = detail;
}
new ResizeObserver(([entry]) => {
  snapshot.parentElement.style.setProperty(
    "--snapshot-height",
    entry.borderBoxSize[0].blockSize + "px",
  );
}).observe(snapshot);

let searchTarget, searchSignature;
function markTarget(row) {
  const name = row?.dataset.service;
  if (searchTarget !== name) {
    $("#search-target").textContent = name ? "Enter opens " + name : "";
    searchTarget = name;
  }
  const active = $("#rows .search-target");
  if (active !== row) {
    active?.classList.remove("search-target");
    row?.classList.add("search-target");
  }
}
function renderRows() {
  const q = $("#filter").value.trim().toLowerCase();
  updateFacets();
  renderSnapshot(q || facets.size);
  for (const b of document.querySelectorAll("[data-traffic]")) {
    const chosen = b.dataset.traffic === app.traffic;
    b.classList.toggle("current", chosen);
    b.setAttribute("aria-pressed", String(chosen));
  }
  const scope = serviceScope();
  const services = app.services.filter(
    (s) => scope === "*" || s.host === scope,
  );
  const names = new Set(services.map((s) => s.name));
  if (app.selected)
    for (const name of Object.keys(app.sample.values))
      if (name && !names.has(name))
        services.push({
          host: app.host,
          hostLabel: app.nodes.get(app.host).label,
          name,
          type: "",
          info: {},
          historical: true,
        });
  const metric = (s) =>
    app.sort === "name"
      ? s.name
      : app.sort === "storage"
        ? s.storage
        : usageAt(s)[trafficKey(app.sort)];
  const matches = new Map();
  const sorted = services
    .filter((s) => {
      if (!matchesFacets(s)) return false;
      const runs = serviceMatch(s.name, q);
      if (!runs) return false;
      matches.set(serviceKey(s), runs);
      return true;
    })
    .sort((a, b) => {
      if (q) {
        const delta =
          matchRank(a.name, q, matches.get(serviceKey(a))) -
          matchRank(b.name, q, matches.get(serviceKey(b)));
        if (delta) return delta;
      }
      const x = metric(a),
        y = metric(b);
      if (x == null || y == null)
        return x == null && y == null
          ? a.name.localeCompare(b.name)
          : x == null
            ? 1
            : -1;
      return (
        (typeof x === "string" ? x.localeCompare(y) : x - y) *
          (app.asc ? 1 : -1) || a.name.localeCompare(b.name)
      );
    });
  // A live metric refresh can reorder ties while the operator is about to press Enter.
  const signature = JSON.stringify([
    q,
    ...facets,
    app.sort,
    app.asc,
    app.traffic,
    app.selected,
  ]);
  const keepTarget = signature === searchSignature && matches.has(searchTarget);
  const target =
    q && (keepTarget ? searchTarget : sorted.length && serviceKey(sorted[0]));
  searchSignature = signature;
  const tbody = $("#rows");
  const existing = new Map(
    [...tbody.rows].map((row) => [row.dataset.service, row]),
  );
  let next = tbody.firstElementChild,
    targetRow;
  for (const s of sorted) {
    const row = existing.get(serviceKey(s)) || serviceRow(s);
    if (serviceKey(s) === target) targetRow = row;
    updateServiceRow(row, s);
    highlightMatch(row, s.name, q, matches.get(serviceKey(s)));
    if (row !== next) {
      if (row.parentNode && tbody.moveBefore) tbody.moveBefore(row, next);
      else tbody.insertBefore(row, next);
    }
    next = row.nextElementSibling;
    existing.delete(serviceKey(s));
  }
  for (const row of existing.values()) row.remove();
  markTarget(targetRow);
  if (!sorted.length) {
    const row = tbody.insertRow(),
      cell = row.insertCell();
    cell.className = "empty";
    cell.colSpan = 8;
    cell.textContent =
      q || facets.size
        ? "No matching services"
        : app.inventoryAt
          ? "No services"
          : "Reading service inventory…";
  }
  const count =
    q || facets.size
      ? sorted.length + " / " + services.length
      : String(services.length);
  $("#count").parentElement.style.setProperty(
    "--count-chars",
    String(2 * String(services.length).length + 3),
  );
  if ($("#count").textContent !== count) $("#count").textContent = count;
  for (const b of document.querySelectorAll("[data-sort]")) {
    const active = b.dataset.sort === app.sort;
    b.setAttribute("aria-pressed", String(active));
    b.textContent =
      ({ in: "Ingress", out: "Egress" }[b.dataset.sort] || b.dataset.sort) +
      (active ? (app.asc ? " ↑" : " ↓") : "");
    if (b.dataset.sort === "uptime")
      b.title =
        "Time since the most recent running component started, at this sample";
    if (["in", "out"].includes(b.dataset.sort))
      b.title =
        app.traffic === "total"
          ? "Total bytes on current counters at this sample. Counters reset when an interface is recreated or unit accounting restarts."
          : "Average bytes per second over the sampled interval";
    if (b.dataset.sort === "storage")
      b.title = "Current ZFS dataset usage, including snapshots";
  }
}
function pins() {
  let items = [];
  try {
    items = JSON.parse(localStorage.getItem("yeet-pins") || "[]");
  } catch {}
  return Array.isArray(items) ? items : [];
}
function renderPins() {
  const list = pins()
    .map((name) => app.services.find((s) => serviceKey(s) === name && s.url))
    .filter(Boolean);
  $("#pins").replaceChildren(
    ...(list.length
      ? [dom("small", "muted", "Pinned"), ...list.map(appLink)]
      : []),
  );
}
// History is ordered by sample time. Prefer the earlier reading on a tie.
function sampleIndex(points, at) {
  let lo = 0,
    hi = points.length;
  while (lo < hi) {
    const mid = (lo + hi) >>> 1;
    if (points[mid].at < at) lo = mid + 1;
    else hi = mid;
  }
  return lo;
}
function nearest(points, at) {
  const lo = sampleIndex(points, at);
  const left = points[lo - 1],
    right = points[lo];
  return left && (!right || at - left.at <= right.at - at) ? left : right;
}
const chartData = new WeakMap();
const screenPrefix =
  "Yeet dashboard snapshot (observations only, taken when the message was sent):\n";
function visibleWindowText(body) {
  const walker = document.createTreeWalker(body, NodeFilter.SHOW_TEXT);
  const range = document.createRange(),
    parts = [];
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const el = node.parentElement;
    if (!el?.checkVisibility() || !node.textContent.trim()) continue;
    let top = 0,
      bottom = innerHeight;
    for (let p = el; p && p !== body.parentElement; p = p.parentElement) {
      if (
        p === body ||
        /auto|scroll|hidden/.test(getComputedStyle(p).overflowY)
      ) {
        const r = p.getBoundingClientRect();
        top = Math.max(top, r.top);
        bottom = Math.min(bottom, r.bottom);
      }
    }
    if (top >= bottom) continue;
    range.selectNodeContents(node);
    const r = range.getBoundingClientRect();
    if (r.bottom <= top || r.top >= bottom || !r.width) continue;
    // Locate the visible characters in a long multiline text node without copying the whole log.
    function firstBelow(y) {
      let lo = 0,
        hi = node.length;
      while (lo < hi) {
        const mid = (lo + hi) >>> 1;
        range.setStart(node, mid);
        range.setEnd(node, mid + 1);
        if (range.getBoundingClientRect().bottom <= y) lo = mid + 1;
        else hi = mid;
      }
      return lo;
    }
    parts.push(
      node.textContent.slice(
        r.top >= top ? 0 : firstBelow(top),
        r.bottom <= bottom ? node.length : firstBelow(bottom),
      ),
    );
  }
  return parts.join(" ");
}
function screenContext() {
  // Describe the rendered view at send time, including telemetry drawn on canvas.
  const graphs = [...document.querySelectorAll("canvas")]
    .filter((c) => c.checkVisibility())
    .map((c) => {
      const g = chartData.get(c);
      if (!g) return null;
      // Each bucket retains both extrema with their original sample timestamps.
      const bins = new Map();
      for (const p of g.h.points) {
        if (p[g.key] == null) continue;
        const i = Math.floor((96 * (p.at - g.h.start)) / (g.h.end - g.h.start));
        const pair = bins.get(i) || [p, p];
        if (p[g.key] < pair[0][g.key]) pair[0] = p;
        if (p[g.key] > pair[1][g.key]) pair[1] = p;
        bins.set(i, pair);
      }
      return {
        label: c.getAttribute("aria-label"),
        metric: g.key,
        start: g.h.start,
        end: g.h.end,
        points: [...new Set([...bins.values()].flat())]
          .sort((a, b) => a.at - b.at)
          .map((p) => [p.at, p[g.key]]),
      };
    })
    .filter(Boolean);
  const stack = orderedWindows();
  function bounded(text, limit) {
    if (text.length <= limit) return text;
    const take = Math.floor(limit / 2);
    return text.slice(0, take) + "\n[… middle omitted …]\n" + text.slice(-take);
  }
  const shown = [...$("#rows").querySelectorAll("tr")]
    .map((r) => r.dataset.service)
    .filter(Boolean);
  const inventory = new Map(app.services.map((s) => [serviceKey(s), s]));
  return {
    host: $("#hostname").textContent,
    metricsHost: app.nodes.get(app.host)?.label,
    hosts: app.multi
      ? Array.from(app.nodes, ([origin, node]) => ({
          label: node.label,
          target: origin ? node.name : "localhost",
        }))
      : undefined,
    time: new Date().toISOString(),
    range: app.range,
    sample: app.sample.at,
    selected: app.selected,
    metrics: $(".metrics").innerText,
    selectedBreakdown: {
      cpu: app.sample.values[""]?.details?.cpuTime,
      memory: app.sample.values[""]?.details?.ram,
    },
    hardware: $("#hardware").textContent,
    history: graphs,
    coverage: $("#ranges .current")?.title,
    pinned: pins(),
    filter: $("#filter").value,
    traffic: app.traffic,
    facets: [...facets],
    sort: app.sort,
    ascending: app.asc,
    services: shown.map((name) => {
      const svc = inventory.get(name),
        r = svc ? serviceSample(svc).values[svc.name] : app.sample.values[name];
      return {
        name: svc?.name || name,
        host: svc?.hostLabel || app.nodes.get(app.host)?.label,
        state: svc ? state(svc) : "historical",
        type: svc?.type,
        dataType: svc?.info.dataType,
        schedule: svc?.schedule,
        cpu: r?.cpu,
        memory: r?.memory,
        storage: svc?.storage,
        network: svc?.info.network,
        ...(svc
          ? {
              uptimeSeconds: usageAt(svc).uptime,
              ingressBytesPerSecond: usageAt(svc).in,
              egressBytesPerSecond: usageAt(svc).out,
              ingressBytes: usageAt(svc).inBytes,
              egressBytes: usageAt(svc).outBytes,
            }
          : {}),
        url: svc?.url,
      };
    }),
    chats: {
      expanded: expandedChat,
      focused: paneIDs[focusedPane] || "New conversation",
      panes: paneIDs.map((id) => {
        const w = sheets.get(id);
        return w
          ? {
              id,
              title: w.name.textContent,
              content: bounded(w.body.innerText, 8000),
              viewportText:
                w.body.innerText.length > 8000
                  ? visibleWindowText(w.body)
                  : undefined,
            }
          : { title: "New conversation" };
      }),
      archived: app.archived,
      pinned: app.chats.filter((c) => c.pinned).map((c) => c.title),
      titles: [...document.querySelectorAll("#chats .chat-entry")].map(
        (b) => b.textContent,
      ),
    },
    viewport: [innerWidth, innerHeight],
    scrollY,
    selection: bounded(getSelection()?.toString() || "", 1000),
    storagePins: storagePins(),
    newChatMode: defaultPicker.mode,
    windows: stack.map((w) => {
      const r = w.el.getBoundingClientRect(),
        collapsed = w.el.classList.contains("collapsed");
      const bodyText = collapsed ? "" : w.body.innerText,
        limit = Math.min(12000, 64000 / stack.length);
      return {
        key: w.key,
        title: w.name.textContent,
        rect: [r.x, r.y, r.width, r.height],
        tile: w.geometry.snapshot().tile,
        collapsed,
        tab: w.tab,
        content: collapsed ? undefined : bounded(bodyText, limit),
        viewportText:
          bodyText.length > limit ? visibleWindowText(w.body) : undefined,
        links: collapsed
          ? undefined
          : [...w.body.querySelectorAll("a[href]")].map((a) => [
              a.textContent,
              a.href,
            ]),
      };
    }),
  };
}
const bandColors = {
  user: "#4eb990",
  system: "#629ed8",
  guest: "#a38bd3",
  interrupt: "#dfaf6b",
  steal: "#d78298",
  wait: "#a69d79",
  other: "#55c997",
  arc: "#68a3de",
  cache: "#c7ab71",
  free: "#505660",
  idle: "#505660",
};
const chartTip = dom("div", "chart-tooltip");
chartTip.hidden = true;
chartTip.setAttribute("role", "tooltip");
document.body.append(chartTip);
function stackedBands(g, points, field, parts, x, y, gap) {
  // Fill each uninterrupted run separately, never bridging missing history.
  let run = [];
  function fill() {
    if (!run.length) return;
    const lower = run.map(() => 0);
    for (const [id] of parts) {
      const upper = run.map((p, i) => lower[i] + (p[field][id] || 0));
      g.fillStyle = bandColors[id];
      if (run.length === 1) {
        g.fillRect(x(run[0].at) - 1, y(upper[0]), 2, y(lower[0]) - y(upper[0]));
      } else {
        g.beginPath();
        run.forEach((p, i) =>
          i ? g.lineTo(x(p.at), y(upper[i])) : g.moveTo(x(p.at), y(upper[i])),
        );
        for (let i = run.length - 1; i >= 0; i--)
          g.lineTo(x(run[i].at), y(lower[i]));
        g.closePath();
        g.fill();
      }
      upper.forEach((v, i) => (lower[i] = v));
    }
    run = [];
  }
  for (const p of points) {
    if (!p[field] || (run.length && p.at - run.at(-1).at > gap)) fill();
    if (p[field]) run.push(p);
  }
  fill();
}
function chartKey(label, value, color) {
  const row = dom("div", "chart-key"),
    dot = dom("i");
  dot.style.background = color;
  row.append(dot, dom("span", "", label), dom("b", "", value));
  return row;
}
function chartTooltip(canvas, p, key, parts, field, px) {
  if (!p) {
    chartTip.hidden = true;
    return;
  }
  const format = key === "cpu" ? pct : bytes;
  const contents = [dom("strong", "", clock(p.at))];
  const values = p[field];
  for (const [id, label] of values ? parts : []) {
    if (values[id] == null) continue;
    contents.push(chartKey(label, format(values[id]), bandColors[id]));
  }
  const total = dom("div", "chart-total");
  total.append(
    dom("span", "", key === "cpu" ? "Busy" : "Used"),
    dom("b", "", format(p[key])),
  );
  contents.push(total);
  showChartTip(canvas, px, contents);
}
function showChartTip(canvas, px, contents) {
  chartTip.replaceChildren(...contents);
  chartTip.hidden = false;
  const box = canvas.getBoundingClientRect();
  chartTip.style.left =
    Math.max(
      4,
      Math.min(box.left + px + 9, innerWidth - chartTip.offsetWidth - 5),
    ) + "px";
  chartTip.style.top =
    (box.top > chartTip.offsetHeight + 8
      ? box.top - chartTip.offsetHeight - 5
      : Math.min(box.bottom + 4, innerHeight - chartTip.offsetHeight - 4)) +
    "px";
}
window.addEventListener(
  "scroll",
  () => {
    clearTrendHover();
    chartTip.hidden = true;
  },
  true,
);
document.addEventListener("pointerdown", (e) => {
  if (e.target.tagName !== "CANVAS") chartTip.hidden = true;
});

function chart(canvas, h, key, timeline, select, pinTime) {
  if (!h) return;
  const { selected } = timeline;
  chartData.set(canvas, { h, key });
  const rect = canvas.getBoundingClientRect(),
    ratio = devicePixelRatio || 1;
  const W = rect.width,
    H = rect.height;
  if (!W || !H) return;
  canvas.width = Math.round(W * ratio);
  canvas.height = Math.round(H * ratio);
  const g = canvas.getContext("2d");
  g.scale(ratio, ratio);
  const host = canvas.id === "cpu-chart" || canvas.id === "mem-chart";
  const parts = key === "cpu" ? cpuParts : ramParts;
  const field = key === "cpu" ? "cpuTime" : "ram";
  const plotted = (p) =>
    !host || !p[field]
      ? p[key]
      : key === "cpu"
        ? p.cpu + p.cpuTime.wait
        : p.ram.other + (p.ram.arc || 0) + p.ram.cache;
  const raw = h.points.filter((p) => p[key] != null);
  // On long ranges, draw and select the same peak in each screen pixel.
  const bins = new Map();
  for (const p of raw) {
    const column = Math.floor(((p.at - h.start) / (h.end - h.start)) * W);
    const current = bins.get(column);
    if (!current || plotted(p) > plotted(current)) bins.set(column, p);
  }
  const points = [...bins.values()],
    peak = Math.max(0, ...points.map((p) => Math.max(p[key], plotted(p))));
  const max =
    key === "cpu" ? Math.max(1, peak * 1.08) : Math.max(1, peak * 1.05);
  const x = (at) => ((at - h.start) / (h.end - h.start)) * (W - 2) + 1,
    y = (n) => H - 2 - (n / max) * (H - 5);
  g.strokeStyle = "#34353a";
  g.beginPath();
  g.moveTo(0, H - 1);
  g.lineTo(W, H - 1);
  g.stroke();
  if (points.length) {
    const gap = Math.max(0, x(points[0].at));
    g.save();
    g.beginPath();
    g.rect(0, 0, gap, H);
    g.clip();
    g.strokeStyle = "#29292e";
    g.beginPath();
    for (let i = -H; i < gap; i += 7) {
      g.moveTo(i, H);
      g.lineTo(i + H, 0);
    }
    g.stroke();
    g.restore();
  }
  const gapLimit = Math.max(30, (2 * (h.end - h.start)) / W);
  if (host) stackedBands(g, points, field, parts.slice(0, -1), x, y, gapLimit);
  g.strokeStyle = {
    cpu: "#35df81",
    memory: "#3be4e1",
    in: "#82b9f2",
    out: "#ccadf2",
    inBytes: "#82b9f2",
    outBytes: "#ccadf2",
  }[key];
  g.lineWidth = 1.5;
  g.beginPath();
  let last = 0;
  for (const p of points) {
    if (!last || p.at - last > Math.max(30, (2 * (h.end - h.start)) / W))
      g.moveTo(x(p.at), y(p[key]));
    else g.lineTo(x(p.at), y(p[key]));
    last = p.at;
  }
  g.stroke();
  const mark = selected ? raw.find((p) => p.at === selected) : points.at(-1);
  if (mark) {
    g.fillStyle = "#e2e5e9";
    g.beginPath();
    g.arc(x(mark.at), y(mark[key]), 2.5, 0, Math.PI * 2);
    g.fill();
  }
  function hit(event) {
    const at =
      h.start +
      ((event.clientX - canvas.getBoundingClientRect().left) / W) *
        (h.end - h.start);
    const p = nearest(points, at);
    return p && Math.abs(p.at - at) <= Math.max(16, ((h.end - h.start) * 5) / W)
      ? p
      : null;
  }
  let stamp = canvas.nextElementSibling;
  if (!stamp?.classList.contains("chart-time")) {
    stamp = dom("time", "chart-time");
    canvas.after(stamp);
  }
  stamp.hidden = !pinTime;
  if (pinTime) {
    stamp.textContent = clock(selected);
    const half = stamp.offsetWidth / 2;
    stamp.style.left =
      canvas.offsetLeft +
      Math.max(half, Math.min(W - half, x(selected))) +
      "px";
  }
  canvas.onpointermove = (event) => {
    const p = selected == null && hit(event);
    if (!p) {
      chartTip.hidden = true;
      return;
    }
    if (host) chartTooltip(canvas, p, key, parts, field, x(p.at));
    else {
      const format =
        key === "cpu"
          ? pct
          : key === "memory"
            ? bytes
            : (value) =>
                formatTraffic(
                  value,
                  !key.endsWith("Bytes"),
                  timeline.trafficUnits,
                );
      showChartTip(canvas, x(p.at), [
        dom("strong", "", clock(p.at)),
        dom("span", "", format(p[key])),
      ]);
    }
  };
  canvas.onpointerleave = () => (chartTip.hidden = true);
  canvas.onblur = () => (chartTip.hidden = true);
  canvas.onclick = (e) => {
    const p = hit(e);
    chartTip.hidden = true;
    if (p) select(p, key).catch(report);
  };
  chartKeys(canvas, points, selected, (p) => {
    chartTip.hidden = true;
    select(p, key).catch(report);
  });
}
function chartKeys(canvas, points, selected, choose) {
  canvas.onkeydown = (e) => {
    if (
      !["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key) ||
      !points.length
    )
      return;
    e.preventDefault();
    let i = points.findIndex((p) => p.at === selected);
    if (i < 0) i = points.length - 1;
    i =
      e.key === "Home"
        ? 0
        : e.key === "End"
          ? points.length - 1
          : Math.max(
              0,
              Math.min(points.length - 1, i + (e.key === "ArrowLeft" ? -1 : 1)),
            );
    choose(points[i]);
  };
}
const volumeKey = (v) => v.kind + ":" + v.name;
const storagePins = () => metricPins("volumes", ["mount:/"]);
const metricKey = (key, host = app.host) =>
  viewKey + ":" + (host ? host + ":" : "") + key;
function metricPins(key, defaults, host) {
  try {
    const v = JSON.parse(localStorage.getItem(metricKey(key, host)));
    if (Array.isArray(v))
      return [...new Set(v.filter((k) => typeof k === "string"))].slice(0, 3);
  } catch {}
  return defaults;
}
function metricPin(key, id, pins, name, kind, redraw, limit = 3) {
  const pinned = pins.includes(id),
    title = (pinned ? "Unpin " : "Pin ") + name;
  const pin = button(
    pinned ? "★" : "☆",
    () => {
      const current = metricPins(key, pins);
      const next = current.includes(id)
        ? current.filter((k) => k !== id)
        : [...current, id];
      if (next.length > limit) {
        report("Unpin a " + kind + " to choose another.");
        return;
      }
      localStorage.setItem(metricKey(key), JSON.stringify(next));
      redraw();
    },
    title,
  );
  pin.setAttribute("aria-label", title);
  pin.setAttribute("aria-pressed", String(pinned));
  pin.className = "volume-pin";
  pin.addEventListener("click", (e) => e.preventDefault());
  return pin;
}
function volumeUsage(v) {
  const total = v.used + v.free;
  return v.used != null && v.free != null && total > 0
    ? Math.round((1000 * v.used) / total) / 10
    : null;
}
function renderStorageCard() {
  const card = $("#storage-card"),
    vols = app.storage?.volumes || [];
  const pins = storagePins(),
    items = pins
      .map((key) => vols.find((v) => volumeKey(v) === key))
      .filter(Boolean);
  const open = button("", storageWindow, "Inspect host storage");
  open.id = "storage-open";
  open.className = "storage-open";
  open.setAttribute("aria-label", "Inspect host storage");
  open.append(dom("span", "metric-label", "Storage"));
  if (!items.length)
    open.append(dom("small", "muted", vols.length ? "Choose volumes…" : dash));
  for (const v of items) {
    const title = v.name === "/" ? "Root disk" : v.name;
    const usage = volumeUsage(v),
      line = dom("span", "volume-reading");
    line.title =
      title +
      " · " +
      (usage == null
        ? bytes(v.size)
        : bytes(v.used) + " used · " + bytes(v.free) + " available");
    line.append(
      dom("span", "reading-label", title),
      dom("b", "", usage == null ? bytes(v.size) : pct(usage)),
    );
    if (usage != null) {
      const m = dom("meter");
      m.max = 100;
      m.value = usage;
      m.setAttribute("aria-label", title + " usage");
      line.append(m);
    }
    open.append(line);
  }
  card.replaceChildren(open);
}
function storageWindow(event) {
  const w = openWindow("storage", "Storage", dom("span", "grip", "▤"), event);
  if (w.initialized) return;
  w.initialized = true;
  const saved = savedWindow(w.key);
  w.search = dom("input", "volume-filter");
  w.search.type = "search";
  w.search.placeholder = "Filter volumes…";
  w.search.setAttribute("aria-label", "Filter volumes");
  w.search.value = saved?.filter || "";
  w.expanded = new Set(Array.isArray(saved?.expanded) ? saved.expanded : []);
  const list = dom("div", "volumes");
  w.body.append(w.search, list);
  function row(v) {
    const id = volumeKey(v),
      pins = storagePins();
    const el = dom("div", "volume-row"),
      name = dom("div", "volume-name"),
      size = dom("div", "volume-size");
    name.append(dom("strong", "", v.name));
    const sub = [v.detail, v.mount].filter((t) => t && t !== "-").join(" · ");
    if (sub) name.append(dom("small", "muted", sub));
    size.append(
      dom("span", "", v.used == null ? bytes(v.size) : bytes(v.used) + " used"),
    );
    if (v.free != null)
      size.append(dom("small", "muted", bytes(v.free) + " free"));
    const pin = metricPin("volumes", id, pins, v.name, "volume", () => {
      renderStorageCard();
      draw();
    });
    el.append(name, size, pin);
    return el;
  }
  function draw() {
    const all = app.storage?.volumes || [],
      query = w.search.value.trim().toLowerCase();
    const matches = (v) =>
      [v.name, v.mount, v.detail].some((t) => t?.toLowerCase().includes(query));
    const content = document.createDocumentFragment();
    function section(title, items) {
      if (items.length) content.append(dom("h3", "", title), ...items.map(row));
    }
    section(
      "Filesystems",
      all.filter((v) => v.kind === "mount" && matches(v)),
    );
    const datasets = all.filter((v) => v.kind === "dataset");
    const pools = all.filter((v) => v.kind === "pool");
    let firstPool = true;
    for (const pool of pools) {
      const children = datasets.filter(
        (v) => v.name === pool.name || v.name.startsWith(pool.name + "/"),
      );
      const found = children.filter(matches);
      if (!matches(pool) && !found.length) continue;
      if (firstPool) {
        content.append(dom("h3", "", "ZFS pools"));
        firstPool = false;
      }
      const group = dom("details", "pool");
      group.open = w.expanded.has(pool.name) || !!query;
      const summary = dom("summary"),
        head = row(pool);
      summary.append(head);
      group.append(summary);
      group.addEventListener("toggle", () => {
        if (!group.isConnected || w.search.value) return;
        if (group.open) w.expanded.add(pool.name);
        else w.expanded.delete(pool.name);
        saveView();
      });
      const visible = query && !matches(pool) ? found : children;
      group.append(...visible.map(row));
      content.append(group);
    }
    if (!pools.length) section("Datasets", datasets.filter(matches));
    section(
      "Disks",
      all.filter((v) => v.kind === "disk" && matches(v)),
    );
    if (!content.childNodes.length)
      content.append(
        dom(
          "div",
          "empty",
          query ? "No matching volumes" : "No storage inventory yet",
        ),
      );
    if (app.storage?.unavailable?.length)
      content.append(
        dom(
          "small",
          "muted",
          "Unavailable · " + app.storage.unavailable.join(", "),
        ),
      );
    replaceWindowContent(list, content);
  }
  w.search.oninput = () => {
    draw();
    saveView();
  };
  let at;
  w.refresh = async () => {
    if (at !== app.inventoryAt) {
      at = app.inventoryAt;
      draw();
    }
  };
  draw();
}

const cpuParts = [
  ["user", "User", "Applications, including low-priority processes"],
  ["system", "Kernel", "Time executing kernel code"],
  ["guest", "Guests", "Time executing virtual CPUs"],
  ["interrupt", "Interrupts", "Hardware and software interrupts"],
  ["steal", "Steal", "Time taken by the hypervisor"],
  ["wait", "I/O wait", "Idle CPU time attributed to pending I/O"],
  ["idle", "Idle", "Idle time outside I/O wait"],
];
const ramParts = [
  [
    "other",
    "Apps & kernel",
    "Remaining occupied physical memory, including shared memory",
  ],
  ["arc", "ZFS ARC", "Memory held by the ZFS adaptive replacement cache"],
  [
    "cache",
    "Cache & buffers",
    "File cache and block buffers, excluding shared memory",
  ],
  ["free", "Free", "Unused physical memory"],
];
const hostNames = {
  network: "Network",
  cpu: "CPU",
  memory: "Memory",
  temperature: "Temperature",
};
const celsius = (n) => (n == null ? dash : Math.round(n) + " °C");
function sensorName(s) {
  if (s.label.startsWith("Package id "))
    return s.label.replace("Package id ", "CPU package ");
  if (s.device.startsWith("nvme · "))
    return s.label === "Composite"
      ? s.device.slice(7)
      : s.device.slice(7) + " · " + s.label;
  if (/^temp\d+$/.test(s.label))
    return s.device.split(" · ")[0] + " " + s.label;
  return s.label;
}
function tempPins(sensors, host) {
  const preferred =
    sensors.find(
      (s) => s.label.startsWith("Package id") || s.label === "Tctl",
    ) || sensors[0];
  return metricPins("temperatures", preferred ? [preferred.id] : [], host);
}
// A row keeps its reading and its own trace together. Related traces share a scale.
function trendSeries(key, valueAt) {
  const points = (app.history?.points || []).flatMap((p) => {
    const v = valueAt(p);
    return Number.isFinite(v) ? [{ at: p.at, [key]: v }] : [];
  });
  return { key, points, valueAt };
}
function rowTrends(rows, series, thermal) {
  const history = app.history;
  if (!history) return;
  const values = series.flatMap(({ key, points }) => points.map((p) => p[key]));
  if (!values.length) return;
  const lo = thermal ? Math.floor((Math.min(...values) - 1) / 5) * 5 : 0;
  const hi = thermal
    ? Math.ceil((Math.max(...values) + 1) / 5) * 5
    : Math.max(1, ...values);
  const readings = series.map(({ valueAt }, i) => ({
    label:
      rows[i].dataset.legend ||
      rows[i].querySelector("small, .reading-label").textContent,
    color: thermal ? "#d4ab72" : i % 2 ? "#c8a8e8" : "#82b9f2",
    valueAt,
  }));
  const format = thermal ? celsius : rate;
  series.forEach(({ key, points }, index) => {
    if (!points.length) return;
    const row = rows[index];
    const { label, color } = readings[index];
    const vals = points.map((p) => p[key]);
    const caption =
      label +
      " · " +
      app.range +
      " · " +
      format(Math.min(...vals)) +
      " – " +
      format(Math.max(...vals));
    const canvas = dom("canvas", "reading-trend");
    canvas.setAttribute("aria-label", caption);
    canvas.title = ""; // Suppress inherited sensor or interface titles over the plot.
    canvas.width = 400;
    canvas.height = 40;
    row.append(canvas);
    chartData.set(canvas, { h: { ...history, points }, key, readings, format });
    if (!thermal) {
      const direction = index % 2 ? "out" : "in";
      const choose = (p) => {
        app.traffic = "rate";
        selectPoint(p, direction).catch(report);
      };
      canvas.tabIndex = 0;
      canvas.dataset.trace = row.dataset.legend;
      canvas.setAttribute(
        "aria-label",
        caption +
          ". Select a sample to rank service " +
          (direction === "in" ? "ingress." : "egress."),
      );
      canvas.onclick = (event) => {
        const p = trendHit(canvas, event.clientX);
        if (p) choose(p);
      };
      chartKeys(canvas, points, app.selected, choose);
    }
    const g = canvas.getContext("2d");
    const x = (at) =>
      2 + (396 * (at - history.start)) / (history.end - history.start);
    const y = (n) => 36 - (32 * (n - lo)) / (hi - lo);
    g.strokeStyle = color;
    g.lineWidth = 2.6;
    g.lineCap = "round";
    g.lineJoin = "round";
    g.beginPath();
    let prev = 0;
    for (const p of points) {
      const px = x(p.at),
        py = y(p[key]);
      if (p.at - prev > 30) g.moveTo(px - 0.2, py);
      g.lineTo(px, py);
      prev = p.at;
    }
    g.stroke();
    const mark = app.selected
      ? points.find((p) => p.at === app.selected)
      : points.at(-1);
    if (mark) {
      g.fillStyle = g.strokeStyle;
      g.beginPath();
      g.arc(x(mark.at), y(mark[key]), 3.2, 0, Math.PI * 2);
      g.fill();
    }
  });
}
// The row canvases are replaced on each live refresh. Keep the pointer on
// the persistent card and resolve it against the currently painted history.
let trendHover;
function clearTrendHover() {
  if (!trendHover) return;
  trendHover.card.style.removeProperty("--trend-x");
  trendHover = null;
  chartTip.hidden = true;
}
function trendHit(canvas, x) {
  const { h, key } = chartData.get(canvas);
  const rect = canvas.getBoundingClientRect();
  const perPixel = ((h.end - h.start) * 400) / (396 * rect.width);
  const at = h.start + (x - rect.left - (rect.width * 2) / 400) * perPixel;
  // A day can put several samples in one screen pixel. Inspect its visible peak.
  const half = perPixel / 2;
  let peak;
  for (
    let i = sampleIndex(h.points, at - half);
    i < h.points.length && h.points[i].at <= at + half;
    i++
  ) {
    const p = h.points[i];
    if (!peak || p[key] > peak[key]) peak = p;
  }
  const p = peak || nearest(h.points, at);
  return p && Math.abs(p.at - at) <= Math.max(16, half) ? p : null;
}
function inspectTrend() {
  if (!trendHover) return;
  const { card, x, y } = trendHover;
  const canvas = document.elementFromPoint(x, y);
  const data = chartData.get(canvas);
  if (!data?.readings || !card.contains(canvas)) return clearTrendHover();
  const hit = trendHit(canvas, x);
  if (!hit) return clearTrendHover();
  const { start, end, points } = app.history;
  const sample = nearest(points, hit.at);
  const values = data.readings.map(({ valueAt }) => valueAt(sample));
  const rect = canvas.getBoundingClientRect();
  const pos = (2 + (396 * (sample.at - start)) / (end - start)) / 400;
  card.style.setProperty("--trend-x", pos * 100 + "%");
  showChartTip(canvas, pos * rect.width, [
    dom("strong", "", clock(sample.at)),
    ...data.readings.map(({ label, color }, i) =>
      chartKey(label, data.format(values[i]), color),
    ),
  ]);
}
for (const card of [$("#network"), $("#temp")]) {
  card.addEventListener("pointermove", (event) => {
    if (event.pointerType === "touch") return;
    trendHover = { card, x: event.clientX, y: event.clientY };
    inspectTrend();
  });
  card.addEventListener("pointerleave", clearTrendHover);
  card.addEventListener("pointerdown", clearTrendHover);
}
function renderSensors(d) {
  const sensors = d.sensors || [];
  const pins = tempPins(sensors);
  const lines = pins.map((id) => {
    const sensor = sensors.find((s) => s.id === id);
    const el = dom("span", "sensor-reading");
    const name = sensor
      ? sensorName(sensor)
      : id.split("/").slice(-2).join(" ");
    el.title = sensor
      ? sensor.device + " · " + sensor.label
      : name + " · No reading in this sample";
    el.append(
      dom("small", "", name),
      dom("strong", "", celsius(sensor?.celsius)),
    );
    return el;
  });
  rowTrends(
    lines,
    pins.map((id) => {
      const slot = app.history?.sensorIDs?.indexOf(id);
      return trendSeries(id, (p) => p.temperatures?.[slot]);
    }),
    true,
  );
  if (d.sensors == null && d.temperature != null) {
    $("#temp").replaceChildren(dom("b", "", celsius(d.temperature)));
  } else {
    $("#temp").replaceChildren(
      ...(lines.length
        ? lines
        : [dom("small", "muted", sensors.length ? "Choose sensors…" : dash)]),
    );
  }
}
function detailRow(label, value, hint) {
  const el = dom("div", "metric-detail-row");
  el.append(dom("span", "", label), dom("strong", "", value));
  if (hint) el.title = hint;
  return el;
}
function hardwareWindow(event) {
  const w = openWindow(
    "hardware",
    "Host hardware",
    dom("span", "grip", "▥"),
    event,
  );
  if (w.initialized) return;
  w.initialized = true;
  w.body.classList.add("volumes", "hardware-details");
  let previous;
  w.refresh = async () => {
    const h = app.hardware || {};
    const disks = (app.storage?.volumes || []).filter((v) => v.kind === "disk");
    const signature = JSON.stringify([h, app.installedRAM, disks]);
    if (signature === previous) return;
    previous = signature;
    const content = document.createDocumentFragment();
    function section(title, entries) {
      const rows = entries.filter(([, value]) => value);
      if (rows.length)
        content.append(
          dom("h3", "", title),
          ...rows.map(([label, value]) => detailRow(label, value)),
        );
    }
    section("System", [
      ["Manufacturer", h.manufacturer],
      ["Model", h.family || h.product],
      ["Product identifier", h.family && h.product !== h.family && h.product],
      ["Firmware version", h.firmware],
    ]);
    section("Processor", [
      ["CPU", h.processor],
      ["Architecture", h.architecture],
      ["Cores", h.cores],
      ["Logical CPUs", h.logicalCPUs],
    ]);
    section("Memory", [
      ["Installed", app.installedRAM && bytes(app.installedRAM)],
      ["Usable by Linux", h.usableRAM && bytes(h.usableRAM)],
    ]);
    section(
      "Disks",
      disks.map((v) => [
        v.name,
        [v.detail, v.size && bytes(v.size)].filter(Boolean).join(" · "),
      ]),
    );
    if (!content.childNodes.length)
      content.append(
        dom("div", "empty", "Hardware information is unavailable."),
      );
    w.body.replaceChildren(content);
  };
  w.refresh().catch(report);
}
$("#hardware-open").onclick = hardwareWindow;
function metricWindow(key, event) {
  const w = openWindow(
    "host/" + key,
    hostNames[key],
    dom("span", "grip", "▥"),
    event,
  );
  if (w.initialized) return;
  w.initialized = true;
  function draw() {
    const host = app.sample.values[""] || {},
      d = host.details || {};
    const content = document.createDocumentFragment();
    const when = app.sample.at
      ? (app.selected ? "Selected" : "Latest") + " · " + clock(app.sample.at)
      : "Waiting for first sample";
    content.append(dom("small", "muted", when));
    if (key === "network") {
      const pins = networkPins(d);
      const names = [
        ...new Set(
          [...pins, ...Object.keys(d.interfaces || {}), d.interface].filter(
            Boolean,
          ),
        ),
      ];
      names.sort(
        (a, b) =>
          Number(b === d.interface) - Number(a === d.interface) ||
          a.localeCompare(b, undefined, { numeric: true }),
      );
      if (!names.length)
        content.append(dom("div", "empty", "No interfaces recorded."));
      if (
        localStorage.getItem(metricKey("interfaces")) != null &&
        d.interface
      ) {
        content.append(
          button("Use default route", () => {
            localStorage.removeItem(metricKey("interfaces"));
            renderNetwork(d);
            draw();
            refresh().catch(report);
          }),
        );
      }
      for (const name of names) {
        const row = dom("div", "volume-row");
        const rates = linkRates(d, name);
        const title = dom("strong", "volume-name", name);
        if (name === d.interface)
          title.append(dom("small", "route-label", "Default route"));
        const reading = dom("span", "volume-size");
        reading.append(
          "↓ ",
          trafficReading(rates[0], true),
          "  ↑ ",
          trafficReading(rates[1], true),
        );
        row.append(title, reading);
        const pin = metricPin(
          "interfaces",
          name,
          pins,
          name,
          "network interface",
          () => {
            renderNetwork(d);
            draw();
            refresh().catch(report);
          },
          2,
        );
        pin.dataset.pin = name;
        row.append(pin);
        content.append(row);
      }
    } else if (key === "temperature") {
      const sensors = d.sensors || [],
        pins = tempPins(sensors);
      if (!sensors.length)
        content.append(
          dom(
            "div",
            "empty",
            d.temperature != null
              ? "Only the CPU package reading was recorded for this sample."
              : "No temperature sensors recorded.",
          ),
        );
      if (d.sensors == null && d.temperature != null)
        content.append(detailRow("CPU package", celsius(d.temperature)));
      const groups = new Map();
      for (const s of sensors) {
        if (!groups.has(s.device)) groups.set(s.device, []);
        groups.get(s.device).push(s);
      }
      const missing = pins.filter((id) => !sensors.some((s) => s.id === id));
      if (missing.length && d.sensors != null)
        groups.set(
          "Unavailable",
          missing.map((id) => ({
            id,
            label: id.split("/").slice(-2).join(" "),
          })),
        );
      for (const [group, items] of groups) {
        content.append(dom("h3", "", group));
        for (const s of items) {
          const row = dom("div", "volume-row");
          row.append(
            dom("strong", "volume-name", s.label),
            dom("span", "volume-size", celsius(s.celsius)),
          );
          const pin = metricPin(
            "temperatures",
            s.id,
            pins,
            group + " · " + s.label,
            "sensor",
            () => {
              renderSensors(d);
              inspectTrend();
              draw();
              refresh().catch(report);
            },
          );
          pin.dataset.pin = s.id;
          row.append(pin);
          content.append(row);
        }
      }
    } else {
      const cpu = key === "cpu",
        parts = cpu ? cpuParts : ramParts,
        values = cpu ? d.cpuTime : d.ram;
      if (values) {
        for (const [id, label, hint] of parts) {
          if (!cpu && id === "arc" && !values.arc) continue;
          content.append(
            detailRow(label, cpu ? pct(values[id]) : bytes(values[id]), hint),
          );
        }
      } else
        content.append(
          dom("div", "empty", "No breakdown recorded for this sample."),
        );
      if (cpu && d.load?.length)
        content.append(
          detailRow(
            "Load average · 1 / 5 / 15 min",
            d.load.map((n) => n.toFixed(2)).join(" / "),
            "Runnable tasks and tasks waiting in uninterruptible sleep",
          ),
        );
      if (!cpu && d.capacity) {
        if (app.installedRAM)
          content.append(
            detailRow("Installed memory", bytes(app.installedRAM)),
          );
        content.append(detailRow("Usable memory", bytes(d.capacity)));
        if (host.memory != null)
          content.append(
            detailRow(
              "Available",
              bytes(d.capacity - host.memory),
              "Kernel estimate of memory available to new applications",
            ),
          );
      }
    }
    const focused =
      w.body.contains(document.activeElement) &&
      document.activeElement.dataset.pin;
    w.body.replaceChildren(content);
    if (focused)
      [...w.body.querySelectorAll("[data-pin]")]
        .find((b) => b.dataset.pin === focused)
        ?.focus({ preventScroll: true });
  }
  w.body.classList.add("metric-detail", "volumes");
  w.refresh = async () => draw();
  draw();
}
for (const [id, key] of [
  ["network", "network"],
  ["temp", "temperature"],
  ["cpu", "cpu"],
  ["memory", "memory"],
]) {
  $("#" + id + "-open").onclick = (event) => metricWindow(key, event);
}
function networkPins(d, host) {
  const primary = d.interface || Object.keys(d.interfaces || {})[0];
  return metricPins("interfaces", primary ? [primary] : [], host).slice(0, 2);
}
function linkRates(sample, name) {
  return (
    sample.interfaces?.[name] ||
    (name === sample.interface ? [sample.receive, sample.send] : [])
  );
}
function renderNetwork(d) {
  const net = $("#network"),
    pins = networkPins(d),
    dual = pins.length === 2;
  const focused = document.activeElement;
  const focus = focused?.dataset.trace;
  const unitFocus = net.contains(focused) && focused.matches(".traffic-unit");
  const unitRow = unitFocus && focused.closest(".rate-line")?.dataset.legend;
  net.classList.toggle("compare-links", dual);
  const blocks = [],
    rows = [],
    series = [];
  for (const name of pins) {
    const group = dom("div", "link-traces");
    if (dual) group.append(dom("small", "link-name", name));
    for (const [i, key] of ["receive", "send"].entries()) {
      const label = i ? "↑ Up" : "↓ Down";
      const row = dom("span", "rate-line");
      row.dataset.legend = name + " · " + label;
      const reading = dom("strong");
      reading.append(trafficReading(linkRates(d, name)[i], true));
      row.append(
        dom("span", "reading-label", dual ? label[0] : label),
        reading,
      );
      group.append(row);
      rows.push(row);
      series.push(trendSeries(key, (p) => linkRates(p, name)[i]));
    }
    blocks.push(group);
  }
  rowTrends(rows, series, false);
  net.replaceChildren(...blocks);
  if (!pins.length)
    net.append(
      dom("small", "muted", d.interfaces ? "Choose interfaces…" : dash),
    );
  if (
    !d.interfaces &&
    !Object.hasOwn(d, "receive") &&
    d.network != null &&
    pins.includes(d.interface)
  ) {
    const combined = dom("b");
    combined.append(trafficReading(d.network, true), " combined");
    net.replaceChildren(combined);
  }
  $("#interface").textContent = dual ? "" : pins[0] || "";
  if (focus)
    [...net.querySelectorAll("canvas")]
      .find((c) => c.dataset.trace === focus)
      ?.focus({ preventScroll: true });
  if (unitFocus) {
    const row = rows.find((item) => item.dataset.legend === unitRow);
    (row || net).querySelector(".traffic-unit")?.focus({ preventScroll: true });
  }
}
function renderHostBreakdown(d) {
  const busy = cpuParts
    .slice(0, 5)
    .filter(([key]) => d.cpuTime?.[key] > 0)
    .sort(([a], [b]) => d.cpuTime[b] - d.cpuTime[a])[0];
  $("#cpu-summary").textContent = busy
    ? busy[1] + " " + pct(d.cpuTime[busy[0]])
    : "";
  const used = app.sample.values[""]?.memory;
  $("#memory-summary").textContent = used == null ? "" : bytes(used) + " used";
  renderNetwork(d);
  renderSensors(d);
  inspectTrend();
}

function renderHost() {
  const host = app.sample.values[""] || {},
    d = host.details || {};
  $("#cpu").textContent = pct(host.cpu);
  $("#memory").textContent =
    d.capacity && host.memory != null
      ? pct((100 * host.memory) / d.capacity)
      : dash;
  renderStorageCard();
  renderHostBreakdown(d);
  $("#hardware").textContent = [
    (app.hardware?.processor || d.model)?.replace(/^.*Core\(TM\) /, ""),
    app.installedRAM
      ? bytes(app.installedRAM)
      : app.hardware?.usableRAM || d.capacity
        ? bytes(app.hardware?.usableRAM || d.capacity) + " usable"
        : null,
  ]
    .filter(Boolean)
    .join(" · ");
  const notice = $("#sample-notice");
  const missingCPU =
    app.sample.at &&
    app.nodes.get(app.host)?.inv.services?.length &&
    !Object.entries(app.sample.values).some(
      ([name, r]) => name && r.cpu != null,
    );
  notice.textContent = !app.sample.at
    ? "Waiting for first sample"
    : missingCPU
      ? "Service CPU unavailable for this sample"
      : "";
  notice.hidden = !notice.textContent;
  renderHostTimeline();
  renderHostCharts();
  renderRows();
}
let dashboardSerial = 0;
function hostPicker(selector, label, select) {
  const container = $(selector);
  const { root, trigger, panel } = popup(label, "", "host-trigger");
  const text = dom("span");
  trigger.append(text);
  panel.classList.add("host-choices");
  container.append(root);
  panel.addEventListener("keydown", (event) => {
    if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
    event.preventDefault();
    const options = [...panel.children];
    const i = options.indexOf(document.activeElement);
    const next = {
      Home: 0,
      End: options.length - 1,
      ArrowDown: i + 1,
      ArrowUp: i - 1,
    }[event.key];
    options[(next + options.length) % options.length].focus();
  });
  let previous;
  return {
    trigger,
    update(choices, value) {
      container.hidden = !app.multi;
      if (!app.multi) return;
      const signature = JSON.stringify([choices, value]);
      if (signature === previous) return;
      previous = signature;
      panel.replaceChildren(
        ...choices.map(([id, name, count]) => {
          const active = id === value;
          if (active) {
            text.textContent = name;
            trigger.setAttribute("aria-label", label + ", " + name);
          }
          const item = button("", () => {
            panel.hidePopover();
            trigger.focus({ preventScroll: true });
            if (!active) select(id);
          });
          if (id !== "*") item.title = app.nodes.get(id).dns;
          item.append(dom("span", "", name), dom("small", "", String(count)));
          item.setAttribute("aria-pressed", String(active));
          item.setAttribute(
            "aria-label",
            name + ", " + count + (count === 1 ? " service" : " services"),
          );
          return item;
        }),
      );
    },
  };
}
const chartHost = hostPicker(
  "#chart-host",
  "Host for graphs and stats",
  (host) => chooseHost(host, app.hostFilter === "*" ? "*" : host),
);
const serviceHost = hostPicker(
  "#service-host",
  "Filter services by host",
  (filter) => chooseHost(filter === "*" ? app.host : filter, filter),
);
function serviceScope() {
  return app.selected == null ? app.hostFilter : app.host;
}
function hostControls() {
  const choices = Array.from(app.nodes, ([origin, node]) => [
    origin,
    node.label,
    node.inv.services?.length || 0,
  ]);
  chartHost.update(choices, app.host);
  $("#hardware-open span").hidden = app.multi;
  serviceHost.update(
    [["*", "All hosts", app.services.length], ...choices],
    serviceScope(),
  );
}
async function chooseHost(host, filter) {
  if (host === app.host && app.selected == null) {
    app.hostFilter = filter;
    hostControls();
    renderRows();
    windows.get("events")?.refresh().catch(report);
    saveView();
    return;
  }
  chartHost.trigger.disabled = serviceHost.trigger.disabled = true;
  try {
    await refresh(null, host, filter);
  } finally {
    chartHost.trigger.disabled = serviceHost.trigger.disabled = false;
  }
}

// Derive labels before fetching so a disconnected host can't rename another.
// Keep the configured name and full origin for targeting and saved state.
function dashboardSources(local) {
  const peers = (local.hosts || []).filter((p) => p.origin !== location.origin);
  const sources = [
    { name: local.hostname, origin: "" },
    ...peers.map(({ name, origin }) => ({ name, origin })),
  ];
  const counts = new Map();
  for (const source of sources) {
    source.dns =
      source.origin === ""
        ? location.hostname
        : source.origin
          ? new URL(source.origin).hostname
          : "";
    source.label = source.dns.endsWith(".ts.net")
      ? source.dns.split(".")[0]
      : source.name;
    counts.set(source.label, (counts.get(source.label) || 0) + 1);
  }
  for (const source of sources) {
    const short = source.label;
    const label = short.replace(/^yeet-(?=.)/i, "");
    if (counts.get(short) > 1) source.label = source.dns || source.name;
    else if (!counts.has(label)) source.label = label;
  }
  return sources;
}

async function fetchNode({ origin, name, label, dns }, at, inventory) {
  const [inv, sample] = await Promise.all([
    inventory || api("inventory", {}, undefined, origin),
    api("sample", { at }, undefined, origin),
  ]);
  if (!inv.at || !sample.values) throw new Error("Dashboard is starting");
  return { name, label, dns, inv, sample, at };
}
async function hostHistory(origin, sample, range, end) {
  const details = sample.values[""]?.details || {};
  const sensorIDs = tempPins(details.sensors || [], origin);
  const interfaces = networkPins(details, origin);
  const history = await api(
    "history",
    { range, end, sensor: sensorIDs, interface: interfaces },
    undefined,
    origin,
  );
  return { ...history, sensorIDs };
}
async function refresh(inventory, requestedHost, filter) {
  const seq = ++dashboardSerial;
  const local = inventory || (await api("inventory"));
  if (seq !== dashboardSerial) return;
  // Trust only this dashboard's configured peers, never a saved URL or a peer's own peers.
  const sources = dashboardSources(local);
  let host = requestedHost ?? app.host;
  if (!sources.some((p) => p.origin === host)) host = "";
  let reset = requestedHost != null || host !== app.host;
  const at = reset ? null : app.selected;
  const range = app.range,
    end = reset ? null : app.anchor;
  const unavailable = [];
  const results = await Promise.all(
    sources.map(async (source) => {
      const { origin, label } = source;
      try {
        if (origin === undefined) throw new Error("No tailnet address");
        const node = await fetchNode(
          source,
          origin === host ? at : null,
          origin ? null : local,
        );
        if (origin === host)
          node.history = await hostHistory(origin, node.sample, range, end);
        return [origin, node];
      } catch (e) {
        if (origin === "") throw e;
        unavailable.push(
          label + (e.status === 403 ? " (read access required)" : ""),
        );
        return null;
      }
    }),
  );
  if (seq !== dashboardSerial) return;
  const nodes = new Map(results.filter(Boolean));
  if (!nodes.has(host)) {
    host = "";
    reset = true;
    const node = nodes.get(host);
    node.history = await hostHistory(host, node.sample, range, null);
    if (seq !== dashboardSerial) return;
  }
  const { inv, sample: s, history: h } = nodes.get(host);
  if (reset) app.selected = app.anchor = app.source = null;
  for (const w of windows.values()) {
    if (
      (w.serviceActions &&
        !w.serviceActions.isSubsetOf(
          nodes.get(w.host)?.inv.actions || new Set(),
        )) ||
      (w.host && !nodes.has(w.host)) ||
      (host !== app.host &&
        (w.key === "hardware" ||
          w.key === "storage" ||
          w.key.startsWith("host/")))
    )
      w.close();
  }
  app.nodes = nodes;
  app.multi = sources.length > 1;
  app.host = host;
  $("#new-machine").hidden = !!host || !nodes.get("")?.inv.actions.has("machines");
  // A filter-only selection can change while a background refresh is in flight.
  filter ??= app.hostFilter;
  app.hostFilter = filter !== "*" && nodes.has(filter) ? filter : "*";
  const notice = $("#host-notice");
  notice.hidden = !unavailable.length;
  notice.textContent = unavailable.length
    ? "Unavailable: " +
      unavailable.join(", ") +
      ". Showing connected hosts only."
    : "";
  app.services = Array.from(nodes, ([origin, node]) =>
    (node.inv.services || []).map((service) => ({
      ...service,
      host: origin,
      hostLabel: node.label,
      url: service.url?.startsWith("https://") ? service.url : "",
    })),
  ).flat();
  hostControls();
  app.storage = inv.storage || {};
  app.inventoryAt = inv.at;
  app.hardware = inv.hardware;
  app.installedRAM =
    inv.installedRAM >=
    (inv.hardware?.usableRAM || s.values[""]?.details?.capacity || 0)
      ? inv.installedRAM
      : 0;
  app.history = h;
  app.sample = s;
  $("#hostname").textContent = nodes.get("").label;
  $("#hostname").title = nodes.get("").dns;
  document.title = nodes.get("").label + " · Yeet OS";
  renderHost();
  if (reset) saveView();
  void refreshIconCatalog();
  renderPins();
  for (const w of windows.values())
    if (w.refresh && !w.el.classList.contains("collapsed"))
      w.refresh().catch(report);
}
async function selectPoint(p, key) {
  selectTimelinePoint(app, p);
  app.source = app.sort = key.replace(/Bytes$/, "");
  showMetricsFor(app.sort);
  app.asc = false;
  await refresh();
}
function selectTimelinePoint(timeline, point) {
  timeline.anchor ??= timeline.history?.end;
  timeline.selected = point.at;
}
function timelineControls(root, timeline, refresh, select) {
  let peak;
  const ranges = dom("div", "switch");
  ranges.setAttribute("role", "group");
  ranges.setAttribute("aria-label", "History range");
  const control = (label, run, title) => {
    const node = button("", run, title);
    node.append(dom("span", "", label));
    return node;
  };
  const reset = () => {
    timeline.selected = null;
    timeline.anchor = null;
    timeline.source = null;
    peakButton.disabled = true;
    return refresh();
  };
  if (timeline === app)
    snapshot.querySelector("button").onclick = () => reset().catch(report);
  const buttons = historyRanges.map((range) =>
    control(range, () => {
      timeline.range = range;
      return reset();
    }),
  );
  ranges.append(...buttons);
  const peakButton = control(
    "Peak CPU",
    () => peak && select(peak, "cpu"),
    "Inspect the sample with the highest CPU usage",
  );
  const latest = control("Back to live", reset, "Return to latest readings");
  latest.classList.add("timeline-latest");
  const clearIcon = dom("span", "", "×");
  clearIcon.setAttribute("aria-hidden", "true");
  latest.prepend(clearIcon);
  root.append(ranges, peakButton, latest);
  function render() {
    const { range, history, selected } = timeline;
    peak = history?.points.reduce(
      (best, p) => (p.cpu != null && (!best || p.cpu > best.cpu) ? p : best),
      null,
    );
    latest.hidden = selected == null;
    peakButton.hidden = selected != null;
    peakButton.disabled = !peak;
    if (selected != null)
      latest.title =
        "Viewing " + clock(selected) + " · Return to live readings";
    const seconds = history
      ? Math.min(history.end - history.start, history.points.length * 15)
      : 0;
    const duration =
      seconds < 60
        ? seconds + "s"
        : seconds < 3600
          ? Math.floor(seconds / 60) + "m"
          : +(seconds / 3600).toFixed(1) + "h";
    buttons.forEach((b, i) => {
      const active = historyRanges[i] === range;
      b.classList.toggle("current", active);
      b.setAttribute("aria-pressed", String(active));
      b.title = active
        ? seconds
          ? duration + " of " + range + " collected"
          : "Collecting history"
        : "Show last " + historyRanges[i];
    });
  }
  render();
  return render;
}
const renderHostTimeline = timelineControls(
  $("#host-timeline"),
  app,
  refresh,
  selectPoint,
);
function renderHostCharts() {
  const source = app.selected ? app.source || "cpu" : null;
  chart(
    $("#cpu-chart"),
    app.history,
    "cpu",
    app,
    selectPoint,
    source === "cpu",
  );
  chart(
    $("#mem-chart"),
    app.history,
    "memory",
    app,
    selectPoint,
    source === "memory",
  );
}
for (const b of document.querySelectorAll("[data-sort]"))
  b.onclick = () => setSort(b.dataset.sort);
const trafficMenu = $("#traffic-mode");
let trafficOpener;
for (const b of document.querySelectorAll(".traffic-options"))
  b.onclick = () => {
    trafficOpener = b;
  };
trafficMenu.addEventListener("toggle", () => {
  if (!trafficMenu.matches(":popover-open") || !trafficOpener) return;
  const rect = trafficOpener.getBoundingClientRect();
  trafficMenu.style.left =
    Math.max(
      4,
      Math.min(
        rect.right - trafficMenu.offsetWidth,
        innerWidth - trafficMenu.offsetWidth - 4,
      ),
    ) + "px";
  trafficMenu.style.top =
    (rect.bottom + trafficMenu.offsetHeight + 5 < innerHeight
      ? rect.bottom + 4
      : rect.top - trafficMenu.offsetHeight - 4) + "px";
});
for (const b of document.querySelectorAll("[data-traffic]"))
  b.onclick = () => {
    app.traffic = b.dataset.traffic;
    if (trafficMenu.matches(":popover-open")) {
      trafficMenu.hidePopover();
      trafficOpener?.focus({ preventScroll: true });
    }
    renderRows();
    for (const w of windows.values())
      if (w.key.startsWith("service/") && !w.el.hidden)
        w.refresh?.().catch(report);
    saveView();
  };
const finder = $("#filter");
finder.oninput = renderRows;
finder.onkeydown = (e) => {
  if (e.isComposing || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return;
  if (e.key === "Escape" && finder.value) {
    e.preventDefault();
    finder.value = "";
    renderRows();
  }
  const target = $("#rows .search-target");
  if (!target) {
    if (e.key === "ArrowDown" && $("#rows .service")) {
      e.preventDefault();
      $("#rows .service").focus();
    }
    return;
  }
  if (e.key === "Enter") {
    e.preventDefault();
    const inspect = target.querySelector(".service");
    inspect.focus({ preventScroll: true });
    inspect.click();
  } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    e.preventDefault();
    const next =
      e.key === "ArrowDown"
        ? target.nextElementSibling
        : target.previousElementSibling;
    markTarget(next || target);
    (next || target).scrollIntoView({ block: "nearest" });
  }
};
document.addEventListener("keydown", (e) => {
  if (
    e.defaultPrevented ||
    e.isComposing ||
    e.metaKey ||
    e.ctrlKey ||
    e.altKey ||
    e.target.isContentEditable ||
    e.target.closest(
      "input,textarea,select,.assistant,.win,[popover],[role=dialog]",
    ) ||
    document.querySelector(":popover-open")
  )
    return;
  if (e.key === "/") {
    e.preventDefault();
    finder.focus();
    finder.select();
    return;
  }
  if (
    !/^[a-z0-9_-]$/i.test(e.key) ||
    (e.target !== document.body && !e.target.closest("#services"))
  )
    return;
  const bounds = $("#services").getBoundingClientRect();
  if (bounds.top >= innerHeight || bounds.bottom <= 0) return;
  e.preventDefault();
  finder.focus();
  finder.value = e.key;
  renderRows();
});

function imageCheck({ name, host }) {
  const box = dom("div", "image-check");
  const result = dom("div", "image-result");
  result.setAttribute("role", "status");
  const check = button(
    "Check for updates",
    async () => {
      check.disabled = true;
      check.textContent = "Checking…";
      result.replaceChildren();
      try {
        const rows =
          JSON.parse(await api("images", { name }, undefined, host)) || [];
        if (!rows.length) result.textContent = "No updates reported";
        for (const row of rows) {
          const item = dom("div", "image-result-row");
          item.append(
            dom("strong", "", row.containerName || row.image),
            dom(
              "span",
              "",
              [row.status, row.reason].filter(Boolean).join(" · "),
            ),
          );
          item.title = row.image || "";
          result.append(item);
        }
        result.title = "Checked at " + timeFormat.format(Date.now());
      } catch (e) {
        result.textContent = e.message;
      } finally {
        check.disabled = false;
        check.textContent = "Check for updates";
      }
    },
    "Check running containers against their upstream images",
  );
  box.append(check, result);
  return box;
}
function disclosure(open, key, label) {
  const details = dom("details");
  const summary = dom("summary", "", label);
  details.append(summary);
  details.open = open.has(key);
  details.ontoggle = () => {
    if (details.open) open.add(key);
    else open.delete(key);
  };
  return details;
}
function componentTable(type, names, details, check, open) {
  const section = dom("section", "components");
  const heading = dom("div", "components-heading");
  const containers =
    type === "docker-compose" ||
    (!type && Object.values(details || {}).some((part) => part.image));
  heading.append(dom("h3", "", containers ? "Containers" : "Components"));
  if (check) heading.append(check);
  const table = dom("table");
  const header = table.createTHead().insertRow();
  for (const label of ["Name", "CPU", "Memory"])
    header.append(dom("th", "", label));
  const body = table.createTBody();
  for (const name of names) {
    const part = details?.[name] || {};
    const row = body.insertRow();
    const cell = row.insertCell();
    if (part.image) {
      const image = disclosure(open, "image/" + name, name);
      image.firstChild.setAttribute("aria-label", "Image for " + name);
      image.append(dom("code", "", part.image));
      cell.append(image);
    } else cell.textContent = name;
    row.insertCell().textContent = pct(part.cpu);
    row.insertCell().textContent = bytes(part.memory);
  }
  section.append(heading, table);
  return section;
}
function serviceFacts(s, r, check, multi) {
  const panel = dom("div", "service-facts"),
    info = s.info,
    vm = info.vm,
    net = info.network || {};
  function fact(label, value) {
    if (!value) return;
    const row = dom("div", "fact");
    row.append(
      dom("span", "", label),
      typeof value === "string" ? dom("span", "", value) : value,
    );
    panel.append(row);
  }
  if (s.type === "systemd") {
    fact("Runtime", kinds[serviceKind(s)]);
    fact("Run as", info.identity?.requestedUser);
    fact("Sandbox", info.sandbox?.state);
  }
  if (r.uptime != null) fact("Uptime", uptime(r.uptime));
  if (vm) {
    fact(
      "VM",
      [
        vm.runtime,
        vm.cpus && vm.cpus + " vCPU",
        vm.memoryBytes && bytes(vm.memoryBytes) + " RAM",
      ]
        .filter(Boolean)
        .join(" · "),
    );
    fact("Image", [vm.image, vm.imageVersion].filter(Boolean).join(" · "));
    fact("Hardware", [vm.hardware?.machine, vm.hardware?.firmware?.toUpperCase(),
      vm.hardware?.nestedKvm && "Nested KVM", vm.hardware?.display && "Display"]
      .filter(Boolean).join(" · "));
    fact("Running version", vm.runningVersion);
    if (vm.runningVersion !== vm.nextVersion)
      fact("Next boot", vm.nextVersion);
    if (vm.dataDisks?.length) fact("Data disks", vm.dataDisks.map(bytes).join(" · "));
    if (vm.installer) fact("Optical drive", "Installer attached");
    if (vm.diskBytes) fact("Virtual disk", bytes(vm.diskBytes));
  } else if (!multi) {
    const images = [
      ...new Set(
        Object.values(r.details || {})
          .map((p) => p.image)
          .filter(Boolean),
      ),
    ];
    if (images.length || check) {
      const body = dom("div", "image-fact");
      if (images.length) body.append(dom("span", "", images.join("\n")));
      if (check) body.append(check);
      fact(images.length > 1 ? "Images" : "Image", body);
    }
  }
  if (s.storage != null)
    fact(
      "Dataset",
      bytes(s.storage) +
        (info.paths?.serviceRootZfs ? " · " + info.paths.serviceRootZfs : ""),
    );
  if (info.staged) fact("Configuration", "Staged changes");
  const ips = new Map();
  const endpoints = networkEndpoints(net);
  for (const n of [
    ...endpoints.filter((p) => p.label === "iso"),
    ...(vm?.networks || []),
    ...endpoints,
    ...(net.runtimeIps || []),
  ]) {
    if (!n.ip || ips.has(n.ip)) continue;
    const component =
      s.type === "vm" && n.component === "vm" ? null : n.component;
    ips.set(
      n.ip,
      [n.mode || n.label, component, n.interface].filter(Boolean).join(" · ") ||
        "Address",
    );
  }
  if (ips.size || net.ports?.length || net.modes?.length)
    panel.append(dom("h3", "", "Network"));
  for (const [address, label] of ips) {
    const copy = button(address, () => copyAddress(address));
    copy.setAttribute("aria-label", "Copy " + address);
    fact(label, copy);
  }
  if (!ips.size && net.modes?.length) fact("Mode", net.modes.join(" · "));
  if (net.ports?.length)
    fact(
      "Ports",
      net.ports
        .map(
          (p) =>
            p.raw ||
            [p.hostPort, p.containerPort].filter(Boolean).join(" → ") +
              (p.protocol ? "/" + p.protocol : ""),
        )
        .join("\n"),
    );
  return panel;
}
const runDate = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  year: "numeric",
  ...timeOptions,
  timeZoneName: "short",
});
const recentRunDate = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  ...timeOptions,
  timeZoneName: "short",
});
function cronOutcome(state) {
  return (
    {
      done: "Succeeded",
      running: "Running…",
      failed: "Failed",
      unavailable: "Result unavailable",
    }[state] || state
  );
}
function cronRuns(service) {
  const { name, host, hostLabel } = service;
  const route = "cron/" + encodeURIComponent(name);
  const key = "yeet-cron-run/" + serviceKey(service);
  let receipt = sessionStorage.getItem(key),
    version = 0,
    timer,
    missing = 0;
  let closed = false,
    starting = false,
    following = false;
  let rows = [],
    lastFetch = 0,
    fetching = false;
  const root = dom("div", "cron-history");
  const list = dom("div", "cron-runs");
  const notice = dom("small", "muted", "Reading recent runs…");
  const panel = dom("div", "cron-output");
  panel.id = "cron-output-" + serviceKey(service);
  const status = dom("span");
  status.setAttribute("role", "status");
  const pre = dom("pre");
  const retry = button("Check status", poll);
  const bar = dom("div", "cron-run-status");
  bar.append(status, retry);
  panel.append(bar, pre);
  root.append(dom("h3", "", "Recent runs"), list, notice, panel);
  panel.hidden = pre.hidden = retry.hidden = true;
  const trigger = button("Run now…", start, "Run " + name + " now");
  function sync() {
    trigger.disabled =
      starting || following || rows.some((r) => r.state === "running");
    let selected;
    for (const row of list.querySelectorAll(":scope > button")) {
      const expanded = row.dataset.id === receipt;
      row.setAttribute("aria-expanded", String(expanded));
      row.disabled = starting;
      if (expanded) selected = row;
    }
    if (selected) {
      if (selected.nextElementSibling !== panel) selected.after(panel);
    } else if (panel.parentNode !== root) root.append(panel);
  }
  async function refresh(force = false) {
    if (closed || fetching || (!force && Date.now() - lastFetch < 10000))
      return;
    fetching = true;
    lastFetch = Date.now();
    try {
      const next = await api(route, {}, undefined, host);
      if (closed) return;
      if (JSON.stringify(next) !== JSON.stringify(rows)) {
        rows = next;
        const buttons = rows.map((r) => {
          const row = button("", () => select(receipt === r.id ? null : r.id));
          row.dataset.id = r.id;
          row.dataset.state = r.state;
          row.setAttribute("aria-controls", panel.id);
          const time = dom("time", "", recentRunDate.format(r.at));
          time.dateTime = new Date(r.at).toISOString();
          time.title = runDate.format(r.at);
          row.append(time, dom("span", "outcome", cronOutcome(r.state)));
          return row;
        });
        replaceWindowContent(list, ...buttons);
      }
      notice.hidden = !!rows.length;
      notice.textContent =
        "No runs in the journal. No result or output to show.";
      sync();
    } catch (err) {
      if (!closed) {
        notice.textContent = "Couldn’t refresh recent runs. " + err.message;
        notice.hidden = false;
      }
    } finally {
      fetching = false;
    }
  }
  function show(message, output = "") {
    panel.hidden = false;
    if (status.textContent !== message) status.textContent = message;
    if (pre.textContent !== output) {
      const follow = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 2;
      pre.textContent = output;
      pre.hidden = !output;
      if (follow) pre.scrollTop = pre.scrollHeight;
    }
  }
  function select(id) {
    ++version;
    clearTimeout(timer);
    receipt = id;
    missing = 0;
    following = false;
    retry.hidden = true;
    delete panel.dataset.state;
    if (id) {
      sessionStorage.setItem(key, id);
      show("Reading run output…");
      void poll();
    } else {
      sessionStorage.removeItem(key);
      panel.hidden = true;
    }
    sync();
  }
  async function start() {
    if (
      trigger.disabled ||
      !confirm(
        "Run " +
          name +
          " now on " +
          hostLabel +
          "? Its regular schedule will stay in place.",
      )
    )
      return;
    starting = true;
    select(null);
    show("Starting…");
    try {
      const id = await api(route, {}, {}, host);
      sessionStorage.setItem(key, id);
      if (closed) return;
      select(id);
      following = true;
      void refresh(true);
    } catch (err) {
      if (!closed) show(err.message);
    } finally {
      starting = false;
      sync();
    }
  }
  async function poll() {
    if (closed || !receipt) return;
    const current = version;
    clearTimeout(timer);
    retry.hidden = true;
    try {
      const result = await api(
        route + "/" + encodeURIComponent(receipt),
        {},
        undefined,
        host,
      );
      if (closed || version !== current) return;
      const state = result.state;
      const settling = state === "unavailable" && ++missing <= 3;
      show(
        settling ? "Waiting for run status…" : cronOutcome(state),
        result.output ||
          (state !== "running" && !settling
            ? "No retained output for this run."
            : ""),
      );
      panel.dataset.state = state;
      const wasFollowing = following;
      following = state === "running" || settling;
      if (following) timer = setTimeout(poll, 1500);
      else {
        retry.hidden = state !== "unavailable";
        if (wasFollowing) void refresh(true);
      }
    } catch (err) {
      if (closed || version !== current) return;
      show("Couldn’t read run output. " + err.message, pre.textContent);
      retry.hidden = false;
      following = false;
    }
    sync();
  }
  if (receipt) select(receipt);
  return {
    trigger,
    panel: root,
    refresh,
    close() {
      closed = true;
      clearTimeout(timer);
    },
  };
}
// Only describe unambiguous calendar forms. systemd supplies the actual next instant.
function cadence(calendar) {
  if (calendar?.length !== 1) return "";
  const expr = calendar[0];
  if (/^(hourly|daily|weekly|monthly|yearly)$/.test(expr))
    return expr[0].toUpperCase() + expr.slice(1);
  const match =
    /^(?:(Mon|Tue|Wed|Thu|Fri|Sat|Sun) )?\*-\*-(\*|\d{1,2}) (\*|\d{1,2}):\d\d(?::\d\d)?(?: [\w+/:-]+)?$/.exec(
      expr,
    );
  if (!match) return "";
  const [, weekday, day, hour] = match;
  if (day !== "*")
    return !weekday && hour !== "*" ? "Monthly on day " + Number(day) : "";
  if (weekday) return hour !== "*" ? "Weekly · " + weekday : "";
  return hour === "*" ? "Hourly" : "Daily";
}
function schedulePanel(s, run, selected, restart, open) {
  const panel = dom("div", "service-facts schedule-facts");
  const job = s.schedule || {};
  const heading = dom("div", "cron-heading");
  const lead = dom("div", "cron-next");
  lead.append(
    dom(
      "small",
      "",
      [selected ? "Next run (live)" : "Next run", cadence(job.calendar)]
        .filter(Boolean)
        .join(" · "),
    ),
    dom(
      "strong",
      "",
      job.next ? runDate.format(job.next * 1000) : "No next run reported",
    ),
  );
  heading.append(lead);
  if (run) heading.append(run.trigger);
  panel.append(heading);
  const settings = disclosure(open, "timer", "Timer details");
  settings.className = "timer-settings";
  function fact(label, value, parent = panel) {
    const row = dom("div", "fact");
    row.append(dom("span", "", label), dom("span", "", value));
    parent.append(row);
  }
  fact("Timer state", job.timer || "Unavailable", settings);
  if (job.calendar?.length)
    fact("Host calendar", job.calendar.join("\n"), settings);
  if (!selected && !restart.hidden) settings.append(restart);
  if (job.job === "active" || job.job === "activating") fact("Job", "Running");
  if (job.triggered)
    fact("Last triggered", runDate.format(job.triggered * 1000));
  if (job.result)
    fact(
      "Last result",
      [job.result, job.finished && runDate.format(job.finished * 1000)]
        .filter(Boolean)
        .join(" · "),
    );
  panel.append(settings);
  if (run) panel.append(run.panel);
  return panel;
}
const machines = (action, request = {}) => api("machines", {}, { action, ...request });

$("#new-machine").onclick = async (event) => {
  const w = openWindow("new-machine", "New virtual machine", dom("span", "grip", "▣"), event);
  if (w.loading || w.initialized) return;
  w.host = "";
  w.serviceActions = new Set(["machines"]);
  w.loading = true;
  const status = dom("p", "machine-status", "Loading images…");
  status.setAttribute("role", "status");
  w.body.replaceChildren(status);
  let options;
  try {
    options = await machines("options");
  } catch (err) {
    status.textContent = err.message;
    return;
  } finally {
    w.loading = false;
  }
  w.initialized = true;
  const form = dom("form", "machine-form");
  const heading = dom("h3", "wide", "Create on " + $("#hostname").textContent);
  form.append(heading);
  function field(title, choices, initial, wide = false) {
    const label = dom("label", wide ? "wide" : "", title);
    const el = dom(choices ? "select" : "input");
    if (choices) for (const [value, text] of choices) el.add(new Option(text, value));
    if (initial !== undefined) el.value = initial;
    label.append(el);
    form.append(label);
    return el;
  }
  const name = field("Name", null, "", true);
  name.required = true;
  name.placeholder = "devbox";
  name.maxLength = 63;
  const image = field("Image", options.images.map((i) => [i.Name,
    i.Name === "ubuntu/26.04" ? "Ubuntu 26.04" : i.Name === "nixos/26.11" ?
      "NixOS 26.11" : (i.Installer ? "Installer · " : "Disk · ") + i.Name]), undefined, true);
  const engine = field("Engine", [["", "Automatic"], ["firecracker", "Firecracker"], ["qemu", "QEMU / KVM"]]);
  const network = field("Network", [["svc", "Service network"], ["lan", "LAN bridge"]]);
  const cpu = field("vCPUs", null, "2");
  cpu.type = "number";
  cpu.min = "1";
  const memory = field("Memory", null, "2g");
  const disk = field("Root disk", null, "16g");
  const display = field("Graphical console", null);
  const nested = field("Nested KVM", null);
  display.type = nested.type = "checkbox";
  const key = field("SSH public key", null, "", true);
  key.placeholder = "ssh-ed25519 …";
  key.autocomplete = "off";
  const details = dom("small", "wide");
  const submit = dom("button", "machine-submit wide", "Review machine");
  form.append(details, status, submit);
  w.body.replaceChildren(form);
  let reviewed = false;
  function reset() {
    const source = options.images.find((i) => i.Name === image.value);
    const direct = source.Name === "nixos/26.11";
    engine.options[1].disabled = !source.Managed;
    engine.options[2].disabled = direct;
    if (engine.selectedOptions[0].disabled) engine.value = "";
    network.options[0].disabled = !source.Managed;
    network.options[1].disabled = !options.host.lan;
    if (!source.Managed) network.value = "lan";
    else if (!options.host.lan) network.value = "svc";
    key.parentElement.hidden = !source.Managed;
    key.required = source.Managed;
    display.disabled = direct || source.Installer || engine.value === "firecracker";
    nested.disabled = direct || engine.value === "firecracker" || !options.host.nestedKvm;
    if (display.disabled) display.checked = source.Installer;
    if (nested.disabled) nested.checked = false;
    reviewed = false;
    status.textContent = "";
    submit.textContent = "Review machine";
    submit.disabled = !source.Managed && !options.host.lan;
    details.textContent = submit.disabled ? "Imported disks and installers need a LAN bridge." :
      source.Installer ? "QEMU boots the ISO once. Finish setup in the Display tab, then stop and eject the ISO." :
      !source.Managed ? "QEMU preserves the imported disk and firmware. Guest login is managed inside the image." :
      direct ? "NixOS uses Firecracker. Add an SSH key for guest access." :
      "Automatic uses Firecracker for a small Linux guest. A graphical console or nested KVM selects QEMU.";
  }
  form.oninput = reset;
  image.onchange = () => {
    const source = options.images.find((i) => i.Name === image.value);
    disk.value = Math.max(16, Math.ceil(source.DiskBytes / 2 ** 30)) + "g";
    engine.value = "";
    display.checked = nested.checked = false;
    network.value = source.Managed ? "svc" : "lan";
    reset();
  };
  form.onsubmit = async (event) => {
    event.preventDefault();
    const request = { name: name.value.trim(), image: image.value, network: network.value,
      cpus: Number(cpu.value), memory: memory.value, disk: disk.value,
      options: {engine: engine.value, display: display.checked, nestedKvm: nested.checked} };
    const create = reviewed;
    if (create && key.required) request.publicKey = key.value.trim();
    const enabled = [...form.elements].filter((el) => !el.disabled);
    enabled.forEach((el) => el.disabled = true);
    status.textContent = create ? "Preparing disks and starting the guest…" : "Checking host capacity…";
    try {
      const result = await machines(create ? "create" : "plan", request);
      if (create) {
        w.close();
        report("Created " + result.name);
        await refresh();
        return;
      }
      const hw = result.hardware;
      status.textContent = [hw.engine, hw.machine, hw.firmware, result.shape, result.network].filter(Boolean).join(" · ");
      reviewed = true;
      submit.textContent = "Create and start";
    } catch (err) {
      reset();
      status.textContent = err.message;
    } finally {
      enabled.forEach((el) => el.disabled = false);
    }
  };
  reset();
  name.focus();
};

function machineControls(s, event) {
  const w = openWindow("power/" + serviceKey(s), "Manage " + s.name, serviceIcon(s), event);
  w.host = "";
  w.serviceActions = new Set(["machines"]);
  const status = dom("p", "machine-status", "");
  const form = dom("div", "machine-form");
  const send = async (action, image) => {
    if (action === "stop" && !confirm("Shut down " + s.name + "?")) return;
    const buttons = [...form.querySelectorAll("button")];
    buttons.forEach((b) => b.disabled = true);
    status.textContent = "Working…";
    try {
      await machines(action, {name:s.name, image});
      status.textContent = "Done";
      await refresh();
    } catch (err) {
      status.textContent = err.message;
    } finally {
      buttons.forEach((b) => b.disabled = false);
    }
  };
  form.append(button("Start", () => send("start")));
  if (s.info.vm?.runtime === "qemu") {
    form.append(button("Shut down…", () => send("stop")));
    if (s.info.vm.hardware?.display) {
      form.append(dom("small", "wide", "Stop the guest before changing optical media."));
      if (s.info.vm.installer) form.append(button("Eject ISO", () => send("eject")));
      machines("options").then(({images}) => {
        const isos = images.filter((i) => i.Installer);
        if (!isos.length) return;
        const iso = dom("select","wide");
        iso.setAttribute("aria-label", "Installer image");
        for (const i of isos) iso.add(new Option(i.Name, i.Name));
        form.insertBefore(iso, status);
        form.insertBefore(button("Boot ISO once", () => send("attach", iso.value)), status);
      }).catch(report);
    }
  } else form.append(dom("small", "wide", "Use yeet stop " + s.name + " for guest shutdown over SSH."));
  form.append(status);
  w.body.replaceChildren(form);
}

async function serviceWindow(s, event) {
  const grants = app.nodes.get(s.host).inv.actions;
  const can = (action) => !s.historical && grants.has(action);
  const w = openWindow(
    "service/" + serviceKey(s),
    serviceTitle(s),
    serviceIcon(s),
    event,
  );
  w.host = s.host;
  w.serviceActions = grants;
  if (w.initialized) return;
  w.initialized = true;
  let lastIcon = iconKey(s);
  w.updateIcon = () => {
    const key = iconKey(s);
    if (
      key !== lastIcon ||
      Date.now() >= Number(w.name.previousElementSibling.dataset.retryIconAt)
    ) {
      w.name.previousElementSibling.replaceWith(serviceIcon(s));
      if (w.el.hidden) w.paintTile();
      lastIcon = key;
    }
  };
  const check =
    can("images") && s.type === "docker-compose" ? imageCheck(s) : null;
  const expanded = savedWindow(w.key)?.expanded;
  const open = new Set(Array.isArray(expanded) ? expanded : []);
  w.expanded = open;
  let shell, run, display;
  w.dispose = () => {
    display?.disconnect();
    shell?.close();
    run?.close();
  };
  let savedScroll = savedWindow(w.key)?.scroll;
  const tabs = dom("div", "tabs"),
    actions = dom("div", "service-actions"),
    bar = dom("div", "service-window-bar"),
    pane = dom("div");
  bar.append(tabs, actions);
  w.body.append(bar, pane);
  const currentService = () =>
    app.services.find((item) => serviceKey(item) === serviceKey(s)) || s;
  const link = appLink(s);
  link.textContent = "Open ↗";
  const pin = button("Pin", () => {
    const list = pins();
    localStorage.setItem(
      "yeet-pins",
      JSON.stringify(
        list.includes(serviceKey(s))
          ? list.filter((name) => name !== serviceKey(s))
          : [...list, serviceKey(s)],
      ),
    );
    renderPins();
    renderActions();
  });
  const restart = button("Restart…", async () => {
    const target =
      s.name + (serviceKind(currentService()) === "cron" ? ".timer" : "");
    if (!confirm("Restart " + target + " on " + s.hostLabel + "?")) return;
    restart.disabled = true;
    try {
      await api("restart", { name: s.name }, {}, s.host);
      report(target + " restarted on " + s.hostLabel);
      await refresh();
    } finally {
      restart.disabled = false;
    }
  });
  actions.append(link, pin);
  if (!s.host && can("machines") && s.type === "vm")
    actions.append(button("Manage…", (event) => machineControls(currentService(), event)));
  function renderActions() {
    const current = currentService();
    link.hidden = pin.hidden = !current.url;
    if (current.url) {
      link.href = current.url;
      link.title = "Open " + current.url;
    }
    pin.textContent = pins().includes(serviceKey(s)) ? "Unpin" : "Pin";
    if (serviceKind(current) !== "cron" && restart.parentElement !== actions)
      actions.append(restart);
    restart.hidden = !can("restart");
    restart.textContent =
      serviceKind(current) === "cron" ? "Restart timer…" : "Restart…";
  }
  const savedTimeline = savedWindow(w.key)?.timeline;
  const timeline = {
    range: app.range,
    selected: null,
    anchor: null,
    trafficUnits: savedTimeline?.trafficUnits || app.trafficUnits,
  };
  restoreTimeline(timeline, savedTimeline || (s.host === app.host ? app : {}));
  w.timeline = timeline;
  const toolbar = dom("div", "toolbar timeline-controls service-timeline");
  const atLabel = dom("small", "service-snapshot");
  toolbar.append(atLabel);
  const refreshTimeline = async () => {
    await draw();
    saveView();
  };
  const selectSample = (point, key) => {
    selectTimelinePoint(timeline, point);
    timeline.source = key.replace(/Bytes$/, "");
    return refreshTimeline();
  };
  const renderTimeline = timelineControls(
    toolbar,
    timeline,
    refreshTimeline,
    selectSample,
  );
  let version = 0;
  const options = [
    "Overview",
    ...(can("logs") ? ["Logs"] : []),
    ...(can(s.type === "vm" ? "vm-ssh" : "ssh") ? ["SSH"] : []),
    ...(!s.host && can("vm-ssh") && s.info.vm?.hardware?.display ? ["Display"] : []),
  ];
  w.tab = options.includes(savedWindow(w.key)?.tab)
    ? savedWindow(w.key).tab
    : "Overview";
  for (const name of options)
    tabs.append(
      button(name, async () => {
        w.tab = name;
        saveView();
        await draw(true);
      }),
    );
  async function draw(interactive = false) {
    const serial = ++version,
      tab = w.tab;
    renderActions();
    for (const b of tabs.children)
      b.classList.toggle("current", b.textContent === tab);
    w.body.classList.toggle("service-output", tab !== "Overview");
    w.scroller = null;
    if (tab !== "Display" && display) {
      display.disconnect();
      display = null;
    }
    pane.classList.toggle("ssh-pane", tab === "SSH");
    if (tab === "Display") {
      if (display) return;
      const screen = dom("div", "vm-screen");
      const status = dom("span", "muted", "Connecting…");
      const tools = dom("div", "vm-screen-tools");
      const retry = button("Reconnect", () => {
        display?.disconnect();
        display = null;
        draw(true);
      });
      const key = (label, code) => button(label, () => {
        display?.sendKey(code);
        display?.focus();
      });
      tools.append(status, key("Esc", 0xff1b), key("F2", 0xffbf),
        key("F12", 0xffc9), button("Ctrl Alt Del", () => display?.sendCtrlAltDel()), retry);
      pane.replaceChildren(tools, screen);
      try {
        const {default: RFB} = await import("./novnc.js");
        const path = "display/" + encodeURIComponent(s.name);
        const {ticket} = await api(path, {}, {});
        if (serial !== version || !w.el.isConnected) return;
        const url = new URL("/dashboard/" + path, location.href);
        url.protocol = "wss:";
        url.searchParams.set("ticket", ticket);
        const rfb = new RFB(screen, url.href);
        display = rfb;
        rfb.scaleViewport = true;
        rfb.addEventListener("connect", () => {
          status.textContent = "Connected";
          if (interactive) rfb.focus();
        });
        rfb.addEventListener("disconnect", () => {
          status.textContent = "Disconnected";
        });
      } catch (e) {
        status.textContent = e.message;
      }
      return;
    }
    if (tab === "SSH") {
      const { serviceShell } = await import("./shell.js");
      if (serial !== version || !w.el.isConnected) return;
      const existing = shell;
      shell ??= serviceShell(s.name, s.type === "vm", s.host);
      pane.replaceChildren(shell.element);
      if (!existing && interactive && s.type !== "vm") await shell.start();
      else if (interactive) shell.focus();
      return;
    }
    if (tab !== "Overview") {
      const msg = dom("div", "muted", "Reading logs…");
      pane.replaceChildren(msg);
      try {
        const out = await api("logs", { name: s.name }, undefined, s.host);
        if (serial !== version) return;
        const pre = dom("pre");
        pre.textContent = out.trim() || "No entries";
        pane.replaceChildren(button("Refresh", draw), pre);
        w.scroller = pre;
        pre.scrollTop = savedScroll ?? (tab === "Logs" ? pre.scrollHeight : 0);
        savedScroll = null;
      } catch (e) {
        if (serial === version) msg.textContent = e.message;
      }
      return;
    }
    const { anchor, range, selected } = timeline;
    const node = app.nodes.get(s.host);
    const cached =
      selected == null
        ? node?.at == null && node?.sample
        : [timeline.sample, node?.sample].find(
            (sample) => sample?.at === selected,
          );
    const [h, sample] = await Promise.all([
      api("history", { end: anchor, range, name: s.name }, undefined, s.host),
      cached || api("sample", { at: selected }, undefined, s.host),
    ]);
    if (serial !== version || !w.el.isConnected) return;
    timeline.history = h;
    timeline.sample = sample;
    const current = currentService(),
      r = usageAt(s, sample);
    const charts = dom("div", "service-charts");
    const cs = [];
    for (const [key, label, value] of [
      ["cpu", "CPU", pct(r.cpu)],
      ["memory", "Memory", bytes(r.memory)],
      [
        trafficKey("in"),
        "Ingress",
        trafficReading(r[trafficKey("in")], app.traffic === "rate", timeline),
      ],
      [
        trafficKey("out"),
        "Egress",
        trafficReading(r[trafficKey("out")], app.traffic === "rate", timeline),
      ],
    ]) {
      if (!h.points?.some((p) => Number.isFinite(p[key]))) continue;
      const card = dom("article"),
        c = dom("canvas");
      c.tabIndex = 0;
      c.setAttribute("aria-label", s.name + " " + label + " timeline");
      const reading = dom("b");
      reading.append(value);
      card.append(dom("label", "", label), reading, c);
      cs.push([c, key]);
      charts.append(card);
    }
    const names = new Set([
      ...Object.keys(r.details || {}),
      ...(current.info.status?.components || []).map((c) => c.name),
    ]);
    const updates = selected ? null : check;
    const multi = names.size > 1;
    const focused = pane.contains(document.activeElement)
      ? document.activeElement
      : null;
    const parts = multi
      ? componentTable(current.type, names, r.details, updates, open)
      : null;
    const facts = serviceFacts(current, r, updates, multi);
    const scheduled = serviceKind(current) === "cron";
    if (can("cron") && scheduled && !selected) {
      run ??= cronRuns(s);
      void run.refresh();
    } else {
      run?.close();
      run = null;
    }
    const contents = [];
    if (scheduled)
      contents.push(schedulePanel(current, run, selected, restart, open));
    if (scheduled && !cs.length && !selected) {
      const empty = disclosure(
        open,
        "resources",
        "Resource history · No samples in " + range,
      );
      empty.className = "idle-history";
      empty.append(toolbar);
      contents.push(empty);
    } else {
      contents.push(
        toolbar,
        cs.length
          ? charts
          : dom("div", "empty", "No resource samples in this range."),
      );
    }
    if (parts) contents.push(parts);
    replaceWindowContent(pane, ...contents, facts);
    // A reused action can leave the pane before replaceWindowContent captures focus.
    if (focused?.isConnected && focused !== document.activeElement)
      focused.focus({ preventScroll: true });
    atLabel.hidden = selected == null;
    atLabel.textContent =
      selected == null ? "" : sampleDate.format((sample.at || selected) * 1000);
    renderTimeline();
    const pinnedChart =
      selected != null &&
      (cs.find(
        ([, key]) => key.replace(/Bytes$/, "") === (timeline.source || "cpu"),
      ) ||
        cs[0]);
    for (const [c, key] of cs)
      chart(c, h, key, timeline, selectSample, c === pinnedChart?.[0]);
  }
  w.refresh = async () => {
    w.updateIcon();
    if (w.tab === "Overview") await draw();
    else renderActions();
  };
  await draw();
}
function activityDescription(e, labels) {
  const c = e.change;
  if (!c && Array.isArray(e.data))
    return e.data.map((p) => p.name + " " + p.status).join(" · ");
  if (!c) return labels[e.type] || e.type;
  const state = (s) => s[0].toUpperCase() + s.slice(1);
  const transitions =
    c.from && c.from !== c.to ? state(c.from) + " → " + c.to : state(c.to);
  const cause =
    c.action === "oom"
      ? "out of memory"
      : c.action === "pause"
        ? "paused"
        : c.action === "unpause"
          ? "unpaused"
          : c.signal
            ? "signal " + c.signal
            : "";
  return [
    c.name !== e.serviceName && c.name,
    transitions,
    cause,
    c.exitCode != null && "exit " + c.exitCode,
  ]
    .filter(Boolean)
    .join(" · ");
}
async function eventsWindow(event) {
  const w = openWindow(
    "events",
    "Service activity",
    dom("span", "grip", "≋"),
    event,
  );
  const labels = {
    ServiceCreated: "Created",
    ServiceDeleted: "Deleted",
    ServiceConfigChanged: "Configuration applied",
    ServiceConfigStaged: "Configuration staged",
  };
  w.refresh = async () => {
    const scope = serviceScope();
    const nodes = app.nodes;
    const sources = [...nodes].filter(
      ([origin]) => scope === "*" || scope === origin,
    );
    const feeds = await Promise.allSettled(
      sources.map(([origin]) => api("events", {}, undefined, origin)),
    );
    if (nodes !== app.nodes || scope !== serviceScope()) return;
    const unavailable = [];
    const items = feeds
      .flatMap((feed, i) => {
        const host = sources[i][1].label;
        if (
          feed.status === "rejected" ||
          (feed.value != null && !Array.isArray(feed.value))
        ) {
          unavailable.push(host);
          return [];
        }
        return (feed.value || []).map((e) => ({ ...e, host }));
      })
      .sort((a, b) => Date.parse(a.time) - Date.parse(b.time));
    const rows = items
      .reverse()
      .map((e) =>
        dom(
          "div",
          "part",
          timeFormat.format(new Date(e.time)) +
            " · " +
            (app.multi ? e.host + " · " : "") +
            e.serviceName +
            " · " +
            activityDescription(e, labels),
        ),
      );
    if (unavailable.length)
      rows.unshift(
        dom(
          "div",
          "part muted",
          "Activity unavailable for " + unavailable.join(", "),
        ),
      );
    else if (!rows.length)
      rows.push(
        dom("div", "empty", "No service changes since the dashboard started."),
      );
    w.body.replaceChildren(...rows);
  };
  await w.refresh().catch(report);
}
$("#events").onclick = eventsWindow;
let chatAvailable = true,
  signedIn = false,
  startingChat = false;
const permissionModes = {
  ask: [
    "Ask for approval",
    "Ask before going outside the workspace or using the network.",
  ],
  auto: [
    "Approve for me",
    "Codex reviews approval requests and flags risky actions.",
  ],
  full: [
    "Full access",
    "Use the network and any files accessible to the host operator.",
  ],
};
function accessPicker(thread) {
  const label = thread ? "Chat access mode" : "New chat access mode";
  const { root, trigger, panel } = popup(label, "Access mode", "access-mode");
  panel.classList.add("access-options");
  let value = "",
    saving = false,
    revision = 0;
  function display(mode) {
    value = mode;
    trigger.textContent = (permissionModes[mode]?.[0] || "Access mode") + " ⌄";
    trigger.classList.toggle("full-access", mode === "full");
    trigger.title = label + " · " + (permissionModes[mode]?.[1] || "");
    trigger.setAttribute(
      "aria-label",
      label + " · " + (permissionModes[mode]?.[0] || "Loading"),
    );
    trigger.disabled = !mode || saving;
    for (const b of panel.children)
      b.setAttribute("aria-checked", String(b.dataset.mode === mode));
  }
  for (const [mode, [title, description]] of Object.entries(permissionModes)) {
    const option = button("", async () => {
      panel.hidePopover();
      if (saving) return;
      saving = true;
      revision++;
      display(value);
      try {
        const saved = await chat("mode", { thread, mode });
        display(saved);
        if (thread) await defaultPicker.refresh();
      } finally {
        saving = false;
        revision++;
        display(value);
        trigger.focus();
      }
    });
    option.setAttribute("role", "menuitemradio");
    option.dataset.mode = mode;
    option.append(dom("strong", "", title), dom("small", "", description));
    panel.append(option);
  }
  panel.setAttribute("role", "menu");
  display("");
  return {
    root,
    get mode() {
      return saving ? "" : value;
    },
    get revision() {
      return revision;
    },
    sync(mode, version) {
      if (!saving && version === revision) display(mode);
    },
    async refresh() {
      const version = revision;
      const mode = await chat("mode", { thread });
      this.sync(mode, version);
    },
  };
}
const defaultPicker = accessPicker("");
$(".compose-actions .send").before(defaultPicker.root);
const effortLabel = (s) =>
  ({ xhigh: "Extra high", minimal: "Minimal" })[s] ||
  (s ? s[0].toUpperCase() + s.slice(1) : "");
let catalogRequest;
function modelCatalog(refresh = false) {
  if (refresh || !catalogRequest)
    catalogRequest = chat("models").catch((e) => {
      catalogRequest = null;
      throw e;
    });
  return catalogRequest;
}
function modelPicker(thread) {
  const { root, trigger, panel } = popup(
    "Model and reasoning effort",
    "Model · Default",
    "model-trigger",
  );
  root.className = "model-control";
  panel.classList.add("model-options");
  const select = dom("select"),
    slider = dom("input"),
    effortTitle = dom("strong"),
    ticks = dom("datalist"),
    effort = dom("div", "effort-setting"),
    header = dom("div", "effort-heading");
  select.setAttribute("aria-label", "Model");
  slider.type = "range";
  slider.min = "0";
  slider.step = "1";
  ticks.id = panel.id + "-stops";
  slider.setAttribute("list", ticks.id);
  slider.setAttribute("aria-label", "Reasoning effort");
  const reset = button(
    "↺",
    () => choose(selectedModel(), selectedModel().defaultReasoningEffort),
    "Use the model’s default effort",
  );
  header.append(effortTitle, reset);
  effort.append(header, slider, ticks);
  panel.append(select, effort);
  let models = [],
    choice = null,
    confirmed = null,
    previewEffort = null,
    saving = false,
    version = 0;
  let defaults = {},
    threadEffective = {};
  const effective = () =>
    choice?.model ? choice : threadEffective.model ? threadEffective : defaults;
  const selectedModel = () =>
    models.find((m) => m.model === effective().model) ||
    models.find((m) => m.isDefault) ||
    models[0];
  function levels(m) {
    const list = m?.supportedReasoningEfforts || [];
    return list.length
      ? list
      : m?.defaultReasoningEffort
        ? [{ reasoningEffort: m.defaultReasoningEffort }]
        : [];
  }
  function preview(options, index) {
    const o = options[index];
    effortTitle.textContent = effortLabel(o?.reasoningEffort);
    slider.setAttribute("aria-valuetext", effortTitle.textContent);
    slider.title = o?.description || effortTitle.textContent;
  }
  function draw() {
    const m = selectedModel(),
      own = models.find((row) => row.model === choice?.model);
    const setting = effective();
    const name =
      models.find((row) => row.model === setting.model)?.displayName ||
      setting.model ||
      m?.displayName;
    const level = previewEffort || setting.effort || m?.defaultReasoningEffort;
    trigger.textContent = name
      ? [name, effortLabel(level)].filter(Boolean).join(" · ")
      : "Model · Default";
    trigger.title =
      trigger.textContent + " — Choose model and reasoning effort";
    trigger.setAttribute(
      "aria-label",
      "Model and reasoning effort · " + trigger.textContent,
    );
    select.replaceChildren();
    if (!thread) select.append(new Option("Host default", ""));
    for (const row of models)
      select.append(new Option(row.displayName || row.model, row.model));
    if (choice?.model && !own)
      select.append(new Option(choice.model + " (unavailable)", choice.model));
    select.value = choice?.model || (thread ? m?.model : "") || "";
    select.disabled = !choice || !models.length;
    const opts = levels(m);
    effort.hidden = !m || !opts.length || !!(choice?.model && !own);
    const index = Math.max(
      0,
      opts.findIndex((o) => o.reasoningEffort === level),
    );
    slider.max = String(Math.max(0, opts.length - 1));
    slider.value = String(index);
    slider.disabled = !choice || opts.length < 2;
    reset.disabled = !own || choice.effort === own.defaultReasoningEffort;
    ticks.replaceChildren(
      ...opts.map((o, i) => new Option(effortLabel(o.reasoningEffort), i)),
    );
    preview(opts, index);
  }
  async function refresh() {
    if (saving) return;
    const rev = ++version;
    const current = await chat("model", { thread });
    if (rev === version && !previewEffort) {
      confirmed = choice = current;
      draw();
    }
  }
  const sameChoice = (a, b) => a?.model === b?.model && a?.effort === b?.effort;
  async function choose(m, effort) {
    if (!choice) return;
    previewEffort = null;
    const next = { model: m?.model || "", effort: effort || "" };
    if (sameChoice(next, choice)) {
      draw();
      return;
    }
    version++;
    choice = next;
    draw();
    if (saving) return;
    saving = true;
    try {
      // Keep displaying the newest choice while serializing writes to the host.
      while (choice !== confirmed) {
        const sent = choice;
        try {
          confirmed = await chat("model", { thread, choice: sent });
        } catch (err) {
          if (choice !== sent) continue;
          choice = confirmed;
          draw();
          throw err;
        }
        if (choice === sent) {
          choice = confirmed;
          if (!sameChoice(sent, confirmed)) draw();
        }
      }
    } finally {
      saving = false;
      if (thread) void defaultModel.refresh().catch(report);
    }
  }
  select.onchange = () => {
    const m = models.find((row) => row.model === select.value);
    const sameEffort = levels(m).some(
      (o) => o.reasoningEffort === choice?.effort,
    );
    choose(m, sameEffort ? choice.effort : m?.defaultReasoningEffort).catch(
      report,
    );
  };
  slider.oninput = () => {
    const options = levels(selectedModel());
    const index = Number(slider.value);
    const value = options[index]?.reasoningEffort;
    previewEffort =
      value === (effective().effort || selectedModel()?.defaultReasoningEffort)
        ? null
        : value;
    preview(options, index);
  };
  slider.onpointercancel = () => {
    previewEffort = null;
    draw();
  };
  slider.onchange = () => {
    const m = selectedModel();
    choose(m, levels(m)[Number(slider.value)].reasoningEffort).catch(report);
  };
  panel.addEventListener("toggle", async () => {
    if (!panel.matches(":popover-open")) return;
    try {
      await Promise.all([
        refresh(),
        modelCatalog(true).then((rows) => {
          models = rows.models;
          defaults = rows.defaults;
          draw();
        }),
      ]);
    } catch (e) {
      report(e);
    }
  });
  return {
    root,
    refresh,
    async load() {
      await Promise.all([
        refresh(),
        modelCatalog().then((rows) => {
          models = rows.models;
          defaults = rows.defaults;
          draw();
        }),
      ]);
    },
    syncEffective(value) {
      if (
        value &&
        (value.model !== threadEffective.model ||
          value.effort !== threadEffective.effort)
      ) {
        threadEffective = value;
        draw();
      }
    },
    get choice() {
      return choice;
    },
    get saving() {
      return saving;
    },
  };
}
const defaultModel = modelPicker("");
$(".compose-actions .send").before(defaultModel.root);
const sheets = new Map();
let paneIDs = [""],
  focusedPane = 0,
  expandedChat = false,
  chatHeight = null,
  explicitDraft = false,
  threadState = {};
function dockSnapshot() {
  const threads = { ...threadState };
  for (const [id, w] of sheets) {
    const sc = w.scroller;
    if (!w.el.hidden && sc)
      w.scroll =
        sc.scrollHeight - sc.scrollTop - sc.clientHeight < 4
          ? null
          : sc.scrollTop;
    if (w.input?.value || w.scroll != null)
      threads[id] = { draft: w.input?.value, scroll: w.scroll };
    else delete threads[id];
  }
  return {
    panes: paneIDs,
    archivedPanes: paneIDs.filter((id) => sheets.get(id)?.archived),
    focus: focusedPane,
    expanded: expandedChat,
    height: chatHeight,
    draftOpen: $(".assistant").classList.contains("draft-open"),
    explicitDraft,
    threads,
  };
}
function readChatPreference(key) {
  if (!viewKey) return null;
  try {
    return localStorage.getItem(viewKey + ":chat:" + key);
  } catch {
    return null;
  }
}
function storeChatPreference(key, value) {
  if (!viewKey) return;
  try {
    const name = viewKey + ":chat:" + key;
    if (value == null) localStorage.removeItem(name);
    else localStorage.setItem(name, value);
  } catch {}
}
function rememberSelection() {
  const id = paneIDs[focusedPane];
  explicitDraft = !id || (explicitDraft && paneIDs.includes(""));
  storeChatPreference("last", id);
}
function restoreDock() {
  const old = (savedView.windows || []).filter((w) =>
    w.key?.startsWith("chat/"),
  );
  const state = savedView.chatDock;
  threadState =
    state?.threads ||
    Object.fromEntries(
      old.map((w) => [w.key.slice(5), { draft: w.draft, scroll: w.scroll }]),
    );
  const ids = state?.panes || old.slice(-2).map((w) => w.key.slice(5));
  paneIDs = [...new Set(ids)]
    .filter(
      (id) =>
        id === "" ||
        app.chats.some(
          (c) =>
            c.id === id &&
            c.archived === (state?.archivedPanes?.includes(id) ?? app.archived),
        ),
    )
    .slice(0, 2);
  const last = readChatPreference("last");
  explicitDraft = state?.explicitDraft === true || !!savedView.prompt;
  // Older tabs always opened on a blank composer, even with recent chats.
  const choosePrevious = !paneIDs.some(Boolean) && !explicitDraft;
  if (choosePrevious) {
    const previous =
      app.chats.find((c) => c.id === last && !c.archived) ||
      app.chats.find((c) => !c.archived);
    paneIDs = [last === "" ? "" : previous?.id || ""];
  }
  if (!paneIDs.length) paneIDs = [""];
  focusedPane = Math.min(state?.focus === 1 ? 1 : 0, paneIDs.length - 1);
  const selected = app.chats.find((c) => c.id === paneIDs[focusedPane]);
  if (selected && last !== "" && !app.chats.some((c) => c.id === last))
    storeChatPreference("last", selected.id);
  if ((!state || choosePrevious) && selected) {
    app.archived = selected.archived;
    renderChatList();
  }
  expandedChat = state?.expanded === true;
  $(".assistant").classList.toggle(
    "draft-open",
    state?.draftOpen ?? !!savedView.prompt,
  );
  const height = Number(readChatPreference("height") ?? state?.height);
  if (Number.isFinite(height) && height > 0) {
    chatHeight = height;
    $(".assistant").style.setProperty("--chat-height", height + "px");
  }
  for (const c of app.chats)
    if (paneIDs.includes(c.id)) conversation(c).catch(report);
  renderDock();
}
function dockFocus(index) {
  if (index < 0 || focusedPane === index) return;
  focusedPane = index;
  rememberSelection();
  renderDock();
}
function showPane(id, index = focusedPane) {
  const open = paneIDs.indexOf(id);
  if (open >= 0) focusedPane = open;
  else {
    paneIDs[index] = id;
    focusedPane = index;
  }
  rememberSelection();
  renderDock();
  const w = sheets.get(id);
  if (w) w.read?.();
}
function discardPane(id) {
  sheets.get(id)?.stopStream?.();
  sheets.get(id)?.el.remove();
  sheets.delete(id);
  delete threadState[id];
  const index = paneIDs.indexOf(id);
  if (index >= 0) paneIDs.splice(index, 1);
  const removedLastPane = !paneIDs.length;
  if (removedLastPane) {
    const next = app.chats.find((c) => c.id !== id && !c.archived);
    paneIDs = [next?.id || ""];
    focusedPane = 0;
    if (next) conversation(next, 0).catch(report);
  }
  focusedPane = Math.min(focusedPane, paneIDs.length - 1);
  if (removedLastPane && !paneIDs[0]) {
    explicitDraft = false;
    storeChatPreference("last", null);
  } else if (index >= 0) rememberSelection();
  renderDock();
}
function recentSplitChat() {
  return app.chats.find((c) => !c.archived);
}
function renderDock() {
  const dock = $(".assistant");
  dock.classList.toggle("draft-only", paneIDs.length === 1 && !paneIDs[0]);
  dock.classList.toggle("chat-expanded", expandedChat);
  dock.classList.toggle("chat-split", paneIDs.length === 2);
  function place(el, id, w) {
    const n = paneIDs.indexOf(id),
      wasHidden = el.hidden;
    if (w && !wasHidden && n < 0 && w.scroller) {
      const sc = w.scroller;
      w.scroll =
        sc.scrollHeight - sc.scrollTop - sc.clientHeight < 4
          ? null
          : sc.scrollTop;
    }
    el.hidden = n < 0;
    if (el.hidden) w?.stopStream?.();
    el.style.order = String(n);
    el.classList.toggle("second-pane", n === 1);
    el.classList.toggle("focused-pane", n === focusedPane);
    if (w && wasHidden && n >= 0 && w.scroller)
      w.scroller.scrollTop = w.scroll ?? w.scroller.scrollHeight;
  }
  place($("#draft-sheet"), "");
  for (const [id, w] of sheets) place(w.el, id, w);
  $("#compose-tab").hidden = paneIDs[focusedPane] === "";
  for (const [id, pressed, on, off] of [
    [
      "split-chat",
      paneIDs.length === 2,
      "Show focused chat only",
      "Split chat view",
    ],
    ["expand-chat", expandedChat, "Restore chat size", "Maximize chat area"],
  ]) {
    const b = document.getElementById(id);
    b.title = pressed ? on : off;
    b.setAttribute("aria-label", b.title);
    b.setAttribute("aria-pressed", String(pressed));
  }
  $("#split-chat").disabled =
    paneIDs.length === 1 && !paneIDs[0] && !recentSplitChat();
  for (const b of document.querySelectorAll(".chat-entry")) {
    b.classList.toggle("in-view", paneIDs.includes(b.dataset.thread));
    b.setAttribute(
      "aria-current",
      String(b.dataset.thread === paneIDs[focusedPane]),
    );
  }
  saveView();
}
function draftPane() {
  showPane("");
  $("#prompt").focus();
}
$("#compose-tab").onclick = draftPane;
function openDraft() {
  $(".assistant").classList.add("draft-open");
  saveView();
}
$("#prompt").addEventListener("focus", openDraft);
$("#compact-recents").onclick = () => {
  openDraft();
  $("#recent").click();
  $("#recent").focus();
};
$("#fold-chat").onclick = () => {
  $(".assistant").classList.remove("draft-open");
  $("#compact-recents").focus({ preventScroll: true });
  saveView();
};
for (const event of ["pointerdown", "focusin"])
  $("#chat-stage").addEventListener(event, (e) => {
    const el = e.target.closest(".chat-sheet");
    if (el) dockFocus(paneIDs.indexOf(el.dataset.thread || ""));
  });
$("#expand-chat").onclick = () => {
  expandedChat = !expandedChat;
  renderDock();
};
resizeChatArea(
  $(".assistant"),
  $("#chat-resizer"),
  (height) => {
    chatHeight = height;
    $(".assistant").style.setProperty("--chat-height", height + "px");
    if (expandedChat) {
      expandedChat = false;
      renderDock();
    }
  },
  () => {
    if (chatHeight != null) storeChatPreference("height", chatHeight);
    saveView();
  },
);
$("#split-chat").onclick = () => {
  if (paneIDs.length === 2) {
    paneIDs = [paneIDs[focusedPane]];
    focusedPane = 0;
    rememberSelection();
    renderDock();
    return;
  }
  const next = paneIDs[0] ? null : recentSplitChat();
  if (!next && !paneIDs[0]) return;
  paneIDs.push(next?.id || "");
  focusedPane = 1;
  rememberSelection();
  if (next) conversation(next).catch(report);
  renderDock();
};
let chatListSignature = "",
  chatListRequest = 0,
  chatListApplied = 0;
async function listChats() {
  const request = ++chatListRequest;
  const chats = await chat("list");
  if (request < chatListApplied) return;
  chatListApplied = request;
  app.chats = chats;
  chatAvailable = true;
  for (const c of app.chats) {
    const w = sheets.get(c.id);
    if (!w) continue;
    if (w.archived !== c.archived) {
      discardPane(c.id);
      continue;
    }
    w.name.textContent = c.title;
    w.el.setAttribute("aria-label", c.title);
    w.input?.setAttribute("aria-label", "Reply to " + c.title);
  }
  renderChatList();
  renderDock();
}
const chatPaths = {
  pin: "M8 3h8l-1 3v5l3 3v2H6v-2l3-3V6z M12 16v6",
  archive: "M4 4h16v5H4z M5.5 9v10h13V9 M10 12h4",
  restore: "M4 4h16v5H4z M5.5 9v10h13V9 M12 16v-5m-2 2 2-2 2 2",
  delete: "M3 6h18 M9 6V3h6v3 M5 6l1 15h12l1-15 M10 10v7 M14 10v7",
};
async function changeChat(c, action) {
  if (
    action === "delete" &&
    !confirm(`Permanently delete “${c.title}”? This cannot be undone.`)
  )
    return;
  await chat(action, { thread: c.id });
  if (action === "delete") discardPane(c.id);
  await listChats();
}
function chatRow(c) {
  const row = dom("div", "chat-row"),
    b = button(c.title, () => conversation(c));
  b.className = "chat-entry";
  b.title = c.title;
  row.dataset.thread = b.dataset.thread = c.id;
  row.append(b);
  function action(kind, label, command = kind) {
    const control = button(
      "",
      async () => {
        if (control.getAttribute("aria-disabled") === "true") return;
        control.setAttribute("aria-disabled", "true");
        try {
          await changeChat(c, command);
        } finally {
          control.removeAttribute("aria-disabled");
        }
      },
      label + " chat",
    );
    control.dataset.action = kind;
    control.className = "chat-action";
    control.setAttribute("aria-label", label + " chat · " + c.title);
    const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    svg.setAttribute("viewBox", "0 0 24 24");
    svg.setAttribute("aria-hidden", "true");
    const path = document.createElementNS(svg.namespaceURI, "path");
    path.setAttribute("d", chatPaths[kind]);
    if (kind === "pin") path.setAttribute("transform", "rotate(40 12 12)");
    svg.append(path);
    control.append(svg);
    row.append(control);
    return control;
  }
  if (!c.archived) {
    const pin = action(
      "pin",
      c.pinned ? "Unpin" : "Pin",
      c.pinned ? "unpin" : "pin",
    );
    pin.setAttribute("aria-pressed", String(c.pinned));
  }
  action(
    c.archived ? "restore" : "archive",
    c.archived ? "Restore" : "Archive",
    c.archived ? "unarchive" : "archive",
  );
  if (c.archived) action("delete", "Permanently delete");
  return row;
}
function renderChatList() {
  $("#recent").classList.toggle("current", !app.archived);
  $("#archived").classList.toggle("current", app.archived);
  const rows = app.chats
    .filter((c) => c.archived === app.archived)
    .sort((a, b) => Number(b.pinned) - Number(a.pinned));
  const signature = JSON.stringify([
    app.archived,
    rows.map((c) => [c.id, c.title, c.pinned]),
  ]);
  if (signature !== chatListSignature) {
    const focused = document.activeElement.closest("#chats .chat-row");
    const action = document.activeElement.dataset.action;
    const index = focused ? [...$("#chats").children].indexOf(focused) : -1;
    const items = rows.map(chatRow);
    $("#chats").replaceChildren(
      ...(items.length
        ? items
        : [
            dom(
              "div",
              "empty",
              app.archived ? "No archived chats" : "No recent chats",
            ),
          ]),
    );
    if (focused) {
      const same = items.find(
        (el) => el.dataset.thread === focused.dataset.thread,
      );
      const row = same || items[Math.min(index, items.length - 1)];
      row?.querySelector(".chat-entry").focus({ preventScroll: true });
      const target =
        row?.querySelector(
          action && same ? '[data-action="' + action + '"]' : ".chat-entry",
        ) ||
        row?.querySelector(".chat-entry") ||
        $(app.archived ? "#archived" : "#recent");
      target.focus({ preventScroll: true });
    }
    chatListSignature = signature;
  }
}
function submitOnEnter(input, form) {
  input.onkeydown = (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      form.requestSubmit();
    }
  };
}
$("#prompt").oninput = () =>
  ($("#send").disabled =
    startingChat || !signedIn || !chatAvailable || !$("#prompt").value.trim());
submitOnEnter($("#prompt"), $("#composer"));
for (const [id, archived] of [
  ["#recent", false],
  ["#archived", true],
])
  $(id).onclick = () => {
    app.archived = archived;
    $("#recent").classList.toggle("current", !archived);
    $("#archived").classList.toggle("current", archived);
    listChats().catch(report);
  };
async function accountStatus() {
  signedIn = (await chat("account")).signedIn;
  $("#auth-hint").hidden = signedIn;
  $("#prompt").dispatchEvent(new Event("input"));
}
$("#composer").onsubmit = async (e) => {
  e.preventDefault();
  const text = $("#prompt").value.trim();
  if (
    !text ||
    $("#send").disabled ||
    !defaultPicker.mode ||
    defaultModel.saving
  )
    return;
  const input = $("#prompt"),
    draft = $("#draft-transcript");
  startingChat = true;
  let bubble,
    accepted = false;
  try {
    const screen = screenContext();
    draft.hidden = false;
    bubble = outgoingMessage(input, text, draft);
    const { id, turnId, title } = await chat("new", {
      text,
      mode: defaultPicker.mode,
      choice: defaultModel.choice,
      screen,
    });
    accepted = true;
    const target = paneIDs.indexOf("");
    if (target >= 0) {
      const thread = app.chats.find((t) => t.id === id) || {
        id,
        title: title || text,
        archived: false,
      };
      await conversation(thread, target, {
        bubble,
        turnId: turnId || "",
        seen: new Set(),
      });
    }
    await listChats();
  } catch (e) {
    if (bubble && !accepted) restoreMessage(input, text);
    report(e);
    Promise.all([
      listChats(),
      defaultPicker.refresh(),
      defaultModel.refresh(),
    ]).catch(() => {});
  } finally {
    draft.replaceChildren();
    draft.hidden = true;
    startingChat = false;
    input.readOnly = false;
    input.dispatchEvent(new Event("input"));
  }
};
function outgoingMessage(input, text, transcript) {
  const bubble = dom("div", "message user sending", text);
  bubble.title = "Sending…";
  transcript.append(bubble);
  transcript.scrollTop = transcript.scrollHeight;
  input.value = "";
  input.readOnly = true;
  input.dispatchEvent(new Event("input"));
  return bubble;
}
function restoreMessage(input, text) {
  input.value = input.value ? text + "\n\n" + input.value : text;
  input.dispatchEvent(new Event("input"));
}
function appendMessageMarkup(message, text) {
  // Build text, code and links with DOM nodes. Model output is untrusted.
  const tokens =
    /`{3}[^\n]*\n([\s\S]*?)`{3}|`([^`\n]+)`|\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\(([^)\s]+)\)/g;
  let offset = 0;
  for (const match of text.matchAll(tokens)) {
    message.append(text.slice(offset, match.index));
    offset = match.index + match[0].length;
    if (match[1] !== undefined) message.append(dom("pre", "", match[1]));
    else if (match[2]) message.append(dom("code", "", match[2]));
    else if (match[3]) {
      const strong = dom("strong");
      appendMessageMarkup(strong, match[3]);
      message.append(strong);
    } else if (/^https?:\/\//i.test(match[5])) {
      const a = dom("a");
      appendMessageMarkup(a, match[4]);
      a.href = match[5];
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      message.append(a);
    } else message.append(dom("code", "", match[5]));
  }
  message.append(text.slice(offset));
}
function agentMessage(text, message = dom("div", "message")) {
  if (message.sourceText !== text) {
    const content = document.createDocumentFragment();
    appendMessageMarkup(content, text);
    message.replaceChildren(content);
    message.sourceText = text;
  }
  return message;
}
function renderTurn(turn, live) {
  const block = dom("div", "turn"),
    trace = dom("details", "activity");
  block.dataset.turn = turn.id;
  const summary = dom("summary"),
    tail = dom("pre", "trace-tail"),
    steps = [];
  trace.append(summary, tail);
  const running = turn.status === "inProgress";
  let commands = 0;
  for (const item of turn.items || []) {
    if (item.type === "userMessage") {
      block.append(
        dom(
          "div",
          "message user",
          (item.content || [])
            .filter((v, i) => i === 0 || !v.text?.startsWith(screenPrefix))
            .map((v) => v.text || "")
            .join("\n"),
        ),
      );
      continue;
    }
    if (!trace.parentNode) block.append(trace);
    let step = "";
    switch (item.type) {
      case "agentMessage":
        if (item.phase === "commentary") step = item.text;
        else {
          const reply = agentMessage(item.text || live[item.id] || "");
          reply.dataset.item = item.id;
          block.append(reply);
        }
        break;
      case "commandExecution":
        commands++;
        step = ["$ " + item.command, item.aggregatedOutput]
          .filter(Boolean)
          .join("\n");
        break;
      case "fileChange":
        step = (item.changes || []).map((c) => "Edit " + c.path).join("\n");
        break;
      case "reasoning":
        step = (item.summary || []).join("\n");
        break;
      case "plan":
        step = item.text;
        break;
      default:
        step = item.tool ? "Tool · " + item.tool : "";
    }
    if (step) steps.push(step);
  }
  if (!trace.parentNode) block.append(trace);
  trace.hidden = !steps.length;
  summary.textContent = running
    ? "Working…"
    : commands
      ? "Ran " + commands + " command" + (commands === 1 ? "" : "s")
      : "Work details";
  tail.textContent = steps
    .map((s) => s.slice(-1000))
    .slice(-5)
    .join("\n")
    .trimEnd()
    .split("\n")
    .slice(-5)
    .join("\n");
  trace.open = running;
  trace.classList.toggle("working", running);
  if (!running) {
    // Build longer output only on demand, after completion.
    tail.remove();
    trace.ontoggle = () => {
      if (trace.open && !trace.querySelector("pre"))
        trace.append(dom("pre", "trace-history", steps.join("\n\n")));
    };
  }
  if (turn.error)
    block.append(dom("div", "error", turn.error.message || "Turn failed"));
  return block;
}
function pendingControls(request, id, refresh) {
  const box = dom("div", "approval"),
    d = request.details;
  const respond = async (allow, answers) => {
    await chat("respond", { thread: id, request: request.id, allow, answers });
    await refresh();
  };
  if (request.method.endsWith("requestUserInput")) {
    const inputs = [];
    for (const q of d.questions || []) {
      const label = dom("label", "", q.question),
        input = dom("input");
      input.setAttribute("aria-label", q.question);
      label.append(input);
      box.append(label);
      inputs.push([q.id, input]);
    }
    box.append(
      button("Answer", () =>
        respond(
          true,
          Object.fromEntries(inputs.map(([key, el]) => [key, el.value])),
        ),
      ),
    );
  } else {
    box.append(
      dom("strong", "", "Approval requested"),
      dom(
        "pre",
        "",
        [
          d.command,
          d.cwd,
          d.reason,
          d.grantRoot,
          d.permissions ? JSON.stringify(d.permissions, null, 2) : "",
        ]
          .filter(Boolean)
          .join("\n"),
      ),
      button("Allow once", () => respond(true)),
      button("Decline", () => respond(false)),
    );
  }
  return box;
}
async function conversation(c, target = focusedPane, outgoing = null) {
  if (!c) return;
  if (sheets.has(c.id)) {
    if (outgoing) sheets.get(c.id).attachOutgoing(outgoing);
    showPane(c.id, target);
    return;
  }
  const el = dom("div", "chat-sheet"),
    name = dom("strong", "pane-title", c.title),
    body = dom("div", "chat-body");
  el.dataset.thread = c.id;
  el.setAttribute("role", "region");
  el.setAttribute("aria-label", c.title);
  el.append(name, body);
  $("#chat-stage").append(el);
  const w = {
    el,
    name,
    body,
    archived: c.archived,
    scroll: threadState[c.id]?.scroll,
  };
  sheets.set(c.id, w);
  const transcript = dom("div", "conversation"),
    pending = dom("div"),
    status = dom("div", "muted"),
    actions = dom("div", "buttons");
  const form = dom("form", "reply"),
    input = dom("textarea");
  w.scroller = transcript;
  w.attachOutgoing = (message) => {
    outgoing = message;
    transcript.append(message.bubble);
    transcript.scrollTop = transcript.scrollHeight;
  };
  if (outgoing) w.attachOutgoing(outgoing);
  let savedScroll = w.scroll;
  w.input = input;
  input.value = threadState[c.id]?.draft || "";
  input.rows = 1;
  input.placeholder = "Reply…";
  input.setAttribute("aria-label", "Reply to " + c.title);
  const send = dom("button", "send", "↑");
  send.title = "Send reply";
  form.append(input);
  submitOnEnter(input, form);
  w.body.append(transcript, pending, status, form);
  (c.archived ? w.body : form).append(actions);
  let active = "",
    reading = false,
    signature = "",
    seenTurns = new Set(),
    pendingSignature = "",
    sending = false;
  const stop = button("Stop", async () => {
    await chat("interrupt", { thread: c.id, turn: active });
    await read();
  });
  const picker = accessPicker(c.id);
  if (!c.archived) actions.append(picker.root);
  actions.append(stop);
  const model = modelPicker(c.id);
  if (!c.archived) {
    actions.append(model.root, send);
    model.load().catch(report);
  }
  if (c.archived)
    actions.append(button("Delete…", () => changeChat(c, "delete")));
  form.hidden = c.archived;
  let source = null,
    streamTurn = "",
    idleTurn = "",
    frame = null,
    paint = 0;
  w.stopStream = () => {
    source?.close();
    source = null;
    streamTurn = "";
    frame = null;
    if (paint) cancelAnimationFrame(paint);
    paint = 0;
  };
  function paintFrame() {
    paint = 0;
    if (!frame || frame.turn !== active) return;
    const block = transcript.querySelector(
      '[data-turn="' + CSS.escape(active) + '"]',
    );
    if (!block) return;
    const atBottom =
      transcript.scrollHeight - transcript.scrollTop - transcript.clientHeight <
      36;
    const trace = block.querySelector(".activity"),
      tail = trace?.querySelector(".trace-tail");
    if (tail && frame.tail) {
      trace.hidden = false;
      const text = frame.tail.trimEnd().split("\n").slice(-5).join("\n");
      if (tail.textContent !== text) tail.textContent = text;
      trace.querySelector("summary").textContent = frame.final
        ? "Work details"
        : frame.label || "Working…";
      if (frame.final && !trace.dataset.finished) {
        trace.open = false;
        trace.dataset.finished = "1";
      }
    }
    if (frame.item && frame.answer) {
      let message = block.querySelector(
        '[data-item="' + CSS.escape(frame.item) + '"]',
      );
      if (!message) {
        message = dom("div", "message");
        message.dataset.item = frame.item;
        block.append(message);
      }
      agentMessage(frame.answer, message);
    }
    if (atBottom) transcript.scrollTop = transcript.scrollHeight;
  }
  function watch() {
    if (!active || w.el.hidden || !w.el.isConnected) {
      w.stopStream();
      return;
    }
    if (idleTurn === active || (source && streamTurn === active)) return;
    w.stopStream();
    streamTurn = active;
    source = new EventSource(
      "/dashboard/chat/stream?thread=" + encodeURIComponent(c.id),
    );
    source.onmessage = (event) => {
      if (event.target !== source) return;
      const next = JSON.parse(event.data);
      if (next.turn !== active) return;
      if (next.append)
        next.answer = (frame?.answer || "") + (next.answer || "");
      frame = next;
      if (!paint) paint = requestAnimationFrame(paintFrame);
    };
    source.addEventListener("idle", (event) => {
      if (event.target !== source) return;
      idleTurn = streamTurn;
      w.stopStream();
      read();
    });
  }
  async function read() {
    if (reading || !w.el.isConnected) return;
    reading = true;
    try {
      const version = picker.revision;
      const data = await chat("read", { thread: c.id });
      picker.sync(data.mode, version);
      model.syncEffective(data.effective);
      // An older read can arrive between Send and its acknowledgement.
      if (outgoing?.turnId === null) return;
      const turns = data.turns || [],
        previous = active;
      const current = turns.findLast((t) => t.status === "inProgress");
      active = current?.id || "";
      const echoed =
        outgoing &&
        turns.some(
          (t) =>
            (outgoing.turnId
              ? t.id === outgoing.turnId
              : !outgoing.seen.has(t.id)) &&
            t.items?.some(
              (i) =>
                i.type === "userMessage" &&
                (outgoing.turnId ||
                  i.content?.some(
                    (item) => item.text === outgoing.bubble.textContent,
                  )),
            ),
        );
      seenTurns = new Set(turns.map((t) => t.id));
      if (echoed) outgoing = null;
      const next = JSON.stringify([turns, data.live]);
      if (next !== signature || echoed) {
        const bottom =
            transcript.scrollHeight -
              transcript.scrollTop -
              transcript.clientHeight <
            35,
          existing = new Map(
            [...transcript.querySelectorAll(".turn")].map((el) => [
              el.dataset.turn,
              el,
            ]),
          );
        for (const t of turns) {
          const old = existing.get(t.id),
            key =
              JSON.stringify(t) +
              (t.status === "inProgress" && !source
                ? JSON.stringify(data.live)
                : "");
          if (old?.signature === key) continue;
          const el = renderTurn(t, data.live || {});
          el.signature = key;
          if (old) {
            if (old.dataset.status === t.status) {
              const prior = old.querySelector("details"),
                next = el.querySelector("details");
              if (prior && next && !prior.hidden) next.open = prior.open;
            }
            old.replaceWith(el);
          } else
            transcript.insertBefore(
              el,
              outgoing?.bubble.parentNode === transcript
                ? outgoing.bubble
                : null,
            );
          el.dataset.status = t.status;
        }
        if (echoed) transcript.querySelector(".sending")?.remove();
        paintFrame();
        if (savedScroll != null) transcript.scrollTop = savedScroll;
        else if (bottom) transcript.scrollTop = transcript.scrollHeight;
        savedScroll = null;
        signature = next;
      }
      const ps = JSON.stringify(data.pending);
      if (ps !== pendingSignature) {
        pending.replaceChildren(
          ...(data.pending || []).map((p) => pendingControls(p, c.id, read)),
        );
        pendingSignature = ps;
      }
      watch();
      status.textContent =
        active && !transcript.querySelector(".activity.working:not([hidden])")
          ? "Working…"
          : "";
      stop.hidden = !active;

      send.disabled = !!active || sending || !!outgoing;
      if (previous && !active) refresh().catch(report);
    } catch (e) {
      status.textContent = e.message;
    } finally {
      reading = false;
    }
  }
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (
      active ||
      sending ||
      outgoing ||
      !input.value.trim() ||
      !picker.mode ||
      model.saving
    )
      return;
    const text = input.value;
    sending = true;
    send.disabled = true;
    try {
      const screen = screenContext();
      outgoing = {
        bubble: outgoingMessage(input, text, transcript),
        turnId: null,
        seen: seenTurns,
      };
      const { turnId } = await chat("send", {
        thread: c.id,
        text,
        screen,
        mode: picker.mode,
        choice: model.choice,
      });
      outgoing.turnId = turnId || "";
      input.readOnly = false;
      await read();
    } catch (e) {
      if (outgoing) {
        outgoing.bubble.remove();
        outgoing = null;
        restoreMessage(input, text);
      }
      report(e);
      await Promise.all([read(), model.refresh().catch(report)]);
    } finally {
      input.readOnly = false;
      sending = false;
      send.disabled = !!active || !!outgoing;
    }
  };
  let lastPoll = 0;
  w.poll = () => {
    if (
      outgoing ||
      Date.now() - lastPoll >=
        (active ? (source?.readyState === 1 ? 3000 : 1000) : 15000)
    ) {
      lastPoll = Date.now();
      return read();
    }
  };
  if (ready) showPane(c.id, target);
  w.read = read;
  await read();
}
async function boot() {
  const inv = await api("inventory");
  if (!inv.at) {
    setTimeout(startDashboard, 1000);
    return;
  }
  restoreView(inv.viewer);
  await refresh(inv);
  if (!app.selected && !app.sample.at)
    setTimeout(() => refresh().catch(report), 2000);
  try {
    if (inv.readOnly)
      throw Object.assign(new Error("Read-only dashboard"), { status: 403 });
    await Promise.all([listChats(), defaultPicker.refresh(), accountStatus()]);
    defaultModel.load().catch(report);
    $("#prompt").value = savedView.prompt || "";
    $("#prompt").dispatchEvent(new Event("input"));
  } catch (e) {
    chatAvailable = false;
    if (e.status === 403) {
      $(".assistant").hidden = true;
    }
    $(".assistant").classList.remove("draft-only");
    $("#chats").textContent = e.message;
    $("#prompt").disabled = true;
  }
  const views = Array.isArray(savedView.windows) ? savedView.windows : [];
  if (chatAvailable) restoreDock();
  const jobs = views.map((v) => {
    if (v?.key === "hardware") return hardwareWindow();
    if (v?.key === "storage") return storageWindow();
    if (v?.key?.startsWith("host/") && Object.hasOwn(hostNames, v.key.slice(5)))
      return metricWindow(v.key.slice(5));
    if (v?.key === "events") return eventsWindow();
    if (v?.key?.startsWith("service/")) {
      const name = v.key.slice(8);
      const svc =
        app.services.find((s) => serviceKey(s) === name) ||
        (app.selected &&
          serviceKey({ host: app.host, name: name.split("@")[0] }) === name &&
          app.sample.values[name.split("@")[0]] && {
            host: app.host,
            hostLabel: app.nodes.get(app.host).label,
            name: name.split("@")[0],
            type: "",
            info: {},
            historical: true,
          });
      if (svc) return serviceWindow(svc);
    }
  });
  ready = true;
  if (Number.isFinite(savedView.scroll)) scrollTo(0, savedView.scroll);
  savedView = {};
  await Promise.all(jobs);
}
new ResizeObserver(([entry]) => {
  $(".assistant").style.setProperty(
    "--host-height",
    Math.ceil(entry.borderBoxSize[0].blockSize) + "px",
  );
}).observe($(".host"));
new ResizeObserver(() => {
  renderHostCharts();
}).observe($(".metrics"));
setInterval(() => {
  if (!document.hidden && ready && !chartHost.trigger.disabled) {
    refresh().catch(report);
    if (chatAvailable) {
      listChats().catch(report);
      accountStatus().catch(report);
    }
  }
}, 15000);
setInterval(() => {
  if (!document.hidden) for (const id of paneIDs) sheets.get(id)?.poll?.();
}, 1500);
function startDashboard() {
  boot().catch((e) => {
    report(e);
    if (!ready && e.status !== 403) setTimeout(startDashboard, 3000);
  });
}
startDashboard();
