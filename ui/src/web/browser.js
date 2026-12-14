import RFB from "../../.generated/novnc/core/rfb.js";
import { followDisplaySize } from "../remote-display.mjs";
import { guestKeys } from "../guest-keys.mjs";
import { installRemoteInput } from "../remote-input.js";
import "./web.css";
import "./browser.css";

const get = id => document.getElementById(id);
const panel = get("browser-workspace");
const screen = get("browser-display");
const urlField = get("browser-url");
const connectButton = get("browser-connect");
const keyButtons = [...document.querySelectorAll("[data-edit], [data-symbol], #browser-keyboard")];
const platform = /Mac|iPhone|iPad/.test(navigator.platform) ? "mac" : "native";
let csrf, display, events, occupied = false, paused = false, noticeTimer;
let eventsGeneration = 0, snapshotTimer;
let state = { active: "", tabs: [], back: false, forward: false };

function report(text) {
  get("browser-status").textContent = text;
}

function notice(text) {
  const box = get("notice");
  clearTimeout(noticeTimer);
  box.hidden = !text;
  box.textContent = text;
  if (text) noticeTimer = setTimeout(() => { box.hidden = true; }, 5000);
}

async function request(path, { action, viewer, signal } = {}) {
  const headers = {};
  if (viewer) headers["X-Cage-Browser-View"] = viewer;
  if (action) {
    headers["X-Cage-Web-CSRF"] = csrf;
    headers["Content-Type"] = "application/json";
  }
  const response = await fetch(path, {
    method: action ? "POST" : "GET",
    headers, signal, body: action ? JSON.stringify(action) : undefined,
  });
  if (response.status === 401) location.replace("/login");
  if (!response.ok) {
    throw new Error({
      400: "Недопустимый адрес или команда.",
      404: "Вкладка уже закрыта или недоступна.",
      409: "Клетка или управление браузером недоступны.",
      423: "Разблокируйте Cage и подключитесь снова.",
    }[response.status] || "Браузер Cage недоступен.");
  }
  return response.json();
}

function perform(action, owner = display) {
  if (!owner?.connected || owner !== display) return Promise.reject(new Error("Подключите управление браузером."));
  return request("/api/browser/action", { action, viewer: owner.view, signal: owner.abort.signal });
}

function command(action) {
  void perform(action).catch(error => { if (error.name !== "AbortError") notice(error.message); });
}

function render() {
  const interactive = display?.connected === true;
  const active = state.tabs.find(tab => tab.id === state.active);
  if (document.activeElement !== urlField || !interactive) urlField.value = active?.url || "";
  const selection = document.activeElement?.dataset.tab;
  const list = get("browser-tabs");
  const scroll = list.scrollLeft;
  list.replaceChildren();
  for (const tab of state.tabs) {
    const item = document.createElement("li");
    item.dataset.active = String(tab.id === state.active);
    const select = document.createElement("button");
    select.type = "button";
    select.dataset.tab = tab.id;
    select.setAttribute("aria-current", tab.id === state.active ? "true" : "false");
    select.title = tab.title || tab.url || "Новая вкладка";
    if (tab.favicon) {
      const icon = document.createElement("img");
      icon.src = tab.favicon;
      icon.alt = "";
      select.append(icon);
    }
    select.append(document.createTextNode(select.title));
    select.disabled = !interactive;
    select.addEventListener("click", () => command({ action: "activate", id: tab.id }));
    const close = document.createElement("button");
    close.type = "button";
    close.textContent = "×";
    close.setAttribute("aria-label", `Закрыть вкладку ${select.title}`);
    close.disabled = !interactive;
    close.addEventListener("click", () => command({ action: "close", id: tab.id }));
    item.append(select, close);
    list.append(item);
    if (selection === tab.id && !select.disabled) select.focus({ preventScroll: true });
  }
  list.scrollLeft = scroll;
  get("browser-new").disabled = !interactive;
  for (const id of ["browser-url", "browser-go", "browser-reload"]) get(id).disabled = !interactive || !active;
  get("browser-back").disabled = !interactive || !active || !state.back;
  get("browser-forward").disabled = !interactive || !active || !state.forward;
  for (const button of keyButtons) button.disabled = !interactive;
  connectButton.disabled = !!display && !interactive;
  connectButton.textContent = occupied ? "Забрать управление" : interactive ? "Отключиться" : "Подключиться";
}

