// P0-FB-022-B LOCAL-ONLY browser driver: a tiny JSON-lines bridge from the Python harness to Playwright (Chromium).
// stdin: one JSON command per line {id, op, ...}; stdout: one JSON reply per line {id, ok, value|error}.
// The browser only ever talks to the local Studio dev server (127.0.0.1); nothing external is contacted.
const path = require("node:path");
const readline = require("node:readline");
const { chromium } = require(path.join(process.env.ACC_STUDIO_DIR, "node_modules", "playwright"));

let browser, context;
const pages = [];
const logs = { console: [], pageerrors: [], requestfailed: [] };

async function pageOf(cmd) {
  const p = pages[cmd.page ?? 0];
  if (!p) throw new Error("no such page " + (cmd.page ?? 0));
  return p;
}

const ops = {
  async launch(cmd) {
    browser = await chromium.launch();
    context = await browser.newContext({ viewport: { width: cmd.width || 1440, height: cmd.height || 900 } });
    return "launched " + browser.version();
  },
  async open(cmd) {
    const p = await context.newPage();
    p.on("console", (m) => m.type() === "error" && logs.console.push(m.text().slice(0, 300)));
    p.on("pageerror", (e) => logs.pageerrors.push(String(e).slice(0, 300)));
    p.on("requestfailed", (r) => logs.requestfailed.push(r.method() + " " + r.url().slice(0, 200)));
    pages.push(p);
    if (cmd.url) await p.goto(cmd.url, { waitUntil: "domcontentloaded" });
    return pages.length - 1;
  },
  async goto(cmd) { await (await pageOf(cmd)).goto(cmd.url, { waitUntil: "domcontentloaded" }); return "ok"; },
  async reload(cmd) { await (await pageOf(cmd)).reload({ waitUntil: "domcontentloaded" }); return "ok"; },
  async text(cmd) { const p = await pageOf(cmd); return p.locator(cmd.selector || "body").first().innerText({ timeout: cmd.timeout || 5000 }); },
  async waitText(cmd) {
    const p = await pageOf(cmd);
    await p.waitForFunction(([src, flags, sel]) => new RegExp(src, flags).test((document.querySelector(sel) || document.body).innerText),
      [cmd.pattern, cmd.flags || "i", cmd.selector || "body"], { timeout: cmd.timeout || 15000 });
    return "ok";
  },
  async waitGone(cmd) {
    const p = await pageOf(cmd);
    await p.waitForFunction(([src, flags, sel]) => !new RegExp(src, flags).test((document.querySelector(sel) || document.body).innerText),
      [cmd.pattern, cmd.flags || "i", cmd.selector || "body"], { timeout: cmd.timeout || 15000 });
    return "ok";
  },
  async click(cmd) {
    const p = await pageOf(cmd);
    const loc = cmd.text ? p.getByRole(cmd.role || "button", { name: new RegExp(cmd.text, "i") }).first() : p.locator(cmd.selector).first();
    await loc.click({ timeout: cmd.timeout || 8000 });
    return "ok";
  },
  async clickText(cmd) {
    const p = await pageOf(cmd);
    await p.getByText(new RegExp(cmd.text, "i")).first().click({ timeout: cmd.timeout || 8000 });
    return "ok";
  },
  async count(cmd) { const p = await pageOf(cmd); return p.locator(cmd.selector).count(); },
  async eval(cmd) { const p = await pageOf(cmd); return p.evaluate(cmd.js); },
  async screenshot(cmd) { const p = await pageOf(cmd); await p.screenshot({ path: cmd.path, fullPage: !!cmd.full }); return cmd.path; },
  async offline(cmd) { await context.setOffline(!!cmd.value); return "ok"; },
  async close(cmd) { const p = await pageOf(cmd); await p.close(); return "ok"; },
  async logs() { return logs; },
  async quit() { setTimeout(async () => { try { await browser?.close(); } catch {} process.exit(0); }, 50); return "bye"; },
};

const rl = readline.createInterface({ input: process.stdin });
(async () => {
  for await (const line of rl) {
    if (!line.trim()) continue;
    const cmd = JSON.parse(line);
    let reply;
    try { reply = { id: cmd.id, ok: true, value: await ops[cmd.op](cmd) }; }
    catch (e) { reply = { id: cmd.id, ok: false, error: String(e).slice(0, 600) }; }
    process.stdout.write(JSON.stringify(reply) + "\n");
  }
  try { await browser?.close(); } catch {}
  process.exit(0);
})();
