(() => {
  if (!window.__oddaDocID) {
    try {
      if (window.top !== window && window.top.__oddaDocID) {
        window.__oddaDocID = window.top.__oddaDocID;
      }
    } catch (e) {}
    if (!window.__oddaDocID) {
      window.__oddaDocID = Date.now().toString(36) + '-' + Math.random().toString(36).slice(2, 10);
    }
  }

  var origJSONParse = JSON.parse;
  var origJSONStringify = JSON.stringify;
  var origStorageGet = (typeof Storage !== 'undefined' && Storage.prototype && Storage.prototype.getItem) || null;
  var origStorageSet = (typeof Storage !== 'undefined' && Storage.prototype && Storage.prototype.setItem) || null;
  var origStorageRemove = (typeof Storage !== 'undefined' && Storage.prototype && Storage.prototype.removeItem) || null;
  var textDecoder = null;
  try { if (typeof TextDecoder !== 'undefined') textDecoder = new TextDecoder('utf-8', {fatal: false}); } catch (e) {}
  var inInternal = false;

  var safeStringify = function(v) {
    try {
      return origJSONStringify(v, function(_k, val) {
        if (typeof val === 'bigint') return {type: 'bigint', value: String(val)};
        return val;
      });
    } catch (e) {
      return origJSONStringify({kind: 'error', error: String(e)});
    }
  };

  var HIST_KEYS = {wrap: '__odda_hist_wrap', lp: '__odda_hist_lp'};

  if (!window.__oddaHistState) {
    window.__oddaHistState = {wrap: null, lp: null, dirty: {wrap: false, lp: false}};
    var loadHist = function(key) {
      try {
        var raw = origStorageGet ? origStorageGet.call(window.sessionStorage, key) : window.sessionStorage.getItem(key);
        var arr = raw ? origJSONParse(raw) : [];
        return Array.isArray(arr) ? arr : [];
      } catch (e) { return []; }
    };
    var flushHist = function() {
      if (inInternal) return;
      inInternal = true;
      try {
        var st = window.__oddaHistState;
        var kinds = ['wrap', 'lp'];
        for (var i = 0; i < kinds.length; i++) {
          var k = kinds[i];
          if (!st.dirty[k] || !st[k]) continue;
          st.dirty[k] = false;
          var serialized = safeStringify(st[k]);
          if (origStorageSet) origStorageSet.call(window.sessionStorage, HIST_KEYS[k], serialized);
          else window.sessionStorage.setItem(HIST_KEYS[k], serialized);
        }
      } catch (e) {} finally {
        inInternal = false;
      }
    };
    window.__oddaFlushHist = flushHist;
    window.__oddaResetHist = function(which) {
      var st = window.__oddaHistState;
      var key = HIST_KEYS[which];
      if (!key) return;
      st[which] = [];
      st.dirty[which] = false;
      try {
        if (origStorageRemove) origStorageRemove.call(window.sessionStorage, key);
        else window.sessionStorage.removeItem(key);
      } catch (e) {}
    };
    try { window.addEventListener('pagehide', flushHist); } catch (e) {}
    try { window.addEventListener('beforeunload', flushHist); } catch (e) {}
  }

  var persistRecord = function(which, rec) {
    if (inInternal) return;
    inInternal = true;
    try {
      var pageUrl = null;
      try { pageUrl = window.top.location.href; } catch (e) {
        try { pageUrl = window.location.href; } catch (e2) {}
      }
      var st = window.__oddaHistState;
      if (st[which] === null) {
        try {
          var raw = origStorageGet ? origStorageGet.call(window.sessionStorage, HIST_KEYS[which]) : window.sessionStorage.getItem(HIST_KEYS[which]);
          var arr = raw ? origJSONParse(raw) : [];
          st[which] = Array.isArray(arr) ? arr : [];
        } catch (e) { st[which] = []; }
      }
      st[which].push({doc_id: window.__oddaDocID || null, page_url: pageUrl, data: rec});
      if (st[which].length > 200) st[which] = st[which].slice(st[which].length - 200);
      st.dirty[which] = true;
    } catch (e) {} finally {
      inInternal = false;
    }
  };

  var persistSettle = function(id, ret) {
    var st = window.__oddaHistState;
    if (!st || !st.wrap) return;
    for (var i = st.wrap.length - 1; i >= 0; i--) {
      if (st.wrap[i] && st.wrap[i].data && st.wrap[i].data._id === id) {
        st.wrap[i].data.ret = ret;
        st.dirty.wrap = true;
        break;
      }
    }
  };

  if (!window.__oddaSerialize) {
    window.__oddaSerialize = function(v, depth, seen, opts) {
      if (v === null) return null;
      if (v === undefined) return undefined;
      var t = typeof v;
      var compactFn = !!(opts && opts.compactFunctions);
      var maxD = (opts && opts.maxDepth) || 5;
      var maxK = (opts && opts.maxKeys) || 50;
      if (t === 'function') {
        if (compactFn) return {type: 'function', name: v.name || null};
        try {
          var src = String(v);
          if (src.length > 1000) src = src.substring(0, 1000) + '...';
          return {type: 'function', name: v.name || null, source: src};
        } catch (e) {
          return {type: 'function', name: v.name || null};
        }
      }
      if (t === 'string') {
        if (v.length > 10000) return {type: 'string', truncated: true, length: v.length, preview: v.substring(0, 10000)};
        return v;
      }
      if (t === 'number' || t === 'boolean') return v;
      if (t === 'bigint') return {type: 'bigint', value: String(v)};
      if (t === 'symbol') return {type: 'symbol', description: v.description || null};
      if (t !== 'object') return String(v);
      try {
        if (v === window || v === globalThis || (typeof Window !== 'undefined' && v instanceof Window) || (v.window === v && v.self === v) || Object.prototype.toString.call(v) === '[object Window]') {
          var org = null;
          try { org = v.location && v.location.origin; } catch (e) {}
          return {type: 'window', origin: org};
        }
      } catch (e) {}
      try {
        if (v instanceof Error) {
          var st = typeof v.stack === 'string' ? v.stack : '';
          if (st.length > 1000) st = st.substring(0, 1000) + '...';
          return {type: 'error', name: v.name || 'Error', message: v.message || '', stack: st};
        }
      } catch (e) {}
      try {
        if ((typeof Promise !== 'undefined' && v instanceof Promise) || Object.prototype.toString.call(v) === '[object Promise]') {
          return {type: 'promise'};
        }
      } catch (e) {}
      try {
        var isAB = typeof ArrayBuffer !== 'undefined' && v instanceof ArrayBuffer;
        var isView = typeof ArrayBuffer !== 'undefined' && ArrayBuffer.isView(v);
        if (isAB || isView) {
          var bytes = isAB ? new Uint8Array(v) : new Uint8Array(v.buffer, v.byteOffset, v.byteLength);
          var cap = Math.min(bytes.length, 64);
          var hex = '';
          for (var bi = 0; bi < cap; bi++) hex += (bytes[bi] < 16 ? '0' : '') + bytes[bi].toString(16);
          var utf8 = '';
          if (textDecoder) {
            try { utf8 = textDecoder.decode(bytes.subarray(0, Math.min(bytes.length, 128))); } catch (e) {}
          }
          var bufOut = {type: (v.constructor && v.constructor.name) || 'ArrayBuffer', byteLength: bytes.length, hex: hex, truncated: bytes.length > 64};
          if (utf8) bufOut.utf8 = utf8;
          return bufOut;
        }
      } catch (e) {}
      if (seen.has(v)) return {type: 'object', truncated: true, cycle: true};
      if (depth > maxD) return {type: 'object', truncated: true, depth: true};
      var ns = new Set(seen);
      ns.add(v);
      if (Array.isArray(v)) {
        if (v.length > 100) return {type: 'array', truncated: true, length: v.length};
        var arr = [];
        for (var i = 0; i < v.length; i++) arr.push(window.__oddaSerialize(v[i], depth + 1, ns, opts));
        return arr;
      }
      try {
        if (typeof Node !== 'undefined' && v instanceof Node) {
          var nr = {type: 'node', name: v.nodeName || null, tag: v.tagName || null};
          if (typeof Element !== 'undefined' && v instanceof Element) {
            if (v.id) nr.id = String(v.id);
            if (typeof v.className === 'string' && v.className.trim()) {
              var cls = v.className.trim();
              nr.className = cls.length > 120 ? cls.substring(0, 120) + '...' : cls;
            }
            var sel = (v.tagName || '').toLowerCase();
            if (nr.id) sel += '#' + nr.id;
            else if (nr.className) sel += '.' + nr.className.split(/\s+/).slice(0, 2).join('.');
            if (sel) nr.selector = sel;
          }
          return nr;
        }
      } catch (e) {}
      var keys;
      try { keys = Object.keys(v); } catch (e) { return {type: 'object', truncated: true, error: String(e)}; }
      if (keys.length > maxK) return {type: 'object', truncated: true, keys: keys.slice(0, maxK)};
      var obj = {};
      for (var ki = 0; ki < keys.length; ki++) {
        var k = keys[ki];
        try {
          var d = Object.getOwnPropertyDescriptor(v, k);
          if (d && !('value' in d)) { obj[k] = {type: 'accessor'}; continue; }
          var cv = d ? d.value : v[k];
          obj[k] = window.__oddaSerialize(cv, depth + 1, ns, opts);
        } catch (e) { obj[k] = {type: 'error', message: String(e)}; }
      }
      return obj;
    };
  }

  if (!window.__oddaStack) {
    window.__oddaStack = function(maxFrames) {
      var err = new Error();
      var stack = err.stack || '';
      var lines = stack.split('\n');
      var frames = [];
      for (var i = 0; i < lines.length; i++) {
        var line = lines[i].trim();
        if (line.indexOf('at ') !== 0) continue;
        line = line.substring(3);
        var m;
        m = line.match(/^(.+?)\s*\((.+?):(\d+):(\d+)\)$/);
        if (m) { frames.push({fn: m[1], url: m[2], line: parseInt(m[3], 10), col: parseInt(m[4], 10)}); continue; }
        m = line.match(/^(.+?):(\d+):(\d+)$/);
        if (m) { frames.push({fn: null, url: m[1], line: parseInt(m[2], 10), col: parseInt(m[3], 10)}); continue; }
        m = line.match(/^(.+?)\s*\(native\)$/);
        if (m) { frames.push({fn: m[1], url: null, line: null, col: null}); continue; }
        m = line.match(/^(.+?)\s*\((.+?)\)$/);
        if (m) { frames.push({fn: m[1], url: null, line: null, col: null}); continue; }
        frames.push({fn: null, url: null, line: null, col: null});
      }
      var filtered = frames.filter(function(f) {
        if (!f.url) return true;
        if (f.url.indexOf('chrome-extension://') === 0) return false;
        if (f.fn && f.fn.indexOf('__odda') !== -1) return false;
        return true;
      });
      if (maxFrames && filtered.length > maxFrames) return filtered.slice(0, maxFrames);
      return filtered;
    };
  }

  var seq = {wrap: 0, lp: 0};
  var nextID = function(which) {
    seq[which] += 1;
    return (window.__oddaDocID || 'd') + ':' + which + ':' + seq[which];
  };
  if (!window.__oddaNextWrapID) window.__oddaNextWrapID = function() { return nextID('wrap'); };

  var makePush = function(which, propName, pushName) {
    return function(rec) {
      if (rec && rec.ts === undefined) rec.ts = Date.now();
      try {
        var top = window.top;
        if (top !== window && top[pushName]) {
          top[pushName](rec);
          return;
        }
      } catch (e) {}
      if (rec && !rec._id) rec._id = nextID(which);
      if (!window[propName]) window[propName] = [];
      window[propName].push(rec);
      if (which === 'wrap' && rec && rec._id) window.__oddaWrapByID[rec._id] = rec;
      persistRecord(which, rec);
    };
  };

  if (!window.__oddaLogpoint) window.__oddaLogpoint = [];
  if (!window.__oddaLogpointPush) window.__oddaLogpointPush = makePush('lp', '__oddaLogpoint', '__oddaLogpointPush');

  if (!window.__oddaWrap) window.__oddaWrap = [];
  if (!window.__oddaWrapByID) window.__oddaWrapByID = {};
  if (!window.__oddaWrapStatus) window.__oddaWrapStatus = {};
  if (!window.__oddaSetWrapStatus) {
    window.__oddaSetWrapStatus = function(name, status, reason) {
      var entry = reason ? {status: status, reason: reason} : {status: status};
      window.__oddaWrapStatus[name] = entry;
      try {
        if (window.top !== window && window.top.__oddaWrapStatus) {
          window.top.__oddaWrapStatus[name] = entry;
        }
      } catch (e) {}
    };
  }
  if (!window.__oddaWrapPush) window.__oddaWrapPush = makePush('wrap', '__oddaWrap', '__oddaWrapPush');
  if (!window.__oddaWrapSettle) {
    window.__oddaWrapSettle = function(id, ret) {
      try {
        var top = window.top;
        if (top !== window && top.__oddaWrapSettle) {
          top.__oddaWrapSettle(id, ret);
          return;
        }
      } catch (e) {}
      if (window.__oddaWrapByID && window.__oddaWrapByID[id]) {
        window.__oddaWrapByID[id].ret = ret;
      }
      persistSettle(id, ret);
    };
  }

  if (!window.__oddaWrapWatch) {
    window.__oddaWrapWatch = function(obj, prop, cb) {
      var reg = window.__oddaWrapWatchers;
      if (!reg) { reg = new WeakMap(); window.__oddaWrapWatchers = reg; }
      var slot = reg.get(obj);
      if (!slot) { slot = {}; reg.set(obj, slot); }
      var st = slot[prop];
      if (st && st.pair) {
        var cur = null;
        try { cur = Object.getOwnPropertyDescriptor(obj, prop); } catch (e) { cur = null; }
        if (!cur || cur.get !== st.pair.get || cur.set !== st.pair.set) {
          delete slot[prop];
          st = null;
        }
      }
      if (st) { if (st.cbs.indexOf(cb) === -1) st.cbs.push(cb); return true; }
      var desc = null;
      try { desc = Object.getOwnPropertyDescriptor(obj, prop); } catch (e) { desc = null; }
      st = {cbs: [cb]};
      slot[prop] = st;
      var read, write, enumerable, configurable, preArmed = false;
      if (desc && (desc.get || desc.set)) {
        read = desc.get;
        write = desc.set;
        enumerable = desc.enumerable;
        configurable = desc.configurable;
      } else {
        if (desc && (desc.writable === false || desc.configurable === false)) { delete slot[prop]; return false; }
        if (!desc && !Object.isExtensible(obj)) { delete slot[prop]; return false; }
        enumerable = desc ? desc.enumerable : false;
        configurable = true;
        preArmed = !desc;
        var initial = desc ? desc.value : undefined;
        var store = new WeakMap();
        read = function() { return store.has(this) ? store.get(this) : initial; };
        write = function(v) { store.set(this, v); };
      }
      var d = {enumerable: enumerable, configurable: configurable};
      if (read) d.get = function() { return read.call(this); };
      if (write) d.set = function(v) {
        write.call(this, v);
        if (preArmed && this === obj) {
          preArmed = false;
          try { Object.defineProperty(obj, prop, {get: d.get, set: d.set, enumerable: true, configurable: true}); } catch (e) {}
        }
        var cbs = st.cbs.slice();
        for (var i = 0; i < cbs.length; i++) { try { cbs[i](); } catch (e) {} }
      };
      try { Object.defineProperty(obj, prop, d); } catch (e) { delete slot[prop]; return false; }
      st.pair = d;
      return true;
    };
  }

  if (!window.__oddaWrapRetry) {
    window.__oddaWrapRetry = function(go) {
      var delays = [0, 50, 200, 800, 2500, 6000];
      var i = 0;
      go();
      function tick() {
        go();
        i += 1;
        if (i < delays.length) setTimeout(tick, delays[i] - delays[i - 1]);
      }
      setTimeout(tick, delays[0]);
    };
  }

  if (!window.__oddaWrapMark) {
    window.__oddaWrapMark = function(obj, prop, name) {
      var reg = window.__oddaWrapInstalled;
      if (!reg) { reg = new WeakMap(); window.__oddaWrapInstalled = reg; }
      var slot = reg.get(obj);
      if (!slot) { slot = {}; reg.set(obj, slot); }
      var set = slot[prop];
      if (!set) { set = {}; slot[prop] = set; }
      if (set[name]) return false;
      set[name] = true;
      return true;
    };
  }

  if (!window.__oddaWrapArm) {
    window.__oddaWrapArm = function(ownerExpr, install, wrapName) {
      var IDENT = /^[A-Za-z_$][A-Za-z0-9_$]*$/;
      var segs = ownerExpr.split('.');
      function tryArm() {
        var whole, threw = false;
        try { whole = (0, eval)(ownerExpr); } catch (e) { threw = true; }
        if (!threw) {
          if (whole !== null && whole !== undefined) {
            var wt = typeof whole;
            if (wt === 'object' || wt === 'function') { try { install(whole); } catch (e) {} return; }
            if (wt !== 'undefined') {
              if (wrapName) window.__oddaSetWrapStatus(wrapName, 'unwrappable', 'owner resolved to primitive (' + wt + ')');
              return;
            }
          }
        }
        for (var s = 0; s < segs.length; s++) {
          if (!IDENT.test(segs[s])) {
            if (wrapName && !window.__oddaWrapStatus[wrapName]) {
              window.__oddaSetWrapStatus(wrapName, 'armed', 'waiting for owner expression');
            }
            return;
          }
        }
        var prefixVals = [];
        for (var i = 0; i < segs.length; i++) {
          var v;
          try { v = (0, eval)(segs.slice(0, i + 1).join('.')); } catch (e) { break; }
          if (v === null || v === undefined) break;
          var t = typeof v;
          if (t !== 'object' && t !== 'function') break;
          prefixVals.push(v);
        }
        var depth = prefixVals.length;
        var watched = false;
        for (var j = 0; j <= depth; j++) {
          var parent = j === 0 ? globalThis : prefixVals[j - 1];
          if (window.__oddaWrapWatch(parent, segs[j], tryArm)) watched = true;
        }
        if (wrapName && !window.__oddaWrapStatus[wrapName]) {
          window.__oddaSetWrapStatus(wrapName, watched ? 'armed' : 'unwrappable', watched ? 'waiting for ' + segs[depth] : 'owner chain is non-configurable');
        }
      }
      tryArm();
    };
  }
})();
