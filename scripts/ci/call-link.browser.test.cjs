'use strict';
// One check in a real browser: Phone's page script, in a frame with the core's exact
// sandbox list, turns a click-to-call answer that carries open_url into a link, and a
// person's click on that link opens a new window. Everything is local and synthetic:
// a server in this process stands in for the core and for Phone's endpoint, and the
// address to open is on this machine, never a real provider's.
//
// It can't show that the browser hands a zoomphonecall address to an installed app.
// That is checked by hand before a release.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const http = require('node:http');
const {spawn} = require('node:child_process');

// staffFrameSandbox in the core's internal/modules/http.go. It has no allow-same-origin.
const coreSandbox = 'allow-scripts allow-forms allow-downloads allow-popups allow-popups-to-escape-sandbox';
const framePath = '/m/phone/matter/click-to-call';
const number = '+15555550100';

function browserPath() {
  for (const named of [process.env.CHROME_BIN, process.env.CHROME_PATH]) {
    if (named && fs.existsSync(named)) return named;
  }
  for (const dir of (process.env.PATH || '').split(path.delimiter)) {
    for (const name of ['google-chrome', 'google-chrome-stable', 'chromium', 'chromium-browser']) {
      const candidate = path.join(dir, name);
      if (dir && fs.existsSync(candidate)) return candidate;
    }
  }
  throw new Error('No Chrome or Chromium was found. Set CHROME_BIN to one.');
}

// The DevTools protocol over the browser's own pipe: JSON messages ended by a zero byte.
class Browser {
  constructor(child) {
    this.child = child;
    this.next = 1;
    this.pending = new Map();
    this.events = [];
    let buffered = '';
    child.stdio[4].setEncoding('utf8');
    child.stdio[4].on('data', chunk => {
      buffered += chunk;
      for (let end = buffered.indexOf('\0'); end >= 0; end = buffered.indexOf('\0')) {
        const message = JSON.parse(buffered.slice(0, end));
        buffered = buffered.slice(end + 1);
        if (message.id) {
          const waiting = this.pending.get(message.id);
          this.pending.delete(message.id);
          if (message.error) waiting.reject(new Error(waiting.method + ': ' + message.error.message));
          else waiting.resolve(message.result);
        } else {
          this.events.push(message);
          if (this.onEvent) this.onEvent(message);
        }
      }
    });
  }
  send(method, params = {}, sessionId) {
    const id = this.next++;
    const message = {id, method, params};
    if (sessionId) message.sessionId = sessionId;
    this.child.stdio[3].write(JSON.stringify(message) + '\0');
    return new Promise((resolve, reject) => this.pending.set(id, {resolve, reject, method}));
  }
}

const pause = ms => new Promise(resolve => setTimeout(resolve, ms));
// Waits for check to give a value. While it gives none, again runs about once a
// second: a click sent before the browser has drawn the frame reaches nothing, so
// the click is repeated until it lands. On a timeout, state says what the page held.
async function until(what, check, {again, state} = {}) {
  for (let waited = 0; waited < 30000; waited += 50) {
    const value = await check();
    if (value !== undefined && value !== false && value !== null) return value;
    if (again && waited > 0 && waited % 1000 === 0) await again();
    await pause(50);
  }
  throw new Error('Timed out waiting for ' + what + (state ? '. ' + await state() : ''));
}

