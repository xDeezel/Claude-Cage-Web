import { Terminal } from "../../.generated/xterm.mjs";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import { openTerminalStream } from "../terminal-stream.mjs";

const MAX_INPUT = 8192; // UTF-16 code units, within the gateway's UTF-8 frame limit.

export function attachConsole(container, id, update, requireLogin) {
  const terminal = new Terminal({
    convertEol: false,
    disableStdin: true,
    fontFamily: '"IBM Plex Mono", "SFMono-Regular", Consolas, monospace',
    fontSize: 14,
    cursorBlink: true,
    scrollback: 5000,
    theme: { background: "#0d1117", foreground: "#dbe6f5", cursor: "#a6bbff", selectionBackground: "#334967" },
    linkHandler: { activate() {}, allowNonHttpProtocols: false },
  });
  const fit = new FitAddon();
  terminal.loadAddon(fit);
  terminal.open(container);
  terminal.parser.registerOscHandler(52, () => true);

  let running = true;
  let starting = false;
  let ready = false;
  let canReconnect = true;
  let takeover = false;
  let replaying = false;
  let disposed = false;
  let timer;
  let delay = 800;
  const report = (message, occupied = false) => update(message, occupied, running, starting);
  const resize = () => {
    if (!container.clientWidth || !container.clientHeight) return;
    fit.fit();
    if (ready) stream.send(JSON.stringify({
      type: "resize",
      cols: Math.max(2, Math.min(599, terminal.cols)),
      rows: Math.max(2, Math.min(399, terminal.rows)),
    }));
  };

  const stream = openTerminalStream({
    requireReplay: true,
    url() {
      const url = new URL(`/api/terminals/${id}/stream`, location.origin);
      url.protocol = "wss:";
      if (takeover) url.searchParams.set("takeover", "1");
      takeover = false;
      return url;
    },
    pendingControl() {
      const input = terminal._core._inputHandler;
      return input._parser.currentState !== input._parser.initialState || input._utf8Decoder.interim[0] === 0xc2;
    },
    restore(mode, done) {
      terminal.reset();
      if (mode === "gap") terminal.writeln("⟪ Часть истории недоступна ⟫");
      done();
    },
    write(data, historical, done) {
      replaying = historical;
      terminal.options.disableStdin = historical || !ready;
      terminal.write(data, () => {
        if (disposed) return;
        replaying = false;
        terminal.options.disableStdin = !ready;
        done();
      });
    },
    control(frame) {
      if (frame.type === "cli-startup") {
        starting = frame.pending === true;
        report(ready ? "Подключён" : "Подключение…");
      }
      if (frame.type === "terminal-end") {
        running = false;
        ready = false;
        terminal.options.disableStdin = true;
        report("Завершён");
      }
    },
    connection(open, parked, code) {
      ready = false;
      terminal.options.disableStdin = true;
      if (disposed) return;
      clearTimeout(timer);
      if (open) {
        report("Восстановление вывода…");
      } else if (!running) {
        report("Завершён");
      } else if (code === 4401) {
        requireLogin();
      } else if (code === 4409 || code === 4423 || code === 4404) {
        canReconnect = false;
        report(code === 4409 ? "Управление на другом устройстве" :
          code === 4423 ? "Аккаунт Cage заблокирован" : "Терминал недоступен", code === 4409);
      } else if (!parked && code !== undefined && canReconnect) {
        report("Связь прервана. Переподключение…");
        timer = setTimeout(() => stream.reconnect(), delay);
        delay = Math.min(delay * 2, 10000);
      } else {
        report("Отключён");
      }
    },
    ready() {
      if (!running) return;
      ready = true;
      terminal.options.disableStdin = false;
      delay = 800;
      report("Подключён");
      resize();
    },
    ended: () => !running,
  });

  function send(data) {
    if (!ready || replaying || !running) return;
    for (let offset = 0; offset < data.length;) {
      let end = Math.min(data.length, offset + MAX_INPUT);
      if (end < data.length && /[\uD800-\uDBFF]/.test(data[end - 1])) end--;
      if (!stream.send(JSON.stringify({ type: "input", data: data.slice(offset, end) }))) {
        report("Очередь ввода переполнена. Переподключите терминал.");
        return;
      }
      offset = end;
    }
  }

  terminal.onData(send);
  const observer = new ResizeObserver(resize);
  observer.observe(container);
  const visibility = () => {
    clearTimeout(timer);
    stream.setVisible(!document.hidden && canReconnect);
  };
  document.addEventListener("visibilitychange", visibility);
  report("Подключение…");
  resize();
  visibility();

  return {
    key(data) {
      send(data);
      terminal.focus();
    },
    reconnect(steal) {
      clearTimeout(timer);
      if (!running) return;
      takeover = steal;
      canReconnect = true;
      stream.reconnect();
      stream.setVisible(true);
    },
    dispose() {
      disposed = true;
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", visibility);
      observer.disconnect();
      stream.close();
      terminal.dispose();
    },
  };
}
