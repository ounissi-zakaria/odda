'use strict';

require('node:module').enableCompileCache?.(require('node:path').join(__dirname, '.compile-cache'));

let chromium;
const pw = () => (chromium ??= require('patchright').chromium);

const PROTOCOL = 1;
const SHUTDOWN_GRACE_MS = 10000;
const WAIT_POLL_MS = 25;
const CONTEXT_LOST = /Execution context was destroyed|Cannot find context with specified id/;

const API_NAME_PREFIX = /^([a-z][A-Za-z]*)\.([A-Za-z]+)(: )/;
const ACRONYMS = { newCDPSession: 'new_cdp_session', newBrowserCDPSession: 'new_browser_cdp_session' };

function pythonApiName(message) {
  const match = API_NAME_PREFIX.exec(message);
  if (!match) return message;
  const [, receiver, method, sep] = match;
  const pythonMethod = ACRONYMS[method] ?? method.replace(/[A-Z]/g, (c) => '_' + c.toLowerCase());
  return receiver[0].toUpperCase() + receiver.slice(1) + '.' + pythonMethod + sep + message.slice(match[0].length);
}

function describeError(err) {
  if (err && typeof err === 'object') {
    const message = typeof err.message === 'string' ? err.message : String(err);
    return {
      name: typeof err.name === 'string' && err.name ? err.name : 'Error',
      message: pythonApiName(message),
    };
  }
  return { name: 'Error', message: String(err) };
}

function createLineReader(onLine) {
  let pending = '';
  return (chunk) => {
    let start = 0;
    let nl;
    while ((nl = chunk.indexOf('\n', start)) !== -1) {
      let line = chunk.slice(start, nl);
      start = nl + 1;
      if (line.endsWith('\r')) line = line.slice(0, -1);
      if (pending) {
        line = pending + line;
        pending = '';
      }
      if (line.length > 0) onLine(line);
    }
    pending += chunk.slice(start);
  };
}

function createServer({ input, output, call }) {
  const send = (msg) => output.write(JSON.stringify(msg) + '\n');
  const emit = (event, params) => send({ event, params });
  const fail = (id, name, message) => send({ id, error: { name, message } });
  const onLine = (line) => {
    let msg;
    try {
      msg = JSON.parse(line);
    } catch (e) {
      fail(null, 'ProtocolError', 'invalid JSON: ' + e.message);
      return;
    }
    const id = msg && typeof msg === 'object' ? msg.id : undefined;
    if (!msg || typeof msg !== 'object' || Array.isArray(msg) || typeof msg.method !== 'string') {
      fail(id === undefined ? null : id, 'ProtocolError', 'expected {"id", "method", "params"}');
      return;
    }
    const params = msg.params && typeof msg.params === 'object' ? msg.params : {};
    Promise.resolve()
      .then(() => call(msg.method, params))
      .then(
        (result) => {
          try {
            send({ id, result: result === undefined ? null : result });
          } catch (e) {
            fail(id, 'Error', 'unserializable result: ' + e.message);
          }
        },
        (err) => {
          const e = describeError(err);
          fail(id, e.name, e.message);
        },
      );
  };
  input.setEncoding('utf8');
  input.on('data', createLineReader(onLine));
  return { emit };
}

function frameInfo(frame) {
  const parent = frame.parentFrame();
  return {
    url: frame.url(),
    name: frame.name(),
    parentFrame: parent ? { url: parent.url(), name: parent.name() } : null,
  };
}

function serializeArg(arg) {
  if (arg === null || typeof arg !== 'object') return arg === undefined ? null : arg;
  if (arg instanceof Error) return { name: arg.name, message: arg.message };
  if (typeof arg.parentFrame === 'function') return frameInfo(arg);
  if (
    typeof arg.type === 'function' &&
    typeof arg.message === 'function' &&
    typeof arg.defaultValue === 'function'
  )
    return { type: arg.type(), message: arg.message(), defaultValue: arg.defaultValue() };
  if (typeof arg.url === 'function') return { url: arg.url() };
  try {
    return JSON.parse(JSON.stringify(arg));
  } catch {
    return {};
  }
}

function payloadFor(args) {
  if (args.length === 0) return {};
  if (args.length === 1) return serializeArg(args[0]);
  return args.map(serializeArg);
}

function normalizeCookie(cookie) {
  const copy = { name: cookie.name, value: cookie.value };
  for (const key of ['url', 'domain', 'path', 'sameSite', 'partitionKey']) {
    if (typeof cookie[key] === 'string' && cookie[key] !== '') copy[key] = cookie[key];
  }
  for (const key of ['httpOnly', 'secure']) {
    if (cookie[key] === true) copy[key] = true;
  }
  if (typeof cookie.expires === 'number' && cookie.expires !== 0) copy.expires = cookie.expires;
  return copy;
}

