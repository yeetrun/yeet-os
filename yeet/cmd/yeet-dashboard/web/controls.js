// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

export function popup(label, glyph, className) {
  const root = document.createElement("span");
  const trigger = document.createElement("button");
  const panel = document.createElement("div");
  trigger.type = "button";
  trigger.className = className;
  trigger.textContent = glyph;
  trigger.title = label;
  trigger.setAttribute("aria-label", label);
  trigger.setAttribute("aria-expanded", "false");
  panel.popover = "auto";
  panel.className = "control-popup";
  panel.setAttribute("role", "group");
  panel.setAttribute("aria-label", label);
  panel.id = "choices-" + crypto.randomUUID();
  trigger.popoverTargetElement = panel;
  panel.addEventListener("toggle", () => {
    const open = panel.matches(":popover-open");
    trigger.setAttribute("aria-expanded", String(open));
    if (!open) return;
    const rect = trigger.getBoundingClientRect();
    panel.style.left =
      Math.max(4, Math.min(rect.left, innerWidth - panel.offsetWidth - 4)) +
      "px";
    panel.style.top =
      (rect.bottom + 4 + panel.offsetHeight <= innerHeight
        ? rect.bottom + 4
        : Math.max(4, rect.top - panel.offsetHeight - 4)) + "px";
  });
  root.append(trigger, panel);
  return { root, trigger, panel };
}

const tiles = {
  "Left half": [0, 0, 0.5, 1],
  "Right half": [0.5, 0, 0.5, 1],
  "Top half": [0, 0, 1, 0.5],
  "Bottom half": [0, 0.5, 1, 0.5],
  "Top left quarter": [0, 0, 0.5, 0.5],
  "Top right quarter": [0.5, 0, 0.5, 0.5],
  "Bottom left quarter": [0, 0.5, 0.5, 0.5],
  "Bottom right quarter": [0.5, 0.5, 0.5, 0.5],
};
function tileRect(name) {
  const [x, y, width, height] = tiles[name];
  return {
    left: Math.round(x * innerWidth),
    top: Math.round(y * innerHeight),
    width: Math.round((x + width) * innerWidth) - Math.round(x * innerWidth),
    height:
      Math.round((y + height) * innerHeight) - Math.round(y * innerHeight),
  };
}
function rectStyle(el, rect) {
  for (const [key, value] of Object.entries(rect)) el.style[key] = value + "px";
}
function targetAt(x, y) {
  const left = x <= 24,
    right = x >= innerWidth - 24,
    top = y <= 24,
    bottom = y >= innerHeight - 24;
  const cornerX =
    x < innerWidth * 0.22 ? "left" : x > innerWidth * 0.78 ? "right" : "";
  const cornerY =
    y < innerHeight * 0.22 ? "Top" : y > innerHeight * 0.78 ? "Bottom" : "";
  if ((left || right || top || bottom) && cornerX && cornerY)
    return cornerY + " " + cornerX + " quarter";
  if (left) return "Left half";
  if (right) return "Right half";
  if (top) return "Top half";
  if (bottom) return "Bottom half";
  return "";
}
const bound = (v, min, max) => Math.max(min, Math.min(v, max));

function hitsSelectableText(target, x, y) {
  const caret = document.caretPositionFromPoint?.(x, y);
  const node =
    caret?.offsetNode || document.caretRangeFromPoint?.(x, y)?.startContainer;
  if (
    node?.nodeType !== Node.TEXT_NODE ||
    !node.textContent.trim() ||
    !target.contains(node) ||
    getComputedStyle(node.parentElement).userSelect === "none"
  )
    return false;
  // Caret hit-testing can return the nearest text even over an empty area.
  const text = document.createRange();
  text.selectNodeContents(node);
  return [...text.getClientRects()].some(
    (rect) =>
      x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom,
  );
}

