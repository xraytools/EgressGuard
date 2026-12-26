import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const waitTimeout = 8_000;

async function waitFor(description, check) {
  const deadline = Date.now() + waitTimeout;
  while (Date.now() < deadline) {
    const result = await check();
    if (result) return result;
    await delay(50);
  }
  throw new Error("Timed out waiting for " + description);
}

function connectDevTools(socket) {
  let sequence = 0;
  const pending = new Map();

  socket.addEventListener("message", ({ data }) => {
    const message = JSON.parse(data);
    const command = pending.get(message.id);
    if (!command) return;
    pending.delete(message.id);
    clearTimeout(command.timer);
    if (message.error) command.reject(new Error(message.error.message));
    else command.resolve(message.result);
  });

  socket.addEventListener("close", () => {
    for (const command of pending.values()) {
      clearTimeout(command.timer);
      command.reject(new Error("Chrome closed the DevTools connection"));
    }
    pending.clear();
  });

  return (method, params = {}) => new Promise((resolve, reject) => {
    const id = ++sequence;
    const timer = setTimeout(() => {
      pending.delete(id);
      reject(new Error("Chrome did not respond to " + method));
    }, waitTimeout);
    pending.set(id, { resolve, reject, timer });
    socket.send(JSON.stringify({ id, method, params }));
  });
}