// See ADR-0057.
function evaluateInPage({ expression, arg }) {
  const run = (source) => {
    const result = globalThis.eval(source);
    return typeof result === 'function' ? result(arg) : result;
  };
  const settle = (value) => (typeof value === 'function' ? value(arg) : value);
  try {
    return run(expression);
  } catch (e) {
    if (!(e instanceof SyntaxError) || !/\bawait\b/.test(expression)) throw e;
    try {
      return Promise.resolve(run('(async () => (' + expression + '))()')).then(settle);
    } catch (e2) {
      if (!(e2 instanceof SyntaxError)) throw e2;
      return Promise.resolve(run('(async () => {\n' + expression + '\n})()')).then(settle);
    }
  }
}

function createBackend() {
  let emit = () => {};
  let nextId = 0;
  let nextDialog = 0;
  const contexts = new Map();
  const pages = new Map();
  const pageIds = new WeakMap();
  const sessions = new Map();
  const dialogs = new Map();
  const tombstones = [];
  const TOMBSTONE_LIMIT = 512;
  const dialogTombstones = [];
  const DIALOG_TOMBSTONE_LIMIT = 256;

  const get = (map, id, what) => {
    const rec = map.get(id);
    if (!rec) throw new Error(`Unknown ${what} ${id}`);
    return rec;
  };

  function forgetSession(id) {
    const rec = sessions.get(id);
    if (!rec) return;
    sessions.delete(id);
    for (const [event, listener] of rec.listeners) rec.session.removeListener(event, listener);
    rec.listeners.clear();
  }

  function forgetPage(id) {
    const rec = pages.get(id);
    if (!rec || !rec.page) return;
    const page = rec.page;
    rec.closed = true;
    rec.url = page.url();
    pageIds.delete(page);
    for (const [event, listener] of rec.listeners) page.removeListener(event, listener);
    rec.listeners.clear();
    page.removeListener('dialog', rec.dialogListener);
    page.removeListener('close', rec.closeListener);
    rec.page = null;
    rec.pendingDialogs = [];
    for (const [did, d] of dialogs) if (d.page === id) dialogs.delete(did);
    for (const sid of sessions.keys()) if (sessions.get(sid).page === id) forgetSession(sid);
    tombstones.push(id);
    if (tombstones.length > TOMBSTONE_LIMIT) {
      const old = tombstones.shift();
      if (pages.get(old)?.page === null) pages.delete(old);
    }
  }

  function forgetDialog(id) {
    const rec = dialogs.get(id);
    if (!rec || rec.handled) return;
    rec.handled = true;
    rec.dialog = null;
    dialogTombstones.push(id);
    if (dialogTombstones.length > DIALOG_TOMBSTONE_LIMIT) {
      const old = dialogTombstones.shift();
      if (dialogs.get(old)?.handled) dialogs.delete(old);
    }
  }

  function forgetContext(id) {
    contexts.delete(id);
    for (const pid of pages.keys()) if (pages.get(pid).contextId === id) forgetPage(pid);
    for (const sid of sessions.keys()) if (sessions.get(sid).contextId === id) forgetSession(sid);
    for (const [did, d] of dialogs) if (d.contextId === id) dialogs.delete(did);
  }

  function registerPage(page, contextId) {
    let id = pageIds.get(page);
    if (id !== undefined) return id;
    id = ++nextId;
    const rec = { page, contextId, dialogSubscribed: false, pendingDialogs: [], closed: page.isClosed(), listeners: new Map() };
    pageIds.set(page, id);
    pages.set(id, rec);
    // See ADR-0022.
    rec.dialogListener = (dialog) => {
      const did = 'd' + (++nextDialog);
      dialogs.set(did, { dialog, contextId, page: id, handled: false });
      const info = { id: did, type: dialog.type(), message: dialog.message(), defaultValue: dialog.defaultValue() };
      if (rec.dialogSubscribed) emit('pageDialog', { page: id, ...info });
      else rec.pendingDialogs.push(info);
    };
    rec.closeListener = () => {
      rec.closed = true;
      emit('pageClose', { page: id });
      forgetPage(id);
    };
    page.on('dialog', rec.dialogListener);
    page.on('close', rec.closeListener);
    return id;
  }

  const pageSummary = (id) => ({ page: id, closed: pages.get(id).closed });

  function registerSession(session, contextId, page) {
    const id = ++nextId;
    sessions.set(id, { session, contextId, page, listeners: new Map() });
    return id;
  }

  const page = (params) => {
    const rec = get(pages, params.page, 'page');
    if (!rec.page) throw new Error('Target page, context or browser has been closed');
    return rec.page;
  };
  const browserContext = (params) => get(contexts, params.context, 'context').context;

  const ops = {
    async hello() {
      return { protocol: PROTOCOL, node: process.version };
    },
    async launchPersistentContext(params) {
      const options = {
        headless: false,
        // See ADR-0039.
        viewport: null,
        ignoreDefaultArgs: true,
        args: Array.isArray(params.args) ? params.args : [],
      };
      if (params.executablePath) options.executablePath = params.executablePath;
      if (params.proxyServer) options.proxy = { server: params.proxyServer };
      if (params.env && typeof params.env === 'object') options.env = params.env;
      const context = await pw().launchPersistentContext(params.userDataDir, options);
      const id = ++nextId;
      contexts.set(id, { context });
      const result = { context: id, pages: context.pages().map((p) => pageSummary(registerPage(p, id))) };
      context.on('page', (p) => emit('page', { context: id, ...pageSummary(registerPage(p, id)) }));
      context.on('close', () => {
        emit('contextClose', { context: id });
        forgetContext(id);
      });
      return result;
    },
    async contextClose(params) {
      await browserContext(params).close();
      forgetContext(params.context);
      return {};
    },
    async contextNewPage(params) {
      const contextId = params.context;
      return pageSummary(registerPage(await browserContext(params).newPage(), contextId));
    },
    async contextPages(params) {
      const contextId = params.context;
      return { pages: browserContext(params).pages().map((p) => pageSummary(registerPage(p, contextId))) };
    },
    async contextCookies(params) {
      const urls = Array.isArray(params.urls) ? params.urls : [];
      return { cookies: await browserContext(params).cookies(urls) };
    },
    async contextClearCookies(params) {
      const options = {};
      if (params.name) options.name = params.name;
      if (params.domain) options.domain = params.domain;
      if (params.path) options.path = params.path;
      await browserContext(params).clearCookies(options);
      return {};
    },
    async contextAddCookies(params) {
      const cookies = (Array.isArray(params.cookies) ? params.cookies : []).map(normalizeCookie);
      await browserContext(params).addCookies(cookies);
      return {};
    },
    async contextNewCDPSession(params) {
      return { session: registerSession(await browserContext(params).newCDPSession(page(params)), params.context, params.page) };
    },
    async browserNewCDPSession(params) {
      const browser = browserContext(params).browser();
      if (!browser) throw new Error('Browser is not available for this context');
      return { session: registerSession(await browser.newBrowserCDPSession(), params.context, 0) };
    },
    async cdpSend(params) {
      const result = await get(sessions, params.session, 'CDP session').session.send(params.method, params.params || {});
      return { result: result && typeof result === 'object' ? result : {} };
    },
    cdpOn(params) {
      const rec = get(sessions, params.session, 'CDP session');
      if (!rec.listeners.has(params.event)) {
        const listener = (payload) => emit('cdpEvent', { session: params.session, event: params.event, payload: payload ?? {} });
        rec.listeners.set(params.event, listener);
        rec.session.on(params.event, listener);
      }
      return {};
    },
    async cdpDetach(params) {
      const rec = get(sessions, params.session, 'CDP session');
      forgetSession(params.session);
      await rec.session.detach();
      return {};
    },
    async pageClose(params) {
      const rec = get(pages, params.page, 'page');
      if (!rec.page) return {};
      await rec.page.close();
      return {};
    },
    async pageURL(params) {
      const rec = get(pages, params.page, 'page');
      return { url: rec.page ? rec.page.url() : rec.url };
    },
    async pageTitle(params) {
      return { title: await page(params).title() };
    },
    async pageGoto(params) {
      const options = { timeout: params.timeout };
      if (params.waitUntil) options.waitUntil = params.waitUntil;
      const response = await page(params).goto(params.url, options);
      return {
        navigation: response
          ? { url: response.url(), status: response.status(), headers: response.headers() }
          : null,
      };
    },
    async pageEvaluate(params) {
      const value = await page(params).evaluate(evaluateInPage, { expression: params.expression }, undefined, false);
      return { value };
    },
    async pageWaitForFunction(params) {
      let timer;
      let stopped = false;
      const expired = new Promise((_, reject) => {
        if (!(params.timeout > 0)) return;
        timer = setTimeout(() => {
          const err = new Error(`page.waitForFunction: Timeout ${params.timeout}ms exceeded.`);
          err.name = 'TimeoutError';
          reject(err);
        }, params.timeout);
        timer.unref();
      });
      const poll = (async () => {
        while (!stopped) {
          let handle;
          // See ADR-0057.
          try {
            handle = await page(params).evaluateHandle(evaluateInPage, { expression: params.expression, arg: params.arg }, undefined, false);
          } catch (e) {
            if (!CONTEXT_LOST.test(describeError(e).message)) throw e;
            await new Promise((resolve) => setTimeout(resolve, WAIT_POLL_MS));
            continue;
          }
          let value;
          try {
            value = await handle.jsonValue();
          } catch {
            value = handle.toString();
          }
          handle.dispose();
          if (stopped) return;
          if (value) return value;
          await new Promise((resolve) => setTimeout(resolve, WAIT_POLL_MS));
        }
      })();
      try {
        return { value: await Promise.race([poll, expired]) };
      } finally {
        stopped = true;
        clearTimeout(timer);
      }
    },
    async pageScreenshot(params) {
      const buffer = await page(params).screenshot({ type: params.type, fullPage: false });
      return { data: buffer.toString('base64') };
    },
    async pageAriaSnapshot(params) {
      const options = {};
      if (params.mode) options.mode = params.mode;
      if (params.depth !== null && params.depth !== undefined) options.depth = params.depth;
      if (params.boxes) options.boxes = true;
      return { snapshot: await page(params).ariaSnapshot(options) };
    },
    async pageMouseClick(params) {
      await page(params).mouse.click(params.x, params.y);
      return {};
    },
    async pageMouseMove(params) {
      await page(params).mouse.move(params.x, params.y);
      return {};
    },
    pageOn(params) {
      const id = params.page;
      const rec = get(pages, id, 'page');
      const event = params.event;
      if (event === 'close') return {};
      if (!rec.page) return {};
      if (event === 'dialog') {
        rec.dialogSubscribed = true;
        for (const info of rec.pendingDialogs) emit('pageDialog', { page: id, ...info });
        rec.pendingDialogs = [];
        return {};
      }
      if (!rec.listeners.has(event)) {
        const listener = (...args) => emit('pageEvent', { page: id, event, payload: payloadFor(args) });
        rec.listeners.set(event, listener);
        rec.page.on(event, listener);
      }
      return {};
    },
    async locatorClick(params) {
      await page(params).locator('aria-ref=' + params.ref).click({ timeout: params.timeout });
      return {};
    },
    async locatorFill(params) {
      await page(params).locator('aria-ref=' + params.ref).fill(params.value, { timeout: params.timeout });
      return {};
    },
    async locatorHover(params) {
      await page(params).locator('aria-ref=' + params.ref).hover({ timeout: params.timeout });
      return {};
    },
    async locatorSetInputFiles(params) {
      await page(params)
        .locator('aria-ref=' + params.ref)
        .setInputFiles(Array.isArray(params.files) ? params.files : [], { timeout: params.timeout });
      return {};
    },
    async dialogAccept(params) {
      const rec = get(dialogs, params.dialog, 'dialog');
      if (rec.handled) throw new Error('Cannot accept dialog which is already handled!');
      await rec.dialog.accept(params.promptText || undefined);
      forgetDialog(params.dialog);
      return {};
    },
    async dialogDismiss(params) {
      const rec = get(dialogs, params.dialog, 'dialog');
      if (rec.handled) throw new Error('Cannot dismiss dialog which is already handled!');
      await rec.dialog.dismiss();
      forgetDialog(params.dialog);
      return {};
    },
  };

  return {
    call(method, params) {
      const op = ops[method];
      if (typeof op !== 'function') throw new Error(`Unknown method ${method}`);
      return op(params);
    },
    attach(emitFn) {
      emit = emitFn;
    },
    async shutdown() {
      const closing = [...contexts.values()].map(({ context }) =>
        context.close().catch(() => {}),
      );
      await Promise.allSettled(closing);
    },
    stats() {
      let live = 0;
      for (const rec of pages.values()) if (rec.page) live++;
      let pending = 0;
      for (const rec of dialogs.values()) if (!rec.handled) pending++;
      return { contexts: contexts.size, pages: live, sessions: sessions.size, dialogs: pending };
    },
  };
}

function main() {
  process.on('unhandledRejection', (e) => {
    process.stderr.write(`driver: unhandled rejection: ${(e && e.stack) || e}\n`);
  });
  process.stdout.on('error', () => process.exit(0));
  const backend = createBackend();
  const server = createServer({ input: process.stdin, output: process.stdout, call: backend.call });
  backend.attach(server.emit);
  let shuttingDown = false;
  const exit = () => {
    if (shuttingDown) return false;
    shuttingDown = true;
    return true;
  };
  const shutdown = () => {
    if (!exit()) return;
    setTimeout(() => process.exit(0), SHUTDOWN_GRACE_MS);
    backend.shutdown().then(() => process.exit(0), () => process.exit(0));
  };
  process.stdin.on('end', shutdown);
  process.stdin.on('error', shutdown);
  process.on('SIGTERM', shutdown);
  process.on('SIGINT', shutdown);
}

module.exports = { PROTOCOL, createLineReader, createServer, createBackend, describeError, evaluateInPage, pythonApiName };

if (require.main === module) main();
