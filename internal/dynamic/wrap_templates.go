package dynamic

const callWrapperTemplate = `(() => {
// odda-wrap $METADATA$
  var __oddaWrapName = $NAME_JSON$;
  var __oddaOwnerExpr = $OWNER_JSON$;
  var __oddaProp = $PROP_JSON$;
  var __oddaThisOpts = {compactFunctions: true, maxDepth: 2, maxKeys: 20};
  var install = function(owner) {
    if (!owner) return;
    var original;
    try { original = owner[__oddaProp]; } catch (e) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', String(e));
      return;
    }
    if (original && original.__oddaWrapName === __oddaWrapName) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
      return;
    }
    if (original && original.__oddaWrapName) {
      window.__oddaWrapMark(owner, __oddaProp, __oddaWrapName);
      window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
      return;
    }
    window.__oddaWrapMark(owner, __oddaProp, __oddaWrapName);
    var wrapFn = function(f) {
      var wrapped = function() {
        var args = Array.prototype.slice.call(arguments);
        var isCtor = !!new.target;
        var ret;
        try {
          if (isCtor) {
            ret = Reflect.construct(f, args, new.target === wrapped ? f : new.target);
          } else {
            ret = f.apply(this, args);
          }
        } catch (e) {
          try {
            var errRec = {
              wrap: __oddaWrapName,
              type: 'call',
              ts: Date.now(),
              this: isCtor ? null : window.__oddaSerialize(this, 0, new Set(), __oddaThisOpts),
              args: args.map(function(a) { return window.__oddaSerialize(a, 0, new Set()); }),
              ret: null,
              error: String(e),
              stack: window.__oddaStack()
            };
            if (isCtor) errRec.constructed = true;
            window.__oddaWrapPush(errRec);
          } catch (recErr) {}
          throw e;
        }
        try {
          var isPromise = ret && (typeof ret === 'object' || typeof ret === 'function') && typeof ret.then === 'function';
          var recId = isPromise ? window.__oddaNextWrapID() : null;
          var rec = {
            wrap: __oddaWrapName,
            type: 'call',
            ts: Date.now(),
            this: isCtor ? null : window.__oddaSerialize(this, 0, new Set(), __oddaThisOpts),
            args: args.map(function(a) { return window.__oddaSerialize(a, 0, new Set()); }),
            ret: isPromise ? {type: 'promise', state: 'pending'} : window.__oddaSerialize(ret, 0, new Set()),
            stack: window.__oddaStack()
          };
          if (isCtor) rec.constructed = true;
          if (recId) rec._id = recId;
          window.__oddaWrapPush(rec);
          if (isPromise) {
            try {
              ret.then(
                function(val) {
                  try {
                    window.__oddaWrapSettle(recId, {type: 'promise', state: 'fulfilled', value: window.__oddaSerialize(val, 0, new Set())});
                  } catch (se) {}
                },
                function(err) {
                  try {
                    window.__oddaWrapSettle(recId, {type: 'promise', state: 'rejected', error: String(err)});
                  } catch (se) {}
                }
              );
            } catch (pe) {}
          }
        } catch (recErr) {}
        return ret;
      };
      try { if (f.prototype) wrapped.prototype = f.prototype; } catch (e) {}
      try { Object.setPrototypeOf(wrapped, f); } catch (e) {}
      try { Object.defineProperty(wrapped, 'name', {value: f.name, configurable: true}); } catch (e) {}
      try { wrapped.toString = function() { return f.toString(); }; } catch (e) {}
      try { wrapped.__oddaWrapName = __oddaWrapName; } catch (e) {}
      return wrapped;
    };
    if (typeof original === 'function') {
      try {
        owner[__oddaProp] = wrapFn(original);
        if (owner[__oddaProp] && owner[__oddaProp].__oddaWrapName === __oddaWrapName) {
          window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
          return;
        }
      } catch (e) {}
      try {
        var curDesc = Object.getOwnPropertyDescriptor(owner, __oddaProp);
        if (curDesc && curDesc.configurable) {
          Object.defineProperty(owner, __oddaProp, {value: wrapFn(original), writable: true, enumerable: curDesc.enumerable, configurable: true});
          window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
          return;
        }
      } catch (e) {}
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'property is non-writable or non-configurable');
      return;
    }
    var desc = null;
    try { desc = Object.getOwnPropertyDescriptor(owner, __oddaProp); } catch (e) { desc = null; }
    if (desc && (desc.get || desc.set)) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'property is an accessor holding a non-function');
      return;
    }
    if (desc && (desc.writable === false || desc.configurable === false)) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'property is non-writable or non-configurable');
      return;
    }
    if (!desc && !Object.isExtensible(owner)) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'owner object is not extensible');
      return;
    }
    var backing = new WeakMap();
    var initial = desc ? desc.value : undefined;
    var preArmed = !desc;
    var d = {enumerable: desc ? desc.enumerable : false, configurable: true};
    d.get = function() { return backing.has(this) ? backing.get(this) : initial; };
    d.set = function(v) {
      if (typeof v === 'function' && v.__oddaWrapName !== __oddaWrapName) {
        v = wrapFn(v);
        window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
      }
      backing.set(this, v);
      if (preArmed && this === owner) {
        preArmed = false;
        try { Object.defineProperty(owner, __oddaProp, {get: d.get, set: d.set, enumerable: true, configurable: true}); } catch (e) {}
      }
    };
    try {
      Object.defineProperty(owner, __oddaProp, d);
      window.__oddaSetWrapStatus(__oddaWrapName, 'armed', 'waiting for function assignment');
    } catch (e) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', String(e));
    }
  };
  window.__oddaWrapRetry(function() {
    if (!__oddaOwnerExpr) install(globalThis);
    else window.__oddaWrapArm(__oddaOwnerExpr, install, __oddaWrapName);
  });
})();
`

