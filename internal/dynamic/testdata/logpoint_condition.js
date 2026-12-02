(function(){
  var __oddaMeta = {"logpoint": "lp-1", "url": "http://h/x.js", "line": 2, "col": 0};
  try {
    var v = (greeting);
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