'use strict';

const { test, after } = require('node:test');
const assert = require('node:assert/strict');
const Module = require('node:module');

class FakeEmitter {
  constructor() {
    this.handlers = new Map();
  }
  on(event, fn) {
    const list = this.handlers.get(event);
    if (list) list.push(fn);
    else this.handlers.set(event, [fn]);
    return this;
  }
  removeListener(event, fn) {
    const list = this.handlers.get(event);
    if (list) {
      const i = list.indexOf(fn);
      if (i !== -1) list.splice(i, 1);
    }
    return this;
  }
  emit(event, ...args) {
    for (const fn of [...(this.handlers.get(event) || [])]) fn(...args);
  }
  listenerCount(event) {
    return (this.handlers.get(event) || []).length;
  }
}

class FakeSession extends FakeEmitter {
  async send() {
    return {};
  }
  async detach() {}
}

class FakePage extends FakeEmitter {
  constructor() {
    super();
    this.closed = false;
    this.currentURL = 'about:blank';
  }
  isClosed() {
    return this.closed;
  }
  url() {
    return this.currentURL;
  }
  name() {
    return '';
  }
  parentFrame() {
    return null;
  }
  async close() {
    if (this.closed) return;
    this.closed = true;
    this.emit('close');
  }
  async title() {
    return '';
  }
  async goto(url) {
    this.currentURL = url;
    return null;
  }
  mainFrame() {
    return this;
  }
  locator() {
    return {
      click: async () => {
        if (this.onClick) await this.onClick();
      },
    };
  }
  get mouse() {
    return {
      click: async () => {
        if (this.onMouseClick) await this.onMouseClick();
      },
      move: async () => {},
    };
  }
  async evaluate(fn, arg) {
    if (this.onEvaluate) return await this.onEvaluate(fn, arg);
    return undefined;
  }
}

class FakeContext extends FakeEmitter {
  constructor() {
    super();
    this.pagesList = [new FakePage()];
    this.lastSession = null;
  }
  pages() {
    return this.pagesList.filter((p) => !p.isClosed());
  }
  async newPage() {
    const p = new FakePage();
    this.pagesList.push(p);
    this.emit('page', p);
    return p;
  }
  async close() {
    for (const p of this.pagesList) await p.close();
    this.emit('close');
  }
  async newCDPSession() {
    this.lastSession = new FakeSession();
    return this.lastSession;
  }
  browser() {
    return { newBrowserCDPSession: async () => new FakeSession() };
  }
}

const contexts = [];
const fakeChromium = {
  launchPersistentContext: async () => {
    const context = new FakeContext();
    contexts.push(context);
    return context;
  },
};

const originalLoad = Module._load;
Module._load = function (request, parent, isMain) {
  if (request === 'patchright') return { chromium: fakeChromium };
  return originalLoad.call(this, request, parent, isMain);
};
const { createBackend } = require('./shim.js');
after(() => {
  Module._load = originalLoad;
});

function harness() {
  const backend = createBackend({ fileChooserSettleMs: 0, probeFileChooser: false });
  const events = [];
  backend.attach((event, params) => events.push({ event, params }));
  return { backend, events };
}

async function launch(backend) {
  const { context } = await backend.call('launchPersistentContext', { userDataDir: '/tmp/odda-test', args: [] });
  return { context, fake: contexts.at(-1) };
}

function fakeDialog({ onAccept, onDismiss } = {}) {
  return {
    type: () => 'alert',
    message: () => 'hi',
    defaultValue: () => '',
    accept: async () => {
      if (onAccept) await onAccept();
    },
    dismiss: async () => {
      if (onDismiss) await onDismiss();
    },
  };
}