export function windowGeometry(el, head, saved, changed) {
  let tile = "",
    floating = null,
    gesture = null;
  const menu = popup("Arrange window", "", "arrange-window");
  const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  icon.setAttribute("width", "16");
  icon.setAttribute("height", "16");
  icon.setAttribute("aria-hidden", "true");
  const shape = document.createElementNS(icon.namespaceURI, "use");
  shape.setAttribute("href", "#arrange-windows");
  icon.append(shape);
  menu.trigger.append(icon);
  const grid = document.createElement("div");
  grid.className = "tile-grid";
  const restore = document.createElement("button");
  restore.type = "button";
  restore.textContent = "Restore floating size";
  const guide = document.createElement("div");
  guide.className = "snap-guide";
  guide.hidden = true;
  const closeMenu = () => menu.panel.hidePopover();

  function saveFloating() {
    return {
      left: el.style.left,
      top: el.style.top,
      width: el.style.width,
      height: el.style.height,
    };
  }
  function unsnap() {
    if (!tile) return;
    tile = "";
    Object.assign(el.style, floating);
    floating = null;
    el.classList.toggle("sized", !!el.style.height);
    restore.disabled = true;
    clamp();
  }
  function snap(name) {
    if (!tile) floating = saveFloating();
    tile = name;
    restore.disabled = false;
    el.classList.add("sized");
    rectStyle(el, tileRect(tile));
  }
  restore.onclick = () => {
    unsnap();
    changed();
    closeMenu();
    menu.trigger.focus();
  };
  restore.disabled = true;
  for (const [name, [x, y, width, height]] of Object.entries(tiles)) {
    const b = document.createElement("button");
    b.type = "button";
    b.title = name;
    b.setAttribute("aria-label", name);
    const frame = document.createElement("span"),
      fill = document.createElement("i");
    frame.className = "tile-icon";
    Object.assign(fill.style, {
      left: x * 100 + "%",
      top: y * 100 + "%",
      width: width * 100 + "%",
      height: height * 100 + "%",
    });
    frame.append(fill);
    b.append(frame);
    b.onclick = () => {
      snap(name);
      changed();
      closeMenu();
      menu.trigger.focus();
    };
    grid.append(b);
  }
  menu.panel.append(grid, restore);
  head.querySelector("strong").after(menu.root);

  function clamp() {
    if (gesture || !el.isConnected || el.hidden) return;
    if (tile) {
      rectStyle(el, tileRect(tile));
      return;
    }
    if (el.style.height && parseFloat(el.style.height) > innerHeight)
      el.style.height = innerHeight + "px";
    if (el.style.width && parseFloat(el.style.width) > innerWidth)
      el.style.width = innerWidth + "px";
    rectStyle(el, {
      left: bound(el.offsetLeft, 0, innerWidth - el.offsetWidth),
      top: bound(el.offsetTop, 0, innerHeight - el.offsetHeight),
    });
  }
  function resize(rect, edge, dx, dy) {
    const minW = Math.min(240, innerWidth),
      minH = Math.min(115, innerHeight);
    let { left, top, right, bottom } = rect;
    if (edge.includes("w")) left = bound(left + dx, 0, right - minW);
    if (edge.includes("e"))
      right = bound(right + dx, Math.min(innerWidth, left + minW), innerWidth);
    if (edge.includes("n")) top = bound(top + dy, 0, bottom - minH);
    if (edge.includes("s"))
      bottom = bound(
        bottom + dy,
        Math.min(innerHeight, top + minH),
        innerHeight,
      );
    tile = "";
    floating = null;
    restore.disabled = true;
    el.classList.add("sized");
    rectStyle(el, { left, top, width: right - left, height: bottom - top });
  }
  function start(e, edge) {
    if (!e.isPrimary || e.button !== 0 || gesture) return;
    if (!edge) {
      if (
        e.target.closest(
          "button,a,input,select,textarea,label,summary,canvas,[contenteditable],[tabindex]:not(.win),.control-popup,.ssh-pane",
        )
      )
        return;
      if (
        !head.contains(e.target) &&
        (e.pointerType === "touch" ||
          hitsSelectableText(e.target, e.clientX, e.clientY))
      )
        return;
    }
    const target = e.currentTarget,
      rect = el.getBoundingClientRect();
    const downX = e.clientX,
      downY = e.clientY;
    let grabX = downX - rect.left,
      grabY = downY - rect.top,
      started = false,
      destination = "";
    gesture = clearGesture;
    if (edge === "se") target.focus({ preventScroll: true });
    target.setPointerCapture(e.pointerId);
    e.preventDefault();
    function move(m) {
      if (m.pointerId !== e.pointerId) return;
      const dx = m.clientX - downX,
        dy = m.clientY - downY;
      if (!started && Math.hypot(dx, dy) < 4) return;
      if (!started && !edge && tile) {
        const fraction = grabX / rect.width;
        unsnap();
        grabX = el.offsetWidth * fraction;
      }
      started = true;
      if (edge) {
        resize(rect, edge, dx, dy);
        return;
      }
      rectStyle(el, {
        left: bound(m.clientX - grabX, 0, innerWidth - el.offsetWidth),
        top: bound(m.clientY - grabY, 0, innerHeight - el.offsetHeight),
      });
      destination = targetAt(m.clientX, m.clientY);
      if (destination) {
        if (!guide.isConnected) document.body.append(guide);
        rectStyle(guide, tileRect(destination));
        guide.style.zIndex = el.style.zIndex;
      }
      guide.hidden = !destination;
    }
    function finish(event) {
      if (event.pointerId !== e.pointerId) return;
      // A fast drag may deliver its last coordinates only with pointerup.
      if (event.type === "pointerup") {
        move(event);
        if (started && destination) snap(destination);
      }
      clearGesture();
      clamp();
      changed();
    }
    function clearGesture() {
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", finish);
      window.removeEventListener("pointercancel", finish);
      target.removeEventListener("lostpointercapture", finish);
      guide.remove();
      gesture = null;
    }
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", finish);
    window.addEventListener("pointercancel", finish);
    target.addEventListener("lostpointercapture", finish);
  }
  const startMove = (e) => start(e, "");
  el.addEventListener("pointerdown", startMove);
  for (const edge of ["n", "s", "e", "w", "ne", "nw", "se", "sw"]) {
    const handle = document.createElement("span");
    handle.className = "resize-edge edge-" + edge;
    handle.onpointerdown = (e) => start(e, edge);
    if (edge === "se") {
      handle.tabIndex = 0;
      handle.setAttribute("role", "button");
      handle.setAttribute("aria-label", "Resize window with arrow keys");
      handle.onkeydown = (e) => {
        const delta = {
          ArrowRight: [16, 0],
          ArrowLeft: [-16, 0],
          ArrowUp: [0, -16],
          ArrowDown: [0, 16],
        }[e.key];
        if (!delta) return;
        e.preventDefault();
        resize(el.getBoundingClientRect(), edge, ...delta);
        changed();
      };
    }
    el.append(handle);
  }
  if (saved?.rect) {
    for (const key of ["left", "top", "width", "height"]) {
      const value = saved.rect[key];
      if (/^\d+(?:\.\d+)?px$/.test(value)) el.style[key] = value;
    }
    el.classList.toggle("sized", !!el.style.height);
    if (Object.hasOwn(tiles, saved.tile)) snap(saved.tile);
  }
  const observer = new ResizeObserver(clamp);
  observer.observe(el);
  return {
    clamp,
    snapshot: () => ({ tile, rect: floating || saveFloating() }),
    destroy() {
      gesture?.();
      observer.disconnect();
      el.removeEventListener("pointerdown", startMove);
      guide.remove();
    },
  };
}

