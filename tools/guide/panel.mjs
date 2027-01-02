// Снимает страницы панели для руководства: проходит весь путь родителя на чистом
// сервере, а компьютер ребёнка изображает сам, теми же запросами, что и агент.
//   node tools/guide/panel.mjs http://127.0.0.1:18091 пароль tools/guide/img
import { spawn } from "node:child_process";
import { mkdtempSync, writeFileSync, rmSync, readFileSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const [base, password, out, exe = "C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"] = process.argv.slice(2);
// Браузер ходит по сетевому адресу: на localhost он шлёт другие заголовки, и ошибки входа там не видны.
const view = "http://192.168.1.50:8080";
const profile = mkdtempSync(join(tmpdir(), "zontik-guide-"));
const edge = spawn(exe,
  ["--headless=new", "--remote-debugging-port=0", `--user-data-dir=${profile}`, "--no-first-run", "--lang=ru", `--host-resolver-rules=MAP 192.168.1.50:8080 ${new URL(base).host}`, "about:blank"], { stdio: "ignore" });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const portFile = join(profile, "DevToolsActivePort");
for (let i = 0; i < 100 && !existsSync(portFile); i++) await sleep(100);
await sleep(300);
const port = readFileSync(portFile, "utf8").split("\n")[0];
const tab = (await (await fetch(`http://127.0.0.1:${port}/json`)).json()).find((t) => t.type === "page");
const ws = new WebSocket(tab.webSocketDebuggerUrl);
await new Promise((r) => (ws.onopen = r));
let id = 0;
const waiting = new Map(), events = [];
ws.onmessage = (m) => {
  const d = JSON.parse(m.data);
  if (d.id) { const [ok, bad] = waiting.get(d.id); d.error ? bad(new Error(d.error.message)) : ok(d.result); }
  else events.push(d.method);
};
const cdp = (method, params = {}) => new Promise((ok, bad) => { waiting.set(++id, [ok, bad]); ws.send(JSON.stringify({ id, method, params })); });
await cdp("Page.enable");
const js = async (expression) => {
  const r = await cdp("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true });
  if (r.exceptionDetails) throw new Error(expression + ": " + r.exceptionDetails.exception?.description);
  return r.result.value;
};
const loaded = async (act) => {
  events.length = 0;
  await act();
  for (let i = 0; i < 100 && !events.includes("Page.loadEventFired"); i++) await sleep(50);
  await sleep(150);
};
const go = (path) => loaded(() => cdp("Page.navigate", { url: view + path }));
const click = (sel) => loaded(() => js(`document.querySelector(${JSON.stringify(sel)}).click()`));
const fill = (sel, v) => js(`(()=>{const e=document.querySelector(${JSON.stringify(sel)}); if(e.type==="checkbox") e.checked=${JSON.stringify(v)}; else e.value=${JSON.stringify(v)};})()`);
const size = (width, height, mobile = false) => cdp("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 2, mobile });
// shot снимает от верхнего края первого элемента до нижнего края последнего.
async function shot(name, from = "body", to = from, pad = 12) {
  const c = await js(`(()=>{const a=document.querySelector(${JSON.stringify(from)}).getBoundingClientRect(), b=document.querySelector(${JSON.stringify(to)}).getBoundingClientRect();
    return {x:Math.max(0,Math.min(a.left,b.left)-${pad})+scrollX, y:Math.max(0,a.top-${pad}+scrollY), r:Math.max(a.right,b.right)+${pad}+scrollX, b:b.bottom+${pad}+scrollY}})()`);
  const r = await cdp("Page.captureScreenshot", { format: "png", captureBeyondViewport: true, clip: { x: c.x, y: c.y, width: c.r - c.x, height: c.b - c.y, scale: 1 } });
  writeFileSync(join(out, name + ".png"), Buffer.from(r.data, "base64"));
  console.log(name);
}
const post = async (path, body, token) => {
  const r = await fetch(base + path, { method: "POST", headers: { "Content-Type": "application/json", ...(token && { Authorization: "Bearer " + token }) }, body: JSON.stringify(body) });
  if (!r.ok) throw new Error(`${path}: ${r.status} ${await r.text()}`);
  return r.json();
};

try {
  await size(820, 700);
  await go("/login");
  await fill("input[name=password]", password);
  await shot("panel-login", "header", "main section");
  await click("main form button");
  if (!(await js(`!!document.querySelector("form[action='/devices']")`))) throw new Error("не вошёл: " + await js("document.body.innerText"));
  await shot("panel-empty", "header", "main p.note:last-child");

  // Настройки: родительский код, показ и смена пароля
  await click("nav a[href='/settings']");
  await fill("input[name=code]", "246810");
  await shot("panel-code", "#code");
  await click("form[action='/code'] button");
  if (!(await js(`document.querySelector("#code .ok") !== null`))) throw new Error("код не сохранился: " + await js("document.body.innerText"));
  await click("#code form[action='/settings/show'] button");
  if ((await js(`document.querySelector("#code .secret code")?.textContent`)) !== "246810") throw new Error("код не показан");
  await js(`document.querySelector("#password details").open = true`);
  await shot("panel-settings-page", "h1", "#code");
  await click("#password form[action='/settings/show'] button");
  if ((await js(`document.querySelector("#password .secret code")?.textContent`)) !== password) throw new Error("пароль не показан");
  // Смена пароля: сначала с ошибкой, потом по-настоящему и обратно
  const change = async (current, next) => {
    await js(`document.querySelector("#password details").open = true`);
    for (const [k, v] of [["current", current], ["new", next], ["again", next]]) await fill(`#password [name=${k}]`, v);
    await click("#password form[action='/settings/password'] button");
  };
  await change("не тот", "новый-пароль-1");
  if (!(await js(`document.querySelector("#password .error") !== null`))) throw new Error("неверный текущий пароль принят");
  await change(password, "новый-пароль-1");
  if (!(await js(`document.querySelector("#password .ok") !== null`))) throw new Error("пароль не сменился: " + await js("document.body.innerText"));
  await change("новый-пароль-1", password);
  await go("/");
  await fill("input[name=name]", "Компьютер Пети");
  await shot("panel-add", "section:has(input[name=name])");
  await click("form[action='/devices'] button");
  await shot("panel-enroll", "section.accent", "section.accent", 6);
  const code = await js(`document.querySelector(".code").textContent`);

  const sid = "S-1-5-21-1-2-3-1001", mom = "S-1-5-21-1-2-3-1000";
  const apps = [
    { path: "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe", name: "Google Chrome", used_seconds: 1500, active: true },
    { path: "C:\\Games\\Minecraft\\Minecraft.exe", name: "Minecraft Launcher", used_seconds: 2100 },
    { path: "C:\\Users\\petya\\AppData\\Local\\Roblox\\RobloxPlayerBeta.exe", name: "Roblox", used_seconds: 600 }];
  const { token } = await post("/api/agent/enroll", { code, hostname: "PETYA-PC", os: "windows", arch: "amd64" });
  let user = { sid, name: "petya", present: true }, eventId = 0, days = [], news = [], results = [], used = [], vouchers = [];
  const today = (n = 0) => { const d = new Date(Date.now() - 4 * 3600e3 - n * 864e5); return new Date(d - d.getTimezoneOffset() * 6e4).toISOString().slice(0, 10); };
  const sync = async () => {
    const power = { since: Math.floor(Date.now() / 1000) - 2 * 3600 - 600, days: [{ day: today(), seconds: 5 * 3600 + 2400 }] };
    const r = await post("/api/agent/sync", { version: "0.2.0", hostname: "PETYA-PC", os: "windows", arch: "amd64", users: [{ sid: mom, name: "Мама" }, user], days, events: news, results, power, used }, token);
    results = (r.commands || []).map((c) => ({ id: c.id }));
    news = []; used = []; vouchers = r.vouchers;
    if (results.length) await sync();
  };
  await sync();
  await go("/");
  await shot("panel-list", "header", "#devices");
  await click("#devices a");
  const page = await js("location.pathname");
  const card = `section:has([id="u-${sid}"])`;
  await js(`document.querySelector('${card} details').open = true`);
  for (const [k, v] of [["managed", true], ["hours", "2"], ["minutes", "0"], ["from", "09:00"], ["to", "21:00"]]) await fill(`${card} form[action$="/settings"] [name=${k}]`, v);
  await shot("panel-settings", card);
  await click(`${card} form[action$="/settings"] button`);

  user = { ...user, state: "allowed", active_seconds: 4200, remaining_seconds: 3000, apps };
  await sync();
  await go(page);
  await shot("panel-now", "h1", card);

  const limits = `${card} form[action$="/apps"]:has(select[name=seen])`;
  await js(`document.querySelector('${limits}').closest("details").open = true`);
  await js(`document.querySelector('${limits} select').value = ${JSON.stringify(apps[1].path)}`);
  await fill(`${limits} [name=hours]`, "1");
  await fill(`${limits} [name=minutes]`, "0");
  await shot("panel-app-add", limits);
  await click(`${limits} button`);
  await js(`document.querySelector('${limits}').closest("details").open = true; document.querySelector('${limits} select').value = ${JSON.stringify(apps[2].path)}`);
  await fill(`${limits} [name=banned]`, true);
  await click(`${limits} button`);
  user = { ...user, apps: [apps[0], { ...apps[1], state: "allowed", remaining_seconds: 1500 }, { ...apps[2], state: "banned" }] };
  await sync();
  await go(page);
  await js(`document.querySelector('.app details').open = true`);
  await shot("panel-app", ".app", ".app", 3);

  // Одноразовый код: создать, увидеть, что дошёл, ввести «на компьютере»
  const codes = `${card} details.codes`;
  await js(`document.querySelector('${codes}').open = true`);
  await fill(`${codes} [name=minutes]`, "45");
  await click(`${codes} form[action$="/vouchers"] button`);
  await sync();
  await go(page);
  if (vouchers.length !== 1 || !(await js(`/^\\d{3} \\d{3}$/.test(document.querySelector('${codes} .pin')?.textContent || "")`))) throw new Error("одноразовый код не появился");
  await shot("panel-voucher", codes, codes, 18);
  used = [{ id: vouchers[0].id, time: Math.floor(Date.now() / 1000) }];
  await sync();
  await go(page);
  if (!(await js(`document.querySelector('${codes}').innerText.includes("использован")`))) throw new Error("не видно, что код использован");

  await size(390, 844, true);
  await go(page);
  await shot("phone-now", "header", ".extend");
  await click(`${card} .lock button`);
  user = { ...user, state: "locked", locked: true };
  await sync();
  await go(page);
  await shot("phone-locked", "header", ".extend");
  await click(`${card} .lock button`);
  user = { ...user, state: "allowed", locked: false };
  await sync();

  await size(820, 700);
  await go(page);
  await fill("input[name=text]", "Пора ужинать");
  await shot("panel-message", "section:has(input[name=text])");
  await click("form[action$='/message'] button");
  await sync();
  await go(page);
  await shot("panel-state", "#state");
  // Удаление переспрашивает на отдельной странице
  await click("a[href$='/delete']");
  if (!(await js(`location.pathname.endsWith("/delete") && document.body.innerText.includes("Да, удалить")`))) throw new Error("удаление не переспрашивает");
  await shot("panel-delete", "h1", "main section");
  await click("a.button:not(.danger)");
  if ((await js("location.pathname")) !== page) throw new Error("«Отмена» не вернула на страницу компьютера");

  // Неделя из жизни для журнала
  const day = today;
  const use = [[4200, 0, 540], [6900, 1800, 900], [5400, 0, 300], [7200, 1800, 1260], [3600, 0, 0], [7200, 0, 700], [6000, 900, 420]];
  days = use.map(([active, extra, idle], n) => ({ sid, day: day(n), active, extra, idle, final: n > 0, apps: apps.map((a, i) => ({ path: a.path, name: a.name, seconds: Math.round((active + extra) * [0.36, 0.5, 0.14][i]) })) }));
  const at = (n, h, m) => { const d = new Date(Date.now() - n * 864e5); d.setHours(h, m, 0); return Math.floor(d / 1000); };
  for (const [n, h, m, text] of [[2, 15, 4, "вход в Windows"], [2, 18, 40, "дневной лимит исчерпан"], [2, 18, 43, "неверный код на компьютере"], [2, 18, 44, "продление на 30 мин по коду на компьютере"], [2, 19, 20, "выход из Windows или смена пользователя"], [1, 14, 12, "вход в Windows"], [1, 17, 55, "дневной лимит исчерпан"]])
    news.push({ id: ++eventId, time: at(n, h, m), text: "petya: " + text });
  await sync();
  await go("/journal?period=week");
  await js(`document.querySelectorAll("details.day")[1].open = true`);
  await shot("panel-journal-time", "h1", "main section");
  await shot("panel-journal-events", "main section:nth-of-type(2)");
  await go("/settings");
  await shot("panel-journal-keep", "#journal");
} finally {
  ws.close();
  edge.kill();
  await sleep(800);
  try { rmSync(profile, { recursive: true, force: true }); } catch { /* Edge ещё держит папку, она временная */ }
}