function fakeFileChooser({ multiple = false, accept = '', connected = true, setFilesErr = null } = {}) {
  const state = {
    disposed: 0,
    files: null,
    cancelled: 0,
    cancelBubbles: null,
    connected,
    setFilesErr,
  };
  const node = {
    getAttribute: (name) => (name === 'accept' ? accept : null),
    get isConnected() {
      return state.connected;
    },
    dispatchEvent: (ev) => {
      if (ev && ev.type === 'cancel') {
        state.cancelled++;
        state.cancelBubbles = Boolean(ev.bubbles);
      }
      return true;
    },
  };
  const element = {
    evaluate: async (fn) => fn(node),
    dispose: async () => {
      state.disposed++;
    },
  };
  const chooser = {
    isMultiple: () => multiple,
    element: () => element,
    setFiles: async (files) => {
      if (state.setFilesErr) throw state.setFilesErr;
      state.files = files;
    },
  };
  return { chooser, state };
}

test('detach and page close release their records and listeners', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  assert.deepEqual(backend.stats(), { contexts: 1, pages: 1, sessions: 0, dialogs: 0, fileChoosers: 0 });

  const page = await backend.call('contextNewPage', { context });
  await backend.call('pageOn', { page: page.page, event: 'framenavigated' });
  const session = await backend.call('contextNewCDPSession', { context, page: page.page });
  await backend.call('cdpOn', { session: session.session, event: 'Debugger.scriptParsed' });
  assert.deepEqual(backend.stats(), { contexts: 1, pages: 2, sessions: 1, dialogs: 0, fileChoosers: 0 });
  assert.equal(fake.lastSession.listenerCount('Debugger.scriptParsed'), 1);
  assert.equal(fake.pagesList.at(-1).listenerCount('framenavigated'), 2);
  assert.equal(fake.pagesList.at(-1).listenerCount('filechooser'), 1);

  await backend.call('cdpDetach', { session: session.session });
  assert.equal(backend.stats().sessions, 0);
  assert.equal(fake.lastSession.listenerCount('Debugger.scriptParsed'), 0);

  await backend.call('pageClose', { page: page.page });
  assert.equal(backend.stats().pages, 1);
  assert.equal(fake.pagesList.at(-1).listenerCount('framenavigated'), 0);
  assert.equal(fake.pagesList.at(-1).listenerCount('filechooser'), 0);
  assert.equal(fake.pagesList.at(-1).listenerCount('close'), 0);
  assert.ok(events.some((e) => e.event === 'pageClose' && e.params.page === page.page));
});

test('closing a page drops its unhandled session and dialog', async () => {
  const { backend } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  await backend.call('contextNewCDPSession', { context, page: page.page });
  fake.pagesList.at(-1).emit('dialog', fakeDialog());
  assert.equal(backend.stats().sessions, 1);
  assert.equal(backend.stats().dialogs, 1);

  await backend.call('pageClose', { page: page.page });
  assert.equal(backend.stats().pages, 1);
  assert.equal(backend.stats().sessions, 0);
  assert.equal(backend.stats().dialogs, 0);
});

test('handled dialogs are forgotten', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  fake.pagesList.at(-1).emit('dialog', fakeDialog());
  assert.equal(backend.stats().dialogs, 1);

  await backend.call('pageOn', { page: page.page, event: 'dialog' });
  const opened = events.find((e) => e.event === 'pageDialog');
  assert.equal(opened.params.message, 'hi');

  await backend.call('dialogAccept', { dialog: opened.params.id });
  assert.equal(backend.stats().dialogs, 0);
  await assert.rejects(backend.call('dialogAccept', { dialog: opened.params.id }), /already handled/);
});

test('handled dialog tombstones stay bounded', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  await backend.call('pageOn', { page: page.page, event: 'dialog' });
  const ids = [];
  for (let i = 0; i < 300; i++) {
    fake.pagesList.at(-1).emit('dialog', fakeDialog());
    const id = events.at(-1).params.id;
    ids.push(id);
    await backend.call('dialogAccept', { dialog: id });
  }
  assert.equal(backend.stats().dialogs, 0);
  await assert.rejects(backend.call('dialogAccept', { dialog: ids[0] }), /Unknown dialog/);
  await assert.rejects(backend.call('dialogAccept', { dialog: ids.at(-1) }), /already handled/);
});

