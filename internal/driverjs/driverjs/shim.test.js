'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { PassThrough } = require('node:stream');
const { spawn } = require('node:child_process');
const path = require('node:path');
const { PROTOCOL, createLineReader, createServer, createBackend, describeError, evaluateInPage, pythonApiName } = require('./shim.js');

function harness(backend) {
  const input = new PassThrough();
  const output = new PassThrough();
  let buffer = '';
  const messages = [];
  const responses = [];
  const waiters = new Map();
  let nextId = 0;
  output.on('data', (chunk) => {
    buffer += chunk;
    let nl;
    while ((nl = buffer.indexOf('\n')) !== -1) {
      const line = buffer.slice(0, nl);
      buffer = buffer.slice(nl + 1);
      assert.ok(line.length > 0, 'no empty lines on the wire');
      const msg = JSON.parse(line);
      if (msg.event) messages.push(msg);
      else {
        assert.ok('id' in msg, 'responses carry an id');
        responses.push(msg);
        const waiter = waiters.get(msg.id);
        waiters.delete(msg.id);
        if (waiter) waiter(msg);
      }
    }
  });
  const server = createServer({ input, output, call: backend.call });
  if (backend.attach) backend.attach(server.emit);
  return {
    input,
    messages,
    responses,
    events: (name) => messages.filter((m) => m.event === name),
    call(method, params) {
      const id = ++nextId;
      return new Promise((resolve) => {
        waiters.set(id, resolve);
        input.write(JSON.stringify({ id, method, params }) + '\n');
      });
    },
    write: (text) => input.write(text),
  };
}

test('line reader splits lines across chunks in order', () => {
  const lines = [];
  const feed = createLineReader((line) => lines.push(line));
  feed('{"id":1');
  feed(', "m');
  feed('ethod":"a"}\r\n{"id"');
  feed(':2}\n\n{"id":3}');
  assert.deepEqual(lines, ['{"id":1, "method":"a"}', '{"id":2}']);
  feed('\n{"id":4}\n');
  assert.deepEqual(lines, ['{"id":1, "method":"a"}', '{"id":2}', '{"id":3}', '{"id":4}']);
});

test('responses echo ids and carry results', async () => {
  const h = harness({ call: async (method, params) => ({ method, params }) });
  const r = await h.call('echo', { x: [1, 2, 3], y: null });
  assert.deepEqual(r, { id: 1, result: { method: 'echo', params: { x: [1, 2, 3], y: null } } });
  const none = await h.call('nothing');
  assert.deepEqual(none, { id: 2, result: { method: 'nothing', params: {} } });
});

test('malformed frames are rejected with a null id and do not kill the stream', async () => {
  const h = harness({ call: async () => 'ok' });
  h.write('not json\n');
  h.write('{"id":"keep-me","method":1}\n');
  h.write('[1,2]\n');
  h.write('null\n');
  h.write('{"id":5,"method":"ping"}\n');
  await new Promise((resolve) => setImmediate(resolve));
  const errors = h.responses.filter((m) => m.error);
  assert.equal(errors.length, 4);
  assert.deepEqual(errors.map((m) => m.id), [null, 'keep-me', null, null]);
  assert.ok(errors.every((m) => m.error.name === 'ProtocolError'));
  assert.match(errors[0].error.message, /^invalid JSON: /);
  assert.equal(errors[1].error.message, 'expected {"id", "method", "params"}');
  assert.deepEqual(h.responses.at(-1), { id: 5, result: 'ok' });
});

test('backend errors carry name and message verbatim', async () => {
  const h = harness({
    call: async (method) => {
      if (method === 'timeout') {
        throw Object.assign(new Error('Timeout 5000ms exceeded.\nCall log:'), { name: 'TimeoutError' });
      }
      if (method === 'string') throw 'plain string';
      if (method === 'object') throw { code: 3 };
      return 'ok';
    },
  });
  const timeout = await h.call('timeout');
  assert.deepEqual(timeout, { id: 1, error: { name: 'TimeoutError', message: 'Timeout 5000ms exceeded.\nCall log:' } });
  assert.deepEqual(await h.call('string'), { id: 2, error: { name: 'Error', message: 'plain string' } });
  assert.deepEqual(await h.call('object'), { id: 3, error: { name: 'Error', message: '[object Object]' } });
  assert.deepEqual(await h.call('ok'), { id: 4, result: 'ok' });
});

test('slow calls do not block fast ones and ids stay matched', async () => {
  const h = harness({
    call: async (method) => {
      if (method === 'slow') await new Promise((resolve) => setTimeout(resolve, 150));
      return method;
    },
  });
  const order = [];
  const track = (p) => p.then((m) => order.push(m.result));
  const slow = track(h.call('slow'));
  const fast = track(h.call('fast'));
  await Promise.all([slow, fast]);
  assert.deepEqual(order, ['fast', 'slow']);

  const many = [];
  for (let i = 0; i < 200; i++) many.push(h.call('ping', { i }));
  const results = await Promise.all(many);
  results.forEach((r, idx) => assert.deepEqual(r, { id: idx + 3, result: 'ping' }));
});

