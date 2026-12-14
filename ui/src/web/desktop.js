import RFB from "../../.generated/novnc/core/rfb.js";
import { guestKeys } from "../guest-keys.mjs";
import "./web.css";
import "./desktop.css";

const get = id => document.getElementById(id);
const desktop = get("desktop");
const screen = get("desktop-screen");
const status = get("desktop-status");
const connectButton = get("desktop-connect");
const projects = get("desktop-project");
const clipboard = get("desktop-clipboard");
const appButtons = [...document.querySelectorAll("[data-app]")];
const chords = [...document.querySelectorAll("[data-chord]")];

let csrf, display, retry, occupied = false, suspended = false, failures = 0;
const control = () => display?.connected && display.mode === "control";

function notice(message = "") {
  const box = get("desktop-notice");
  box.textContent = message;
  box.hidden = !message;
}
function render() {
  const managing = control();
  connectButton.disabled = !csrf || display && !display.connected;
  connectButton.textContent = managing ? "Переподключить" :
    occupied ? "Забрать управление" : "Подключить управление";
  for (const button of appButtons) {
    button.disabled = !managing || ["shell", "claude", "files", "editor"].includes(button.dataset.app) && !projects.value;
  }
  for (const button of [...chords, get("desktop-keyboard"), get("desktop-size"),
    get("desktop-paste"), get("desktop-paste-terminal")]) button.disabled = !managing;
  for (const id of ["desktop-file", "desktop-name", "desktop-upload-button", "desktop-download-button"]) get(id).disabled = !projects.value;
}
async function request(path, options = {}) {
  const headers = { ...options.headers };
  if (options.method === "POST") headers["X-Cage-Web-CSRF"] = csrf;
  if (display?.mode === "control") headers["X-Cage-Browser-View"] = display.view;
  const response = await fetch(path, { ...options, headers, cache: "no-store" });
  if (response.status === 401) location.replace("/login");
  if (!response.ok) {
    const message = {
      403: "Проект или операция недоступны.",
      404: "Файл или операция недоступны.",
      409: "Операция недоступна или файл уже существует.",
      413: "Размер файла превышает 128 МиБ.",
      423: "Аккаунт Cage заблокирован.",
    }[response.status];
    throw new Error(message || "Сбой операции Cage.");
  }
  return response;
}
function post(path, value) {
  return request(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(value) });
}
function disconnect() {
  const old = display;
  display = null;
  old?.keys?.stop();
  old?.rfb.disconnect();
  old?.socket.close();
  screen.replaceChildren();
  render();
}
function reconnect(mode) {
  clearTimeout(retry);
  if (!suspended && csrf && failures < 5) retry = setTimeout(() => connect(mode), 500 * 2 ** failures++);
}
function connect(mode = "control", takeover = false) {
  clearTimeout(retry);
  if (!csrf || suspended) return;
  disconnect();
  const view = crypto.randomUUID().replaceAll("-", "");
  const endpoint = new URL("/api/desktop/display", location.origin);
  endpoint.protocol = "wss:";
  endpoint.searchParams.set("mode", mode);
  if (mode === "control") endpoint.searchParams.set("view", view);
  if (takeover) endpoint.searchParams.set("takeover", "1");
  const socket = new WebSocket(endpoint);
  const owner = { socket, view, mode, connected: false };
  display = owner;
  status.textContent = "Подключение…";
  socket.addEventListener("close", event => {
    if (display !== owner) return;
    disconnect();
    if (event.code === 4401) {
      location.replace("/login");
    } else if (event.code === 4409 && mode === "control") {
      occupied = true;
      connect("view");
    } else if (event.code === 4423) {
      status.textContent = "Аккаунт Cage заблокирован";
    } else {
      status.textContent = "Рабочий стол отключён";
      reconnect(mode);
    }
  });
  const rfb = new RFB(screen, socket);
  owner.rfb = rfb;
  rfb.viewOnly = mode === "view";
  rfb.scaleViewport = true;
  rfb.qualityLevel = matchMedia("(max-width: 740px)").matches ? 7 : 8;
  rfb.compressionLevel = 3;
  rfb.addEventListener("connect", () => {
    if (display !== owner) return;
    failures = 0;
    owner.connected = true;
    if (mode === "control") {
      occupied = false;
      attachKeyboard(owner);
    }
    status.textContent = mode === "control" ? "Управление" : "Просмотр · управление на другом устройстве";
    render();
  });
  rfb.addEventListener("clipboard", event => {
    if (display === owner) clipboard.value = event.detail.text.slice(0, 16000);
  });
  render();
}