test('closed pages keep idempotent close, last url and target-closed errors', async () => {
  const { backend } = harness();
  const { context } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  await backend.call('pageGoto', { page: page.page, url: 'https://example.test/', timeout: 1000 });
  await backend.call('pageClose', { page: page.page });

  await backend.call('pageClose', { page: page.page });
  assert.deepEqual(await backend.call('pageURL', { page: page.page }), { url: 'https://example.test/' });
  await assert.rejects(backend.call('pageTitle', { page: page.page }), /has been closed/);
  await assert.rejects(backend.call('pageGoto', { page: page.page, url: 'https://x.test/', timeout: 1000 }), /has been closed/);
});

test('closed-page tombstones stay bounded', async () => {
  const { backend } = harness();
  const { context } = await launch(backend);
  const ids = [];
  for (let i = 0; i < 600; i++) {
    const page = await backend.call('contextNewPage', { context });
    ids.push(page.page);
    await backend.call('pageClose', { page: page.page });
  }
  assert.equal(backend.stats().pages, 1);
  await assert.rejects(backend.call('pageURL', { page: ids[0] }), /Unknown page/);
  assert.deepEqual(await backend.call('pageURL', { page: ids.at(-1) }), { url: 'about:blank' });
});

test('context close forgets contexts, pages, sessions and dialogs', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  await backend.call('contextNewCDPSession', { context, page: page.page });
  await backend.call('browserNewCDPSession', { context });
  fake.pagesList.at(-1).emit('dialog', fakeDialog());
  assert.deepEqual(backend.stats(), { contexts: 1, pages: 2, sessions: 2, dialogs: 1, fileChoosers: 0 });

  await backend.call('contextClose', { context });
  assert.deepEqual(backend.stats(), { contexts: 0, pages: 0, sessions: 0, dialogs: 0, fileChoosers: 0 });
  assert.ok(events.some((e) => e.event === 'contextClose' && e.params.context === context));
});

test('file chooser buffers until subscribed, fulfills, and disposes handle', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  const p = fake.pagesList.at(-1);
  const { chooser, state } = fakeFileChooser({ multiple: true, accept: 'image/*' });

  p.emit('filechooser', chooser);
  await new Promise((r) => setImmediate(r));
  assert.equal(backend.stats().fileChoosers, 1);
  assert.equal(events.filter((e) => e.event === 'pageFileChooser').length, 0);

  await backend.call('pageOn', { page: page.page, event: 'filechooser' });
  const opened = events.find((e) => e.event === 'pageFileChooser');
  assert.equal(opened.params.page, page.page);
  assert.equal(opened.params.multiple, true);
  assert.equal(opened.params.accept, 'image/*');

  await backend.call('fileChooserSetFiles', { fileChooser: opened.params.id, files: ['/tmp/a.png'], timeout: 5000 });
  assert.deepEqual(state.files, ['/tmp/a.png']);
  assert.equal(state.disposed, 1);
  assert.equal(backend.stats().fileChoosers, 0);
  await assert.rejects(
    backend.call('fileChooserSetFiles', { fileChooser: opened.params.id, files: ['/tmp/a.png'], timeout: 5000 }),
    /no longer active/,
  );
});

test('file chooser retains handle on recoverable setFiles error and clears on detached input', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  const p = fake.pagesList.at(-1);
  await backend.call('pageOn', { page: page.page, event: 'filechooser' });

  const { chooser, state } = fakeFileChooser({ setFilesErr: new Error('ENOENT: missing') });
  p.emit('filechooser', chooser);
  await new Promise((r) => setImmediate(r));
  const id = events.at(-1).params.id;
  assert.equal('accept' in events.at(-1).params, false);

  await assert.rejects(backend.call('fileChooserSetFiles', { fileChooser: id, files: ['/nope'], timeout: 5000 }), /ENOENT/);
  assert.equal(backend.stats().fileChoosers, 1);
  assert.equal(state.disposed, 0);

  state.setFilesErr = null;
  state.connected = false;
  await assert.rejects(
    backend.call('fileChooserSetFiles', { fileChooser: id, files: ['/ok'], timeout: 5000 }),
    (err) => err.name === 'DetachedFileChooserError',
  );
  assert.equal(backend.stats().fileChoosers, 0);
  assert.equal(state.disposed, 1);
});