test('events are emitted as {event, params} frames', async () => {
  let emit = () => {};
  const h = harness({ call: async () => ({}), attach(e) { emit = e; } });
  emit('pageDialog', { page: 2, id: 'd1', type: 'alert', message: 'hi', defaultValue: '' });
  emit('cdpEvent', { session: 3, event: 'Debugger.scriptParsed', payload: {} });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(h.events('pageDialog'), [{ event: 'pageDialog', params: { page: 2, id: 'd1', type: 'alert', message: 'hi', defaultValue: '' } }]);
  assert.deepEqual(h.events('cdpEvent'), [{ event: 'cdpEvent', params: { session: 3, event: 'Debugger.scriptParsed', payload: {} } }]);
  assert.equal(h.messages.length, 2);
});

test('large payloads round trip on a single line', async () => {
  const big = 'x'.repeat(1024 * 1024);
  const h = harness({ call: async (m, p) => p.text });
  const r = await h.call('echo', { text: big });
  assert.equal(r.result.length, big.length);
});

test('real backend: hello reports the protocol, unknown methods and handles fail', async () => {
  const h = harness(createBackend());
  const hello = await h.call('hello');
  assert.deepEqual(hello, { id: 1, result: { protocol: PROTOCOL, node: process.version } });
  const unknown = await h.call('nope');
  assert.equal(unknown.error.message, 'Unknown method nope');
  const page = await h.call('pageURL', { page: 99 });
  assert.equal(page.error.message, 'Unknown page 99');
  const cdp = await h.call('cdpSend', { session: 5, method: 'X' });
  assert.equal(cdp.error.message, 'Unknown CDP session 5');
});

test('pythonApiName rewrites the Node client prefix to the Python driver form', () => {
  assert.equal(pythonApiName('page.evaluate: Error: boom'), 'Page.evaluate: Error: boom');
  assert.equal(pythonApiName('locator.click: Timeout 5ms exceeded.'), 'Locator.click: Timeout 5ms exceeded.');
  assert.equal(pythonApiName('browserContext.newCDPSession: closed'), 'BrowserContext.new_cdp_session: closed');
  assert.equal(pythonApiName('browserType.launchPersistentContext: Failed to launch'), 'BrowserType.launch_persistent_context: Failed to launch');
  assert.equal(pythonApiName('page.ariaSnapshot: oops'), 'Page.aria_snapshot: oops');
  assert.equal(pythonApiName('net::ERR_FAILED at http://x'), 'net::ERR_FAILED at http://x');
  assert.equal(pythonApiName('Connection closed'), 'Connection closed');
  assert.deepEqual(describeError(new Error('page.goto: net::ERR_FAILED')), { name: 'Error', message: 'Page.goto: net::ERR_FAILED' });
  assert.deepEqual(describeError(null), { name: 'Error', message: 'null' });
});

test('shim entrypoint speaks the same framing over real stdio and exits on EOF', async () => {
  const child = spawn(process.execPath, [path.join(__dirname, 'shim.js')], { stdio: ['pipe', 'pipe', 'pipe'] });
  let out = '';
  let err = '';
  child.stdout.on('data', (d) => { out += d; });
  child.stderr.on('data', (d) => { err += d; });
  child.stdin.write('{"id":1,"method":"hello"}\n');
  child.stdin.write('{"id":2,"method":"pageTitle","params":{"page":4}}\n');
  child.stdin.write('garbage\n');
  const exited = new Promise((resolve) => child.on('exit', (code, signal) => resolve({ code, signal })));
  await new Promise((resolve) => {
    const tick = () => (out.split('\n').filter(Boolean).length >= 3 ? resolve() : setTimeout(tick, 10));
    tick();
  });
  child.stdin.end();
  const { code } = await exited;
  const lines = out.split('\n').filter(Boolean).map((l) => JSON.parse(l));
  assert.deepEqual(lines.find((l) => l.id === 1), { id: 1, result: { protocol: PROTOCOL, node: process.version } });
  assert.equal(lines.find((l) => l.id === 2).error.message, 'Unknown page 4');
  assert.deepEqual(lines.find((l) => l.id === null), { id: null, error: { name: 'ProtocolError', message: lines.find((l) => l.id === null).error.message } });
  assert.equal(lines.length, 3);
  assert.equal(code, 0);
  assert.equal(err, '');
});

test('evaluateInPage keeps sync semantics and lifts a script that awaits into an async function', async () => {
  assert.equal(evaluateInPage({ expression: '1 + 1' }), 2);
  assert.equal(evaluateInPage({ expression: 'let a = 1; a + 1' }), 2);
  assert.equal(evaluateInPage({ expression: '() => 7' }), 7);
  assert.equal(evaluateInPage({ expression: '(a) => a + 1', arg: 1 }), 2);
  assert.equal(evaluateInPage({ expression: 'const s = "await"; s.length' }), 5);
  assert.equal(await evaluateInPage({ expression: 'await Promise.resolve(41)' }), 41);
  assert.equal(await evaluateInPage({ expression: 'const r = await Promise.resolve(41); return r + 1' }), 42);
  assert.equal(await evaluateInPage({ expression: 'async () => await Promise.resolve(3)' }), 3);
  assert.throws(() => evaluateInPage({ expression: '1 +' }), SyntaxError);
  assert.throws(() => evaluateInPage({ expression: 'await 1 +' }), SyntaxError);
  assert.throws(() => evaluateInPage({ expression: "await 'x'.nope(" }), SyntaxError);
});
