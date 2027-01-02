// Подтверждение опасных действий.
document.addEventListener("submit", (e) => {
  const text = e.target.dataset.confirm;
  if (text && !confirm(text)) e.preventDefault();
});

// Обновляем только блоки data-live, чтобы не стирать то, что человек печатает.
async function refresh() {
  if (document.hidden) return;
  try {
    // На странице, открытой после отправки формы, адрес /devices не читается через GET.
    const url = location.pathname === "/devices" ? "/" : location.pathname + location.search;
    const resp = await fetch(url, { headers: { "X-Background": "1" } });
    if (resp.redirected) return location.assign("/login");
    if (!resp.ok) return;
    const page = new DOMParser().parseFromString(await resp.text(), "text/html");
    for (const el of document.querySelectorAll("[data-live]")) {
      const fresh = page.getElementById(el.id);
      if (fresh && fresh.innerHTML !== el.innerHTML) el.innerHTML = fresh.innerHTML;
    }
  } catch {
    // Сервер недоступен: попробуем в следующий раз.
  }
}
if (document.querySelector("[data-live]")) setInterval(refresh, 5000);

// Показанный пароль или код не остаётся на экране надолго.
if (document.querySelector(".secret")) setTimeout(() => location.assign("/settings"), 60000);
