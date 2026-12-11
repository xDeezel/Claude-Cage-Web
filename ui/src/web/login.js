import "./web.css";

const form = document.querySelector("#login");
const error = document.querySelector("#login-error");
const button = form.querySelector("button");
form.addEventListener("submit", async (event) => {
  event.preventDefault();
  const key = form.elements.key.value;
  form.reset();
  error.textContent = "";
  button.disabled = true;
  try {
    const response = await fetch("/api/login", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ key }),
    });
    if (response.ok) location.replace("/");
    else if (response.status === 401) error.textContent = "Неверный ключ доступа.";
    else if (response.status === 429) error.textContent = "Слишком много попыток. Повторите позже.";
    else error.textContent = "Вход недоступен. Обновите страницу и повторите.";
  } catch {
    error.textContent = "Связь с сервером прервалась. Повторите вход.";
  } finally {
    button.disabled = false;
  }
});