function stopEvents() {
  eventsGeneration++;
  clearTimeout(snapshotTimer);
  events?.close();
  events = null;
}

function startEvents() {
  if (events) return;
  stopEvents();
  const stream = new EventSource("/api/browser/events");
  events = stream;
  stream.onmessage = ({ data }) => {
    if (stream !== events) return;
    const next = JSON.parse(data);
    state = next;
    render();
  };
  stream.onerror = () => {
    if (stream !== events) return;
    stopEvents();
    const generation = eventsGeneration;
    const valid = () => !paused && generation === eventsGeneration;
    async function poll(remaining) {
      if (!valid()) return;
      try {
        const snapshot = await request("/api/browser/tabs");
        if (!valid()) return;
        state = snapshot;
        render();
      } catch (error) {
        if (valid()) notice(error.message);
        return;
      }
      if (remaining > 1) snapshotTimer = setTimeout(() => void poll(remaining - 1), 5000);
      else notice("События вкладок недоступны. Подключитесь снова для обновления списка.");
    }
    void poll(6);
  };
}

function disconnect() {
  const owner = display;
  display = null;
  if (!owner) return;
  owner.connected = false;
  owner.abort.abort();
  if (owner.credentials) owner.credentials.password = "";
  owner.input?.dispose();
  owner.keys?.stop();
  owner.size?.dispose();
  owner.rfb?.disconnect();
  owner.socket.close();
  screen.replaceChildren();
  render();
}

function attachInput(owner) {
  const { rfb } = owner;
  owner.keys = guestKeys(rfb.sendKey.bind(rfb));
  rfb.sendKey = owner.keys.sendKey;
  if (!owner.desktopMode) owner.size = followDisplaySize({
    client: rfb, container: screen, density: owner.density, follow: owner.dynamic,
    resize: size => perform({ action: "resize", ...size }, owner),
  });
  owner.input = installRemoteInput({
    events: rfb,
    setKeyboardTarget: target => rfb.cageSetKeyboardTarget(target),
    sendKey: (...key) => rfb.sendKey(...key),
    focus: () => rfb.focus({ preventScroll: true }),
    pasteText: text => rfb.cagePasteText(text),
    runKeyAction: action => rfb.cageRunInput(action),
  }, screen, {
    mode: () => platform,
    tabId: () => state.active,
    isActive: () => display === owner && owner.connected,
    clipboardActive: () => false,
    inputLabel: "Ввод в Chromium",
    onStatus: message => { if (message) notice(message); },
    onFallback: () => notice("Браузер устройства ограничил доступ к буферу обмена."),
    pasteContent: async content => {
      const { text } = await content;
      if (typeof text !== "string") throw new Error("Доступна вставка текста.");
      await rfb.cagePasteText(text);
    },
    insertText: text => {
      const target = state.active;
      return rfb.cageRunInput(() => {
        if (state.active !== target || !target) throw new Error("Активная вкладка изменилась.");
        return perform({ action: "insert-text", id: target, text }, owner);
      });
    },
  });
}

