// Drives a CDP headless browser through login, list and detail views and
// writes screenshots. Defaults to Obscura at ws://127.0.0.1:9222; set
// CHROME_PATH to launch local Chrome instead.
import puppeteer from "puppeteer-core";

const base = process.env.BASE || "http://127.0.0.1:8080";
const out = process.env.OUT || ".visual";
const user = process.env.ROOST_USER || "admin";
const pass = process.env.ROOST_PASS || "test123";
const endpoint = process.env.CDP || "ws://127.0.0.1:9222/devtools/browser";

async function launch() {
  if (process.env.CHROME_PATH) {
    return puppeteer.launch({
      executablePath: process.env.CHROME_PATH,
      headless: true,
      args: ["--no-sandbox", "--disable-gpu", "--hide-scrollbars"],
    });
  }
  for (let i = 0; i < 60; i++) {
    try {
      return await puppeteer.connect({ browserWSEndpoint: endpoint });
    } catch {
      await new Promise((resolve) => setTimeout(resolve, 250));
    }
  }
  throw new Error("cannot connect to " + endpoint);
}

const browser = await launch();
const page = await browser.newPage();
try {
  await page.setViewport({ width: 1280, height: 800, deviceScaleFactor: 1 });
} catch {
  // independent engines may not implement viewport emulation
}
await page.goto(base + "/", { waitUntil: "load" });
await page.waitForSelector("form.login", { timeout: 15000 });
await page.screenshot({ path: `${out}/01-login.png` });

await page.evaluate(
  (u, p) => {
    document.querySelector("input[name=username]").value = u;
    document.querySelector("input[name=password]").value = p;
    document.querySelector("button[type=submit]").click();
  },
  user,
  pass,
);

await page.waitForFunction(() => !!document.querySelector(".table, .empty"), { timeout: 20000 });
await new Promise((resolve) => setTimeout(resolve, 1500));
await page.screenshot({ path: `${out}/02-list.png` });

const hasAddButton = await page.evaluate(() => {
  const button = Array.from(document.querySelectorAll("button")).find((b) => b.textContent.trim() === "Add machine");
  if (!button) return false;
  button.click();
  return true;
});
if (hasAddButton) {
  await page.waitForSelector(".modal-panel.narrow form", { timeout: 10000 });
  await page.screenshot({ path: `${out}/02b-add-machine.png` });
  await page.evaluate(() => {
    document.querySelector(".modal-panel.narrow input[name=name]").value = "visual-check";
    document.querySelector(".modal-panel.narrow button[type=submit]").click();
  });
  await page.waitForFunction(() => !!document.querySelector(".command code"), { timeout: 15000 });
  await page.screenshot({ path: `${out}/02c-token.png` });
  await page.evaluate(() => document.querySelectorAll(".modal").forEach((modal) => modal.remove()));
}

const href = await page.evaluate(() => {
  const row = document.querySelector("a.row");
  return row ? row.getAttribute("href") : null;
});
if (!href) throw new Error("no machine row to open");
await page.evaluate((hash) => {
  location.hash = hash;
}, href);
await page.waitForFunction(() => !!document.querySelector("#content .grid"), { timeout: 20000 });
await new Promise((resolve) => setTimeout(resolve, 1500));
try {
  await page.screenshot({ path: `${out}/03-detail.png`, fullPage: true });
} catch {
  await page.screenshot({ path: `${out}/03-detail.png` });
}

const hasProcessButton = await page.evaluate(() => !!document.querySelector(".processes button"));
if (hasProcessButton) {
  await page.evaluate(() => document.querySelector(".processes button").click());
  await page.waitForFunction(() => !!document.querySelector(".ptable, .processes .error"), { timeout: 20000 });
  await new Promise((resolve) => setTimeout(resolve, 500));
  try {
    await page.screenshot({ path: `${out}/04-processes.png`, fullPage: true });
  } catch {
    await page.screenshot({ path: `${out}/04-processes.png` });
  }
}

let hasTerminalButton = false;
if (process.env.CHROME_PATH) {
  hasTerminalButton = await page.evaluate(() => {
    const button = Array.from(document.querySelectorAll("button")).find((b) => b.textContent.trim() === "Open terminal");
    if (!button) return false;
    button.click();
    return true;
  });
} else {
  console.log("skipping terminal capture; set CHROME_PATH (Obscura's WebSocket stub never connects)");
}
if (hasTerminalButton) {
  await page.waitForFunction(() => !!document.querySelector(".modal-body .xterm"), { timeout: 15000 });
  await new Promise((resolve) => setTimeout(resolve, 1500));
  try {
    await page.click(".modal-body .xterm");
    await page.keyboard.type("echo roost-terminal");
    await page.keyboard.press("Enter");
  } catch (error) {
    console.warn("terminal input failed:", error.message);
  }
  await new Promise((resolve) => setTimeout(resolve, 2500));
  await page.screenshot({ path: `${out}/05-terminal.png` });
}

await page.evaluate(() => {
  location.hash = "#/help";
});
await page.waitForSelector(".help-cards .help-card", { timeout: 15000 });
await new Promise((resolve) => setTimeout(resolve, 300));
try {
  await page.screenshot({ path: `${out}/06-help.png`, fullPage: true });
} catch {
  await page.screenshot({ path: `${out}/06-help.png` });
}
const clickedSmartHelp = await page.evaluate(() => {
  const card = Array.from(document.querySelectorAll(".help-card")).find((a) => a.textContent.includes("SMART storage"));
  if (!card) return false;
  card.click();
  return true;
});
if (!clickedSmartHelp) throw new Error("help card for SMART storage missing");
await page.waitForFunction(() => document.querySelector(".help-title")?.textContent === "SMART storage", { timeout: 15000 });
try {
  await page.screenshot({ path: `${out}/06b-help-smart.png`, fullPage: true });
} catch {
  await page.screenshot({ path: `${out}/06b-help-smart.png` });
}

await page.close();
if (process.env.CHROME_PATH) {
  await browser.close();
} else {
  await browser.disconnect();
}
console.log("screenshots written to " + out);