const accessWrapperTemplate = `(() => {
// odda-wrap $METADATA$
  var __oddaWrapName = $NAME_JSON$;
  var __oddaOwnerExpr = $OWNER_JSON$;
  var __oddaProp = $PROP_JSON$;
  var __oddaThisOpts = {compactFunctions: true, maxDepth: 2, maxKeys: 20};
  var install = function(owner) {
    if (!owner) return;
    var descOwner = owner;
    var desc = null;
    while (descOwner) {
      try { desc = Object.getOwnPropertyDescriptor(descOwner, __oddaProp); } catch (e) { desc = null; }
      if (desc) break;
      try { descOwner = Object.getPrototypeOf(descOwner); } catch (e) { descOwner = null; }
    }
    if (desc && ((desc.get && desc.get.__oddaWrapName === __oddaWrapName) ||
                 (desc.set && desc.set.__oddaWrapName === __oddaWrapName))) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
      return;
    }
    var installTarget, enumerable, configurable;
    var innerGet, innerSet;
    var preArmed = false;
    if (desc && (desc.get || desc.set)) {
      if (desc.configurable === false) {
        window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'accessor property is non-configurable');
        return;
      }
      installTarget = descOwner;
      enumerable = desc.enumerable;
      configurable = desc.configurable;
      innerGet = desc.get;
      innerSet = desc.set;
    } else {
      if (desc && desc.writable === false) {
        window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'property is non-writable');
        return;
      }
      if (desc && descOwner === owner && desc.configurable === false) {
        window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'property is non-configurable');
        return;
      }
      try {
        if (!Object.isExtensible(owner)) {
          window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', 'owner object is frozen or non-extensible');
          return;
        }
      } catch (e) {
        window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', String(e));
        return;
      }
      installTarget = owner;
      enumerable = desc ? desc.enumerable : false;
      configurable = true;
      preArmed = !desc;
      var initial;
      if (desc) {
        try {
          initial = descOwner === owner ? desc.value : owner[__oddaProp];
        } catch (e) {
          window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', String(e));
          return;
        }
      }
      var store = new WeakMap();
      innerGet = function() { return store.has(this) ? store.get(this) : initial; };
      innerSet = function(v) { store.set(this, v); };
    }
    var newDesc = {
      enumerable: enumerable,
      configurable: configurable
    };
    if (innerGet) {
      newDesc.get = function() {
        var val = innerGet.call(this);
        try {
          window.__oddaWrapPush({
            wrap: __oddaWrapName,
            type: 'access',
            op: 'get',
            ts: Date.now(),
            this: window.__oddaSerialize(this, 0, new Set(), __oddaThisOpts),
            args: [],
            ret: window.__oddaSerialize(val, 0, new Set()),
            stack: window.__oddaStack()
          });
        } catch (e) {}
        return val;
      };
      try { newDesc.get.__oddaWrapName = __oddaWrapName; } catch (e) {}
    }
    if (innerSet) {
      newDesc.set = function(v) {
        try {
          window.__oddaWrapPush({
            wrap: __oddaWrapName,
            type: 'access',
            op: 'set',
            ts: Date.now(),
            this: window.__oddaSerialize(this, 0, new Set(), __oddaThisOpts),
            args: [window.__oddaSerialize(v, 0, new Set())],
            ret: null,
            stack: window.__oddaStack()
          });
        } catch (e) {}
        var ret = innerSet.call(this, v);
        if (preArmed && this === owner) {
          preArmed = false;
          try {
            Object.defineProperty(owner, __oddaProp, {
              get: newDesc.get,
              set: newDesc.set,
              enumerable: true,
              configurable: true
            });
          } catch (e) {}
        }
        return ret;
      };
      try { newDesc.set.__oddaWrapName = __oddaWrapName; } catch (e) {}
    }
    if (!window.__oddaWrapMark(installTarget, __oddaProp, __oddaWrapName) &&
        desc && (desc.get || desc.set)) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
      return;
    }
    try {
      Object.defineProperty(installTarget, __oddaProp, newDesc);
      window.__oddaSetWrapStatus(__oddaWrapName, 'wrapped');
    } catch (e) {
      window.__oddaSetWrapStatus(__oddaWrapName, 'unwrappable', String(e));
    }
  };
  window.__oddaWrapRetry(function() {
    if (!__oddaOwnerExpr) install(globalThis);
    else window.__oddaWrapArm(__oddaOwnerExpr, install, __oddaWrapName);
  });
})();
`