// The separator changes the entire workspace, independently of its contents.
export function resizeChatArea(dock, handle, change, commit) {
  function limits() {
    const style = getComputedStyle(dock);
    return [parseFloat(style.minHeight), parseFloat(style.maxHeight)];
  }
  function resize(height) {
    const [low, high] = limits();
    change(Math.round(bound(height, low, high)));
  }
  new ResizeObserver(() => {
    const [low, high] = limits();
    const height = Math.round(dock.getBoundingClientRect().height);
    handle.setAttribute("aria-valuemin", String(Math.round(low)));
    handle.setAttribute("aria-valuemax", String(Math.round(high)));
    handle.setAttribute("aria-valuenow", String(height));
    handle.setAttribute("aria-valuetext", height + " pixels");
  }).observe(dock);
  handle.onpointerdown = (e) => {
    if (!e.isPrimary || e.button !== 0) return;
    e.preventDefault();
    handle.focus({ preventScroll: true });
    handle.setPointerCapture(e.pointerId);
    const start = dock.getBoundingClientRect().height,
      y = e.clientY;
    let lastY = y;
    function move(event) {
      if (event.pointerId !== e.pointerId || event.clientY === lastY) return;
      lastY = event.clientY;
      resize(start + lastY - y);
    }
    function finish(event) {
      if (event.pointerId !== e.pointerId) return;
      if (event.type === "pointerup") move(event);
      window.removeEventListener("pointermove", move);
      window.removeEventListener("pointerup", finish);
      window.removeEventListener("pointercancel", finish);
      handle.removeEventListener("lostpointercapture", finish);
      commit();
    }
    window.addEventListener("pointermove", move);
    window.addEventListener("pointerup", finish);
    window.addEventListener("pointercancel", finish);
    handle.addEventListener("lostpointercapture", finish);
  };
  handle.onkeydown = (e) => {
    const step = e.shiftKey ? 64 : 16,
      height = dock.getBoundingClientRect().height;
    const next = {
      ArrowUp: height - step,
      ArrowDown: height + step,
      Home: -Infinity,
      End: Infinity,
    }[e.key];
    if (next === undefined) return;
    e.preventDefault();
    resize(next);
    commit();
  };
}