function connect(takeover = false) {
  if (display || paused || !csrf) return;
  const view = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, "0")).join("");
  const endpoint = new URL("/api/browser/display", location.origin);
  endpoint.protocol = "wss:";
  endpoint.searchParams.set("view", view);
  if (takeover) endpoint.searchParams.set("takeover", "1");
  const socket = new WebSocket(endpoint);
  const owner = { socket, view, connected: false, abort: new AbortController() };
  display = owner;
  occupied = false;
  report("Подключение…");
  render();
  startEvents();
  socket.addEventListener("close", event => {
    if (display !== owner) return;
    occupied = event.code === 4409;
    disconnect();
    if (event.code === 4401) {
      location.replace("/login");
      return;
    }
    report(occupied ? "Управление на другом устройстве" :
      event.code === 4423 ? "Аккаунт Cage заблокирован" : "Дисплей отключён");
  });
  const rfb = new RFB(screen, socket, {
    cageBrowserDisplay: true,
    cageWheelSink: wheel => owner.pixelWheel
      ? perform({ action: "wheel", ...wheel }, owner).then(reply => reply.handled === true, () => false)
      : false,
  });
  owner.rfb = rfb;
  rfb.scaleViewport = true;
  rfb.resizeSession = false;
  rfb.qualityLevel = matchMedia("(max-width: 720px)").matches ? 7 : 8;
  rfb.compressionLevel = 3;
  rfb.addEventListener("credentialsrequired", async () => {
    try {
      const { password, display_scale, dynamic_scale, pixel_wheel, desktop_mode } = await request("/api/browser/display-credentials", {
        viewer: view, signal: owner.abort.signal,
      });
      if (display !== owner) return;
      owner.credentials = { password };
      owner.density = display_scale;
      owner.dynamic = dynamic_scale;
      owner.pixelWheel = pixel_wheel;
      owner.desktopMode = desktop_mode;
      rfb.sendCredentials(owner.credentials);
    } catch (error) {
      if (display === owner) {
        disconnect();
        report(error.message);
      }
    }
  });
  rfb.addEventListener("connect", () => {
    if (display !== owner) return;
    if (owner.credentials) owner.credentials.password = "";
    owner.connected = true;
    attachInput(owner);
    report("Chromium подключён");
    render();
  });
}

connectButton.addEventListener("click", () => {
  if (display?.connected) {
    disconnect();
    report("Дисплей отключён");
  } else connect(occupied);
});
for (const action of ["new", "back", "forward", "reload"]) {
  get("browser-" + action).addEventListener("click", () => command({ action, id: action === "new" ? undefined : state.active }));
}
get("browser-address").addEventListener("submit", event => {
  event.preventDefault();
  const address = urlField.value.trim();
  if (!address || !state.active) return;
  try {
    const url = new URL(address.includes("://") ? address : "https://" + address);
    if (!["http:", "https:"].includes(url.protocol)) throw new Error();
    urlField.blur();
    command({ action: "navigate", id: state.active, url: url.href });
  } catch {
    notice("Введите корректный HTTP- или HTTPS-адрес.");
  }
});
get("browser-fullscreen").addEventListener("click", async () => {
  try {
    if (document.fullscreenElement) await document.exitFullscreen();
    else if (panel.requestFullscreen) await panel.requestFullscreen();
    else notice("Полноэкранный режим недоступен в этом браузере.");
  } catch {
    notice("Полноэкранный режим недоступен.");
  }
});
get("browser-keyboard").addEventListener("click", () => display?.rfb.focus({ preventScroll: true }));
const keysyms = {
  esc: [0xff1b, "Escape"], tab: [0xff09, "Tab"], left: [0xff51, "ArrowLeft"],
  up: [0xff52, "ArrowUp"], right: [0xff53, "ArrowRight"], down: [0xff54, "ArrowDown"],
};
for (const button of keyButtons) {
  if (button.dataset.symbol) button.addEventListener("click", () => display?.rfb.sendKey(...keysyms[button.dataset.symbol]));
  if (button.dataset.edit) button.addEventListener("click", () => {
    display?.rfb.focus({ preventScroll: true });
    display?.input?.edit(button.dataset.edit);
  });
}

function hide() {
  paused = true;
  stopEvents();
  disconnect();
}
function show() {
  paused = document.hidden;
  if (!paused && csrf) {
    startEvents();
    if (!occupied) connect();
    else render();
  }
}
document.addEventListener("visibilitychange", () => { if (document.hidden) hide(); else show(); });
window.addEventListener("pagehide", hide);
window.addEventListener("pageshow", event => { if (event.persisted) show(); });
if (window.visualViewport) {
  const viewport = window.visualViewport;
  const resize = () => {
    if (viewport.scale === 1) panel.style.setProperty("--viewport-height", `${viewport.height}px`);
    else panel.style.removeProperty("--viewport-height");
  };
  viewport.addEventListener("resize", resize);
  resize();
}

try {
  ({ csrf } = await request("/api/session"));
  show();
} catch (error) {
  report(error.message);
}
