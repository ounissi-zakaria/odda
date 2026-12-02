(function(){
  var __oddaMeta = {"logpoint": "lp-2", "url": "http://h/\u00fcn\u00ef.js", "line": 0, "col": 3};
  try {
    var v = (a + "x");
    __oddaMeta.value = window.__oddaSerialize
      ? window.__oddaSerialize(v, 0, new Set())
      : v;
    __oddaMeta.error = null;
  } catch (e) {
    __oddaMeta.value = null;
    __oddaMeta.error = String(e);
  }
  try { window.__oddaLogpointPush(__oddaMeta); } catch (pushErr) {}
  return false;
})()