async function testDashboard(send, origin, code) {
  async function evaluate(expression) {
    const response = await send("Runtime.evaluate", { expression, returnByValue: true });
    if (response.exceptionDetails) {
      throw new Error(response.exceptionDetails.exception?.description ?? response.exceptionDetails.text);
    }
    return response.result.value;
  }

  const quoted = JSON.stringify;
  const wait = (description, expression) => waitFor(description, () => evaluate(expression));
  const click = (selector) => evaluate("document.querySelector(" + quoted(selector) + ").click()");
  const setField = (selector, value, eventName = "input") => evaluate(
    "(() => { const field = document.querySelector(" + quoted(selector) + "); field.value = " + quoted(value) +
    "; field.dispatchEvent(new Event(" + quoted(eventName) + ", { bubbles: true })); })()",
  );
  const viewport = (width, height) => send("Emulation.setDeviceMetricsOverride", {
    width, height, deviceScaleFactor: 1, mobile: false,
  });
  const systemTheme = (value) => send("Emulation.setEmulatedMedia", {
    features: [{ name: "prefers-color-scheme", value }],
  });
  const visibleThemePicker = "[...document.querySelectorAll('[data-theme-picker] select')].find(select => select.getClientRects().length > 0)";
  const chooseTheme = (value) => evaluate(
    "(() => { const select = " + visibleThemePicker + "; select.value = " + quoted(value) +
    "; select.dispatchEvent(new Event('change', { bubbles: true })); })()",
  );
  const theme = () => evaluate("getComputedStyle(document.documentElement).colorScheme");
  async function checkPrimaryHover(expectedBase, expectedHover) {
    const selector = '#nodes [data-open-dialog="node-dialog"]';
    const target = "document.querySelector(" + quoted(selector) + ")";
    const colors = "(() => { const style = getComputedStyle(" + target + "); return [style.backgroundColor, style.color]; })()";
    await wait("the primary background after switching themes", "getComputedStyle(" + target + ").backgroundColor === " + quoted(expectedBase));
    const original = await evaluate(colors);
    const point = await evaluate("(() => { const box = " + target + ".getBoundingClientRect(); return {x: box.x + box.width / 2, y: box.y + box.height / 2}; })()");
    await send("Input.dispatchMouseEvent", { type: "mouseMoved", ...point });
    await wait("the primary hover color", "getComputedStyle(" + target + ").backgroundColor === " + quoted(expectedHover));
    assert.notEqual(expectedHover, original[0]);
    assert.equal((await evaluate(colors))[1], original[1]);
    await send("Input.dispatchMouseEvent", { type: "mouseMoved", x: 0, y: 0 });
    await wait("the primary background to reset", "getComputedStyle(" + target + ").backgroundColor === " + quoted(original[0]));
  }

  const openDialog = (id) => wait("the " + id + " dialog", "document.getElementById(" + quoted(id) + ")?.open");
  const closeDialog = (id) => click("#" + id + " [data-close-dialog]");

  async function navigate(view) {
    await click('[data-nav="' + view + '"]');
    await wait(view + " to be selected", "document.querySelector('[aria-current=page]')?.dataset.nav === " + quoted(view));
  }

  await viewport(1440, 960);
  await systemTheme("light");
  await send("Page.navigate", { url: origin + "/" });
  await wait("the sign-in page", "location.pathname === '/login' && document.querySelector('#code') !== null");
  await setField("#code", code);
  await click('form[action="/login"] button[type=submit]');
  await wait("the authenticated dashboard", "location.pathname === '/' && document.querySelector('#overview') !== null");
  await wait("the theme picker to initialize", "document.querySelector('[data-theme-picker]:not([hidden])') !== null");

  assert.equal(await theme(), "light");
  assert.equal(await evaluate(visibleThemePicker + ".value"), "system");
  assert.equal(await evaluate("getComputedStyle(" + visibleThemePicker + ").appearance"), "none");
  assert.equal(await evaluate("document.querySelector('#nodes').hidden"), true);
  await systemTheme("dark");
  assert.equal(await theme(), "dark");
  await chooseTheme("light");
  assert.equal(await theme(), "light");
  await chooseTheme("dark");
  await send("Page.reload");
  await wait("the saved dark theme", "document.documentElement.dataset.theme === 'dark' && document.querySelector('[data-theme-picker]:not([hidden]) select')?.value === 'dark'");
  await chooseTheme("system");
  assert.equal(await evaluate("localStorage.getItem('egressguard-theme')"), null);
  assert.equal(await theme(), "dark");

  await navigate("nodes");
  assert.equal(await evaluate("document.querySelector('#overview').hidden"), true);
  assert.equal(await evaluate("document.querySelector('#nodes').hidden"), false);
  assert.equal(await evaluate("getComputedStyle(document.querySelector('[data-status-filter]')).appearance"), "none");
  await checkPrimaryHover("rgb(173, 164, 255)", "rgb(196, 186, 255)");
  await chooseTheme("light");
  await checkPrimaryHover("rgb(71, 53, 208)", "rgb(56, 38, 180)");
  await chooseTheme("system");
  await setField("#nodes [data-search]", "Frank");
  assert.equal(await evaluate("document.querySelectorAll('#nodes [data-row]:not([hidden])').length"), 1);
  await setField("#nodes [data-search]", "");
  await setField("#nodes [data-status-filter]", "Error", "change");
  assert.equal(await evaluate("document.querySelector('#nodes [data-filter-empty]').hidden"), false);
  await setField("#nodes [data-status-filter]", "", "change");
  await click('[data-open-dialog="node-dialog"]');
  await openDialog("node-dialog");
  await setField("#node-dialog [name=value]", "Browser fixture");
  await click('#node-dialog [value="create-node"]');
  await openDialog("key-dialog");
  assert.equal(await evaluate("document.querySelector('#generated-key').value.length"), 64);
  assert.equal(await evaluate("document.querySelector('#node-install-command').value.includes('@ install --node --ip=192.0.2.42 --port=8787 --key=')"), true);
  assert.equal(await evaluate("document.querySelector('#node-install-command').value.endsWith(document.querySelector('#generated-key').value)"), true);
  await closeDialog("key-dialog");
  await wait("the new node row", "document.querySelector('[data-label=\"Browser fixture\"]') !== null");

  await navigate("domains");
  await click('#domains [data-open-dialog="domain-dialog"]:not([data-domain])');
  await openDialog("domain-dialog");
  assert.equal(await evaluate("document.activeElement.name"), "value");
  await setField("#domain-dialog [name=value]", "new.example");
  await click('#domain-dialog [value="save-domain"]');
  await wait("the new domain row", "document.querySelector('[data-label=\"new.example\"]') !== null");

  const newDomainMenu = '#domains [data-label="new.example"]';
  await click(newDomainMenu + " summary");
  await click(newDomainMenu + " [data-domain]");
  await openDialog("domain-dialog");
  assert.equal(await evaluate("document.querySelector('#domain-dialog [name=value]').readOnly"), true);
  assert.equal(await evaluate("document.activeElement.name"), "minutes");
  await setField("#domain-dialog [name=minutes]", "45");
  await click('#domain-dialog [value="save-domain"]');
  await wait("the updated domain interval", "document.querySelector('[data-label=\"new.example\"]')?.textContent.includes('45 min')");

  await click(newDomainMenu + " summary");
  await click(newDomainMenu + ' [value="remove-domain"]');
  await openDialog("confirm-dialog");
  assert.equal(await evaluate("document.querySelector('#confirm-target').textContent"), "new.example");
  await click('#confirm-dialog [value="cancel"]');
  await wait("the confirmation to close", "!document.querySelector('#confirm-dialog').open");
  assert.equal(await evaluate("document.querySelector('[data-label=\"new.example\"]') !== null"), true);
  await click(newDomainMenu + " summary");
  await click(newDomainMenu + ' [value="remove-domain"]');
  await openDialog("confirm-dialog");
  await click('#confirm-dialog [value="confirm"]');
  await wait("the domain to be removed", "location.pathname === '/' && location.hash === '#domains' && document.querySelector('#domains') && !document.querySelector('[data-label=\"new.example\"]')");

  await viewport(390, 844);
  await chooseTheme("light");
  assert.equal(await theme(), "light");
  await chooseTheme("system");
  assert.equal(await theme(), "dark");
  await navigate("addresses");
  assert.equal(await evaluate("document.documentElement.scrollWidth"), 390);
  assert.equal(await evaluate("getComputedStyle(document.querySelector('#addresses .inventory tbody tr')).display"), "grid");
  assert.equal(await evaluate("[...document.querySelectorAll('[data-nav]')].every(link => link.getBoundingClientRect().right <= innerWidth)"), true);
  await click('[data-open-dialog="ip-dialog"]');
  await openDialog("ip-dialog");
  assert.equal(await evaluate("document.querySelector('#ip-dialog').getBoundingClientRect().right <= innerWidth"), true);
  await setField("#ip-dialog [name=value]", "2001:db8::42");
  await click('#ip-dialog [value="add-ip"]');
  await wait("the IPv6 block", "document.querySelector('[data-label^=\"2001:db8::42\"]') !== null");
  assert.equal(await evaluate("document.documentElement.scrollWidth"), 390);
}