test('fileChooserCancel dispatches bubbling cancel event and disposes handle', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  const p = fake.pagesList.at(-1);
  await backend.call('pageOn', { page: page.page, event: 'filechooser' });

  const { chooser, state } = fakeFileChooser();
  p.emit('filechooser', chooser);
  await new Promise((r) => setImmediate(r));
  const id = events.at(-1).params.id;

  await backend.call('fileChooserCancel', { fileChooser: id });
  assert.equal(state.cancelled, 1);
  assert.equal(state.cancelBubbles, true);
  assert.equal(state.disposed, 1);
  assert.equal(backend.stats().fileChoosers, 0);
});

test('replacing file chooser or main-frame navigation disposes previous chooser without cancel event', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  const p = fake.pagesList.at(-1);
  await backend.call('pageOn', { page: page.page, event: 'filechooser' });

  const first = fakeFileChooser();
  p.emit('filechooser', first.chooser);
  await new Promise((r) => setImmediate(r));

  const second = fakeFileChooser({ multiple: true });
  p.emit('filechooser', second.chooser);
  await new Promise((r) => setImmediate(r));
  assert.equal(first.state.disposed, 1);
  assert.equal(first.state.cancelled, 0);
  assert.equal(backend.stats().fileChoosers, 1);

  p.emit('framenavigated', { parentFrame: () => p });
  assert.equal(second.state.disposed, 0);
  assert.equal(backend.stats().fileChoosers, 1);

  p.emit('framenavigated', p);
  assert.equal(second.state.disposed, 1);
  assert.equal(second.state.cancelled, 0);
  assert.equal(backend.stats().fileChoosers, 0);
  assert.equal(events.filter((e) => e.event === 'pageFileChooser').length, 2);
});

test('click, mouseClick, evaluate and dialog actions flag fileChooser when triggered', async () => {
  const { backend, events } = harness();
  const { context, fake } = await launch(backend);
  const page = await backend.call('contextNewPage', { context });
  const p = fake.pagesList.at(-1);
  await backend.call('pageOn', { page: page.page, event: 'filechooser' });
  await backend.call('pageOn', { page: page.page, event: 'dialog' });

  assert.deepEqual(await backend.call('locatorClick', { page: page.page, ref: 'e1', timeout: 1000 }), {});

  p.onClick = () => p.emit('filechooser', fakeFileChooser().chooser);
  assert.deepEqual(await backend.call('locatorClick', { page: page.page, ref: 'e1', timeout: 1000 }), { fileChooser: true });

  p.onMouseClick = () => p.emit('filechooser', fakeFileChooser().chooser);
  assert.deepEqual(await backend.call('pageMouseClick', { page: page.page, x: 10, y: 10 }), { fileChooser: true });

  p.onEvaluate = (_fn, arg) => {
    if (arg && arg.expression === 'open()') p.emit('filechooser', fakeFileChooser().chooser);
    return 42;
  };
  assert.deepEqual(await backend.call('pageEvaluate', { page: page.page, expression: 'open()' }), { value: 42 });
  assert.deepEqual(await backend.call('pageSettleFileChooser', { page: page.page }), { fileChooser: true });
  assert.deepEqual(await backend.call('pageEvaluate', { page: page.page, expression: 'noop()' }), { value: 42 });
  assert.deepEqual(await backend.call('pageSettleFileChooser', { page: page.page }), {});

  p.emit('dialog', fakeDialog({ onAccept: () => p.emit('filechooser', fakeFileChooser().chooser) }));
  const dlg = events.filter((e) => e.event === 'pageDialog').at(-1).params.id;
  assert.deepEqual(await backend.call('dialogAccept', { dialog: dlg }), { fileChooser: true });
});