function attachKeyboard(owner) {
  owner.keys = guestKeys(owner.rfb.sendKey.bind(owner.rfb));
  owner.rfb.sendKey = owner.keys.sendKey;
  const keyboard = document.createElement("textarea");
  keyboard.className = "desktop-input";
  keyboard.autocapitalize = "off";
  keyboard.autocomplete = "off";
  keyboard.spellcheck = false;
  keyboard.setAttribute("aria-label", "Ввод в XFCE");
  keyboard.tabIndex = -1;
  let composing = false;
  const commit = () => {
    if (display !== owner || !keyboard.value || composing) return;
    const value = keyboard.value;
    keyboard.value = "";
    // The local IME has already committed the characters. Send X11 Unicode
    // keysyms to the application that has focus, including a terminal shell.
    for (const char of value.slice(0, 4096)) {
      const code = char.codePointAt(0);
      owner.rfb.sendKey(code <= 0xff ? code : 0x1000000 | code);
    }
  };
  keyboard.addEventListener("compositionstart", () => { composing = true; });
  keyboard.addEventListener("compositionend", () => { composing = false; commit(); });
  keyboard.addEventListener("input", commit);
  screen.append(keyboard);
  owner.rfb.cageSetKeyboardTarget(keyboard);
}

const keys = {
  alt: [0xffe9, "AltLeft"], ctrl: [0xffe3, "ControlLeft"], shift: [0xffe1, "ShiftLeft"],
  tab: [0xff09, "Tab"], esc: [0xff1b, "Escape"],
  h: [0x68, "KeyH"], c: [0x63, "KeyC"], v: [0x76, "KeyV"],
};
for (const button of chords) button.addEventListener("click", () => {
  if (!control()) return;
  const sequence = button.dataset.chord.split("+").map(key => keys[key]);
  const send = display.rfb.sendKey;
  for (const key of sequence) send(...key, true);
  for (const key of sequence.reverse()) send(...key, false);
  display.rfb.focus({ preventScroll: true });
});

get("desktop-keyboard").addEventListener("click", () => display?.rfb.focus({ preventScroll: true }));
get("desktop-fullscreen").addEventListener("click", async () => {
  try {
    if (document.fullscreenElement) await document.exitFullscreen();
    else await desktop.requestFullscreen();
  } catch {
    notice("Полноэкранный режим недоступен на устройстве.");
  }
});
connectButton.addEventListener("click", () => { failures = 0; connect("control", occupied); });
get("desktop-size").addEventListener("change", async event => {
  const [width, height] = event.target.value.split("x").map(Number);
  if (!width || !height || !control()) return;
  try {
    await post("/api/browser/action", { action: "resize", width, height, scale: 1 });
  } catch (error) {
    notice(error.message);
  } finally {
    event.target.value = "";
  }
});
for (const button of appButtons) button.addEventListener("click", () => {
  void post("/api/desktop/launch", { app: button.dataset.app, project: projects.value }).then(
    () => notice(), error => notice(error.message));
});
get("desktop-copy").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(clipboard.value);
    notice("Текст скопирован на устройство.");
  } catch {
    clipboard.focus();
    clipboard.select();
    notice("Скопируйте выделенный текст средствами устройства.");
  }
});
async function paste(terminal) {
  const owner = display;
  if (!control()) return;
  let text = clipboard.value;
  if (!text) {
    try {
      text = await navigator.clipboard.readText();
    } catch {
      clipboard.focus();
      notice("Вставьте текст устройства в поле буфера.");
      return;
    }
  }
  if (!text || display !== owner) return;
  try {
    await owner.rfb.cagePasteText(text.slice(0, 16000), terminal);
    notice();
  } catch {
    notice("Вставка не завершилась. Проверьте фокус удалённого окна.");
  }
}
get("desktop-paste").addEventListener("click", () => { void paste(false); });
get("desktop-paste-terminal").addEventListener("click", () => { void paste(true); });
function fileURL(name) {
  return `/api/desktop/files/${projects.value}?${new URLSearchParams({ name })}`;
}
get("desktop-upload").addEventListener("submit", async event => {
  event.preventDefault();
  const field = get("desktop-file");
  const file = field.files[0];
  if (!file || !projects.value) return;
  try {
    await request(fileURL(file.name), {
      method: "POST", headers: { "Content-Type": "application/octet-stream" }, body: file,
    });
    notice(`Файл «${file.name}» сохранён в проекте.`);
    field.value = "";
  } catch (error) { notice(error.message); }
});
get("desktop-download").addEventListener("submit", event => {
  event.preventDefault();
  if (projects.value) {
    const link = document.createElement("a");
    link.href = fileURL(get("desktop-name").value);
    link.download = get("desktop-name").value;
    link.click();
  }
});
projects.addEventListener("change", render);
window.addEventListener("pagehide", () => {
  suspended = true;
  clearTimeout(retry);
  disconnect();
});
window.addEventListener("pageshow", () => {
  if (!suspended) return;
  suspended = false;
  failures = 0;
  if (csrf) connect(occupied ? "view" : "control");
});
window.visualViewport?.addEventListener("resize", () => {
  desktop.style.setProperty("--viewport-height", `${window.visualViewport.height}px`);
});
async function start() {
  try {
    ({ csrf } = await request("/api/session").then(response => response.json()));
    const dashboard = await request("/api/dashboard").then(response => response.json());
    const list = dashboard.projects || [];
    projects.replaceChildren(...list.map(project => new Option(project.name, project.id)));
    projects.disabled = list.length === 0;
    connect();
  } catch (error) {
    status.textContent = error.message;
  }
  render();
}
void start();
