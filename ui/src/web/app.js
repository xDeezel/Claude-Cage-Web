import { attachConsole } from "./console.js";
import "./web.css";

const get = (id) => document.getElementById(id);
const projectMenu = get("project");
const list = get("terminals");
let csrf;
let dashboard;
let active;
let connection;
let occupied = false;
let creating = false;
let refreshing = false;
let dashboardUnavailable = false;
let noticeTimer;

if (window.visualViewport) {
  const updateViewport = () => {
    const viewport = window.visualViewport;
    if (viewport.scale === 1) get("workspace").style.setProperty("--viewport-height", `${viewport.height}px`);
    else get("workspace").style.removeProperty("--viewport-height");
  };
  window.visualViewport.addEventListener("resize", updateViewport);
  updateViewport();
}

function login() {
  connection?.dispose();
  location.replace("/login");
}

function notice(message) {
  const box = get("notice");
  clearTimeout(noticeTimer);
  box.hidden = !message;
  box.textContent = message;
  if (message) noticeTimer = setTimeout(() => { box.hidden = true; }, 6500);
}

async function request(path, method = "GET", data) {
  const headers = {};
  if (method !== "GET") headers["X-Cage-Web-CSRF"] = csrf;
  if (data !== undefined) headers["Content-Type"] = "application/json";
  const response = await fetch(path, { method, headers, body: JSON.stringify(data) });
  if (response.status === 401) {
    login();
    throw new Error("Сессия истекла.");
  }
  if (!response.ok) {
    const message = {
      400: "Cage отклонил запрос. Проверьте проект и настройки Claude.",
      403: "Проект или операция недоступны.",
      404: "Терминал больше недоступен.",
      409: "Клетка занята, остановлена или достигнут предел терминалов.",
      423: "Разблокируйте аккаунт в Cage и повторите.",
    }[response.status];
    throw new Error(message || "Сервис Cage недоступен. Проверьте его состояние.");
  }
  return response.status === 204 ? undefined : response.json();
}

function projectName(id) {
  return dashboard?.projects.find((project) => project.id === id)?.name || "Проект";
}

const typeName = (type) => type === "claude" ? "Claude Code" : "Shell";
function setActions() {
  get("create").disabled = creating || dashboardUnavailable || !dashboard?.status.running || !projectMenu.value;
  projectMenu.disabled = dashboardUnavailable || !dashboard?.projects.length;
}

function render() {
  const { status, projects, terminals, claude_ready: claudeReady } = dashboard;
  get("cage-status").textContent = status.account_locked
    ? status.account_exists ? "Аккаунт Cage заблокирован" : "Настройте аккаунт в Cage"
    : status.running ? "Клетка работает" : "Клетка остановлена";
  get("cage-controls").hidden = !status.account_exists;
  get("cage-unlock").hidden = !status.account_locked;
  get("cage-lock").hidden = status.account_locked;
  get("cage-theme").hidden = status.account_locked;
  get("cage-theme-label").hidden = status.account_locked;
  const details = [status.runtime, status.version];
  if (status.ready !== null) details.push(status.ready ? "Окружение готово" : "Окружение не готово");
  if (status.network_open !== null) details.push(status.network_paused ? "Сеть на паузе" : status.network_open ? "Сеть открыта" : "Сеть закрыта");
  get("cage-details").textContent = details.filter(Boolean).join(" · ");
  get("claude-status").textContent = claudeReady === null ? "" :
    claudeReady ? `Аккаунты Claude Code готовы: ${claudeReady}` : "Claude Code · готовые аккаунты Cage не обнаружены";

  const selectedProject = projectMenu.value;
  const options = [new Option(projects.length ? "Выберите проект" : "Нет разрешённых проектов", "")];
  for (const project of projects) options.push(new Option(project.name, project.id));
  projectMenu.replaceChildren(...options);
  if (projects.some(({ id }) => id === selectedProject)) projectMenu.value = selectedProject;
  else if (projects.length === 1) projectMenu.value = projects[0].id;

  // Preserve focus on a terminal while background refreshes are running.
  const focused = document.activeElement?.dataset.terminal;
  list.replaceChildren();
  for (const terminal of terminals) {
    const item = document.createElement("li");
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.terminal = terminal.id;
    button.setAttribute("aria-current", terminal.id === active ? "true" : "false");
    const title = document.createElement("span");
    title.textContent = projectName(terminal.project);
    const detail = document.createElement("small");
    detail.textContent = `${typeName(terminal.kind)} · ${terminal.id.slice(-4)}${terminal.closed ? " · завершён" : ""}`;
    button.append(title, detail);
    button.addEventListener("click", () => selectTerminal(terminal));
    item.append(button);
    list.append(item);
    if (focused === terminal.id) button.focus({ preventScroll: true });
  }
  if (!terminals.length) {
    const empty = document.createElement("li");
    empty.className = "muted";
    empty.textContent = "Терминалов пока нет";
    list.append(empty);
  }
  setActions();
}

