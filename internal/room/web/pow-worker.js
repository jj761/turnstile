importScripts("/__turnstile/assets/sha256.js");

self.onmessage = function (ev) {
  var data = ev.data || {};
  if (!data.bits || data.bits <= 0) {
    self.postMessage({ solution: 0 });
    return;
  }
  self.postMessage({ solution: 0 });
};