const origin = process.env.EGRESSGUARD_TEST_URL;
const code = process.env.EGRESSGUARD_TEST_CODE;
assert(origin && code, "Run this script through TestBrowserDashboard");
const chromeBinary = process.env.BROWSER_BIN || "google-chrome";
const profile = await mkdtemp(join(tmpdir(), "egressguard-browser-"));
const browser = spawn(chromeBinary, [
  "--headless", "--disable-gpu", "--disable-dev-shm-usage", "--disable-background-networking",
  "--no-first-run", "--no-default-browser-check", "--remote-debugging-port=0",
  "--user-data-dir=" + profile, "about:blank",
], { stdio: "ignore" });
const browserClosed = once(browser, "close").catch(() => undefined);
let launchError;
browser.once("error", (error) => { launchError = error; });
let socket;

try {
  const debugPort = await waitFor("Chrome to start", async () => {
    if (launchError) throw launchError;
    if (browser.exitCode !== null) throw new Error("Chrome exited with status " + browser.exitCode);
    try {
      return (await readFile(join(profile, "DevToolsActivePort"), "utf8")).split("\n")[0];
    } catch (error) {
      if (error.code !== "ENOENT") throw error;
      return undefined;
    }
  });
  const targets = await (await fetch("http://127.0.0.1:" + debugPort + "/json/list", {
    signal: AbortSignal.timeout(waitTimeout),
  })).json();
  const page = targets.find((target) => target.type === "page");
  assert(page, "Chrome did not create a tab");
  socket = new WebSocket(page.webSocketDebuggerUrl);
  await once(socket, "open", { signal: AbortSignal.timeout(waitTimeout) });
  await testDashboard(connectDevTools(socket), origin, code);
  console.log("Dashboard navigation, dialogs, confirmation, themes, and mobile passed.");
} finally {
  socket?.close();
  browser.kill();
  await Promise.race([browserClosed, delay(2_000, undefined, { ref: false })]);
  if (browser.exitCode === null && browser.signalCode === null) browser.kill("SIGKILL");
  await rm(profile, { recursive: true, force: true, maxRetries: 3 });
}