test('in the core\'s sandboxed frame, Call shows a link and clicking it opens a new window', async t => {
  const posts = [];
  let openURL = '';
  const cors = {'Access-Control-Allow-Origin': '*', 'Access-Control-Allow-Headers': 'x-togavsu-context-token, x-csrf-token, content-type'};
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://127.0.0.1');
    if (req.method === 'GET' && url.pathname === '/modules/phone/matter') {
      res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
      res.end('<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Synthetic core page</title></head><body style="margin:0">' +
        '<iframe title="Click to call" src="' + framePath + '" sandbox="' + coreSandbox + '" referrerpolicy="no-referrer" style="border:0;display:block;width:800px;height:600px"></iframe></body></html>');
    } else if (req.method === 'GET' && url.pathname === framePath) {
      // The page as pages/layout.html and pages/clicktocall.html draw it, without htmx:
      // the page script's own form fallback posts the form.
      res.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
      res.end('<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Click to call</title><script src="/m/phone/static/phone.js" defer></script></head>' +
        '<body data-context="synthetic-context" data-csrf="synthetic-csrf"><main><h1>Click to call</h1><p id="action-result" role="status"></p>' +
        '<form method="post" action="/m/phone/api/click-to-call"><input type="hidden" name="csrf" value="synthetic-csrf"><input type="hidden" name="context" value="synthetic-context">' +
        '<input type="hidden" name="to_e164" value="' + number + '"><button>Call</button></form></main></body></html>');
    } else if (req.method === 'GET' && url.pathname === '/m/phone/static/phone.js') {
      res.writeHead(200, {'Content-Type': 'text/javascript; charset=utf-8'});
      res.end(fs.readFileSync('pages/phone.js'));
    } else if (req.method === 'OPTIONS' && url.pathname === '/m/phone/api/click-to-call') {
      res.writeHead(204, cors);
      res.end();
    } else if (req.method === 'POST' && url.pathname === '/m/phone/api/click-to-call') {
      let body = '';
      req.on('data', chunk => { body += chunk; });
      req.on('end', () => {
        posts.push({context: req.headers['x-togavsu-context-token'], to: new URLSearchParams(body).get('to_e164')});
        res.writeHead(201, {'Content-Type': 'application/json', ...cors});
        res.end(JSON.stringify({id: 'synthetic-intent', to_e164: number, matter_id: '', accepted: false, open_url: openURL}));
      });
    } else {
      res.writeHead(404);
      res.end();
    }
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => server.close());
  const origin = 'http://127.0.0.1:' + server.address().port;
  // An https address on this machine. Nothing answers it: the check is that the
  // browser opens a new window for it, not what the window then loads.
  openURL = 'https://127.0.0.1:' + server.address().port + '/synthetic-phone-app?to=%2B15555550100';

  const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'phone-call-link-'));
  const args = ['--headless=new', '--remote-debugging-pipe', '--no-first-run', '--no-default-browser-check', '--disable-gpu', '--user-data-dir=' + profile];
  // Chrome's own process sandbox needs kernel features a CI runner withholds. This is
  // not the frame's sandbox attribute, which is what the check is about.
  if (process.platform === 'linux') args.push('--no-sandbox');
  const child = spawn(browserPath(), [...args, 'about:blank'], {stdio: ['ignore', 'ignore', 'ignore', 'pipe', 'pipe']});
  const browser = new Browser(child);
  t.after(async () => {
    await Promise.race([browser.send('Browser.close').catch(() => {}), pause(3000)]);
    child.kill();
    await pause(200);
    fs.rmSync(profile, {recursive: true, force: true, maxRetries: 5, retryDelay: 200});
  });

  // Every script world the page and its frames make, wherever the browser runs them.
  const worlds = [];
  browser.onEvent = event => {
    if (event.method === 'Runtime.executionContextCreated') worlds.push({sessionId: event.sessionId, id: event.params.context.id});
    if (event.method === 'Target.attachedToTarget') {
      const session = event.params.sessionId;
      browser.send('Runtime.enable', {}, session).catch(() => {});
      browser.send('Target.setAutoAttach', {autoAttach: true, waitForDebuggerOnStart: false, flatten: true}, session).catch(() => {});
    }
  };
  // Runs an expression in the Phone frame and returns its value, or undefined while
  // the frame isn't there.
  const inFrame = async expression => {
    for (const world of [...worlds].reverse()) {
      try {
        const reply = await browser.send('Runtime.evaluate', {contextId: world.id, returnByValue: true,
          expression: 'location.pathname === ' + JSON.stringify(framePath) + ' ? (' + expression + ') : undefined'}, world.sessionId);
        if (!reply.exceptionDetails && reply.result.value !== undefined) return reply.result.value;
      } catch { /* a world that has gone away */ }
    }
    return undefined;
  };
  const click = async (session, point) => {
    for (const type of ['mousePressed', 'mouseReleased']) {
      await browser.send('Input.dispatchMouseEvent', {type, x: point.x, y: point.y, button: 'left', clickCount: 1}, session);
    }
  };
  const pages = () => {
    const seen = new Map();
    for (const event of browser.events) {
      if ((event.method === 'Target.targetCreated' || event.method === 'Target.targetInfoChanged') && event.params.targetInfo.type === 'page') {
        seen.set(event.params.targetInfo.targetId, event.params.targetInfo.url);
      }
      if (event.method === 'Target.targetDestroyed') seen.delete(event.params.targetId);
    }
    return seen;
  };

  await browser.send('Target.setDiscoverTargets', {discover: true});
  const {targetId} = await browser.send('Target.createTarget', {url: 'about:blank'});
  const {sessionId} = await browser.send('Target.attachToTarget', {targetId, flatten: true});
  await browser.send('Emulation.setDeviceMetricsOverride', {width: 1000, height: 800, deviceScaleFactor: 1, mobile: false}, sessionId);
  await browser.send('Page.enable', {}, sessionId);
  await browser.send('Runtime.enable', {}, sessionId);
  await browser.send('Target.setAutoAttach', {autoAttach: true, waitForDebuggerOnStart: false, flatten: true}, sessionId);
  await browser.send('Page.navigate', {url: origin + '/modules/phone/matter'}, sessionId);

  // The frame sits at the page's top left corner, so a point in it is a point on the page.
  const centre = selector => '(() => { const el = document.querySelector(' + JSON.stringify(selector) + '); if (!el || document.readyState !== "complete") return undefined;' +
    ' const r = el.getBoundingClientRect(); return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2, origin: window.origin,' +
    ' href: el.getAttribute("href"), target: el.getAttribute("target"), rel: el.getAttribute("rel"), text: el.textContent,' +
    ' children: el.parentNode.childNodes.length, parent: el.parentNode.id}); })()';
  const state = async () => {
    const version = await browser.send('Browser.getVersion').catch(() => ({}));
    return 'Browser ' + version.product + '. Posts received: ' + JSON.stringify(posts) + '. The frame: ' +
      await inFrame('JSON.stringify({status: document.querySelector("#action-result").outerHTML, focused: document.activeElement && document.activeElement.tagName})') +
      '. Pages: ' + JSON.stringify([...pages()]);
  };
  const button = JSON.parse(await until('the Call button in the frame', () => inFrame(centre('form button')), {state}));
  assert.equal(button.origin, 'null', 'the frame must run without allow-same-origin, as the core frames it');
  assert.equal(button.text, 'Call');
  const before = pages().size;

  await click(sessionId, button);
  const link = JSON.parse(await until('the link in #action-result', () => inFrame(centre('#action-result a')),
    {state, again: () => posts.length === 0 ? click(sessionId, button) : undefined}));
  assert.ok(posts.length > 0, 'the Call button posts the form');
  for (const post of posts) assert.deepEqual(post, {context: 'synthetic-context', to: number});
  assert.equal(link.href, openURL);
  assert.equal(link.target, '_blank');
  assert.equal(link.rel, 'noopener noreferrer');
  assert.equal(link.text, 'Open your phone app to call ' + number);
  assert.equal(link.parent, 'action-result');
  assert.equal(link.children, 1, 'the link replaces what #action-result held');
  await pause(500);
  assert.equal(pages().size, before, 'the page script must not open the address itself');

  await click(sessionId, link);
  await until('a new window at the address', () => [...pages()].some(([id, url]) => id !== targetId && url.startsWith(openURL)),
    {state, again: () => pages().size === before ? click(sessionId, link) : undefined});
  assert.equal(pages().get(targetId), origin + '/modules/phone/matter', 'the core page stays where it was');
  assert.ok(await inFrame('document.querySelector("#action-result a") !== null'), 'the Phone frame stays where it was');
});
