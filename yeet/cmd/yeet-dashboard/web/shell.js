// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style license in the LICENSE file.

import { FitAddon, Ghostty, Terminal } from "./ghostty-web.js";

// The window owns the session. Switching tabs and minimizing keep it alive.
export function serviceShell(name, vm = false) {
  const element = document.createElement("div");
  element.className = "ssh-session";
  let screen = document.createElement("div");
  screen.className = "ssh-screen";
  const footer = document.createElement("div");
  footer.className = "ssh-status";
  const status = document.createElement("span");
  status.setAttribute("role", "status");
  if (vm) {
    element.classList.add("ssh-onboarding");
    status.textContent = "Yeet Connect uses the SSH key on this Mac.";
  }
  const connect = document.createElement("button");
  connect.type = "button";
  connect.textContent = vm ? "Connect with Yeet" : "Connect";
  let launchURL;
  const launch = document.createElement("button");
  launch.type = "button";
  launch.onclick = () => {
    if (launchURL) location.href = launchURL;
  };
  launch.className = "pill";
  launch.textContent = "Open Yeet Connect";
  launch.hidden = true;
  footer.append(status, connect, launch);
  if (vm) footer.append(macSetup());
  element.append(screen, footer);
  let socket,
    terminal,
    observer,
    disposed = false;
  const encoder = new TextEncoder();
  function reset() {
    observer?.disconnect();
    terminal?.dispose();
    const fresh = document.createElement("div");
    fresh.className = screen.className;
    screen.replaceWith(fresh);
    screen = fresh;
  }
  function size() {
    return { cols: terminal.cols, rows: terminal.rows };
  }
  async function start() {
    connect.hidden = true;
    status.textContent = "Connecting…";
    try {
      // Give each new shell its own WASM memory, including on reconnect.
      const ghostty = await Ghostty.load(
        new URL("./ghostty-vt.wasm", import.meta.url).href,
      );
      if (disposed) return;
      reset();
      terminal = new Terminal({
        ghostty,
        fontSize: 13,
        scrollback: 2000,
        theme: { background: "#17181c", foreground: "#eaeaf0" },
      });
      const fit = new FitAddon();
      terminal.loadAddon(fit);
      terminal.open(screen);
      screen.setAttribute("aria-label", name + " terminal");
      fit.fit();
      const url = new URL(
        "/dashboard/ssh/" + encodeURIComponent(name),
        location.href,
      );
      url.protocol = "wss:";
      url.search = new URLSearchParams(size());
      const ws = new WebSocket(url);
      socket = ws;
      ws.binaryType = "arraybuffer";
      observer = new ResizeObserver(() => {
        if (!screen.clientWidth || !screen.clientHeight) return;
        const next = fit.proposeDimensions();
        if (
          next &&
          (next.cols !== terminal.cols || next.rows !== terminal.rows)
        )
          terminal.resize(next.cols, next.rows);
      });
      observer.observe(screen);
      terminal.onResize(() => {
        if (ws.readyState === WebSocket.OPEN && paired)
          ws.send(JSON.stringify({ type: "resize", ...size() }));
      });
      terminal.onData((data) => {
        if (ws.readyState !== WebSocket.OPEN || !paired) return;
        const bytes = encoder.encode(data);
        for (let i = 0; i < bytes.length; i += 32768)
          ws.send(bytes.subarray(i, i + 32768));
      });
      let endMessage = "Connection closed";
      let paired = false;
      function ready() {
        paired = true;
        launchURL = null;
        element.classList.remove("ssh-onboarding");
        launch.hidden = true;
        footer.hidden = true;
        ws.send(JSON.stringify({ type: "resize", ...size() }));
        if (
          screen.getClientRects().length &&
          element.closest(".win")?.contains(document.activeElement)
        )
          terminal.focus();
      }
      ws.onopen = () => {
        if (!vm) ready();
      };
      ws.onmessage = ({ data }) => {
        if (typeof data !== "string") terminal.write(new Uint8Array(data));
        else {
          const result = JSON.parse(data);
          if (vm && result.type === "pair" && !launchURL) {
            const uri = new URL(
              "yeet-connect://" +
                location.hostname +
                "/" +
                encodeURIComponent(name),
            );
            uri.hash = result.ticket;
            launchURL = uri.href;
            launch.hidden = false;
            status.textContent = "Waiting for Yeet Connect on this Mac…";
            launch.click();
          }
          if (vm && result.type === "ready") ready();
          if (result.type === "exit")
            endMessage =
              result.error ||
              (result.code
                ? "Session ended (" + result.code + ")"
                : "Session ended");
        }
      };
      ws.onerror = () => {
        endMessage = "Could not connect to " + name;
      };
      ws.onclose = () => {
        if (disposed) return;
        status.textContent = endMessage;
        launch.hidden = true;
        launchURL = null;
        connect.textContent = vm ? "Connect with Yeet" : "Reconnect";
        footer.hidden = connect.hidden = false;
      };
    } catch (error) {
      status.textContent = error.message;
      connect.hidden = false;
    }
  }
  connect.onclick = start;
  return {
    element,
    start,
    focus() {
      if (socket?.readyState === WebSocket.OPEN) terminal.focus();
    },
    close() {
      disposed = true;
      if (socket) {
        socket.onopen =
          socket.onmessage =
          socket.onclose =
          socket.onerror =
            null;
        socket.close();
      }
      reset();
    },
  };
}

function macSetup() {
  const details = document.createElement("details");
  details.className = "ssh-setup";
  const label = document.createElement("summary");
  label.textContent = "Set up this Mac";
  const steps = document.createElement("ol");
  const step = (...parts) => {
    const item = document.createElement("li");
    item.append(...parts);
    steps.append(item);
  };
  const download = document.createElement("a");
  download.href = "/dashboard/yeet-connect-macos.tar.gz";
  download.download = "yeet-connect-macos.tar.gz";
  download.textContent = "Download Mac setup";
  const cli = document.createElement("a");
  cli.href = "https://yeetrun.com/docs/getting-started/quick-start";
  cli.target = "_blank";
  cli.rel = "noreferrer";
  cli.textContent = "Yeet CLI";
  const command = document.createElement("code");
  command.textContent = "bash ~/Downloads/yeet-connect-macos/install";
  const tools = document.createElement("code");
  tools.textContent = "xcode-select --install";
  step(
    "Install the ",
    cli,
    ". For Apple Command Line Tools, run ",
    tools,
    " if needed.",
  );
  step(download, " and double-click the archive in Downloads to expand it.");
  step("Run in Terminal: ", command);
  step("Return here, open Yeet Connect and confirm the VM.");
  details.append(label, steps);
  return details;
}