function showList() {
  connection?.dispose();
  connection = null;
  active = null;
  history.replaceState(null, "", "/");
  get("workspace").classList.remove("active");
  get("terminal-panel").hidden = true;
  get("empty").hidden = false;
  render();
}

function selectTerminal(terminal) {
  if (terminal.id === active) return;
  connection?.dispose();
  active = terminal.id;
  occupied = false;
  history.replaceState(null, "", `/#${terminal.id}`);
  get("workspace").classList.add("active");
  get("empty").hidden = true;
  get("terminal-panel").hidden = false;
  get("screen").replaceChildren();
  get("terminal-title").textContent = `${projectName(terminal.project)} · ${typeName(terminal.kind)}`;
  connection = attachConsole(get("screen"), terminal.id, (message, busy, running, starting) => {
    occupied = busy;
    get("connection").textContent = starting ? `${message} · запускается Claude Code` :
      running && message === "Подключён" ? `${message} · PTY активен` : message;
    get("connection").dataset.running = String(running);
    get("reconnect").textContent = busy ? "Забрать управление" : "Переподключить";
    get("reconnect").disabled = !running;
  }, login);
  render();
}

async function refresh() {
  if (refreshing) return;
  refreshing = true;
  try {
    dashboard = await request("/api/dashboard");
    dashboardUnavailable = false;
    render();
    if (!active && location.hash) {
      const match = dashboard.terminals.find(({ id }) => `#${id}` === location.hash);
      if (match) selectTerminal(match);
    }
  } catch (error) {
    dashboardUnavailable = true;
    get("cage-status").textContent = error.message;
    setActions();
  } finally {
    refreshing = false;
  }
}

get("cage-unlock").addEventListener("submit", async event => {
  event.preventDefault();
  const field = get("cage-password");
  const password = field.value;
  field.value = "";
  try {
    await request("/api/account/unlock", "POST", { password });
    await refresh();
  } catch {
    notice("Cage не разблокирован. Проверьте пароль и повторите.");
  }
});
get("cage-lock").addEventListener("click", async () => {
  try {
    await request("/api/account/lock", "POST", {});
    showList();
    await refresh();
  } catch (error) {
    notice(error.message);
  }
});
get("cage-theme").addEventListener("change", async event => {
  const variant = event.target.value;
  if (!variant) return;
  try {
    const { synced } = await request("/api/settings/guest-theme", "POST", { variant });
    notice(synced ? "Тема передана клетке." : "Тема сохранена. Проверьте синхронизацию в настройках Cage.");
  } catch (error) {
    notice(error.message);
  } finally {
    event.target.value = "";
  }
});

get("new-terminal").addEventListener("submit", async (event) => {
  event.preventDefault();
  if (creating || !projectMenu.value) return;
  creating = true;
  setActions();
  try {
    const terminal = await request("/api/terminals", "POST", {
      project: projectMenu.value, kind: get("kind").value,
    });
    dashboard.terminals = [...dashboard.terminals.filter(({ id }) => id !== terminal.id), terminal];
    selectTerminal(terminal);
    await refresh();
  } catch (error) {
    notice(error.message);
    await refresh();
  } finally {
    creating = false;
    setActions();
  }
});
projectMenu.addEventListener("change", setActions);
get("back").addEventListener("click", showList);
get("reconnect").addEventListener("click", () => connection?.reconnect(occupied));
get("close").addEventListener("click", async () => {
  if (!active || !window.confirm("Закрыть терминал и завершить запущенный в нём процесс?")) return;
  const id = active;
  get("close").disabled = true;
  try {
    await request(`/api/terminals/${id}`, "DELETE");
    dashboard.terminals = dashboard.terminals.filter((terminal) => terminal.id !== id);
    if (active === id) showList();
    await refresh();
  } catch (error) {
    notice(error.message);
  } finally {
    get("close").disabled = false;
  }
});

const keys = { esc: "\x1b", tab: "\t", up: "\x1b[A", down: "\x1b[B", interrupt: "\x03" };
for (const button of document.querySelectorAll("[data-key]")) {
  button.addEventListener("click", () => connection?.key(keys[button.dataset.key]));
}
for (const [id, all] of [["logout", false], ["revoke-all", true]]) {
  get(id).addEventListener("click", async () => {
    if (all && !window.confirm("Завершить веб-сеансы на всех устройствах?")) return;
    try {
      await request("/api/logout", "POST", { all });
      login();
    } catch (error) {
      notice(error.message);
    }
  });
}

try {
  ({ csrf } = await request("/api/session"));
  await refresh();
  setInterval(() => { if (!document.hidden) void refresh(); }, 6000);
  window.addEventListener("pagehide", () => {
    connection?.dispose();
    connection = null;
  });
  window.addEventListener("pageshow", (event) => { if (event.persisted) location.reload(); });
} catch (error) {
  get("cage-status").textContent = error.message;
}
