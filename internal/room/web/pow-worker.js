importScripts("/__turnstile/assets/sha256.js");

function hasZeroBits(digest, bits) {
  var full = (bits / 8) | 0;
  var rem = bits % 8;
  for (var i = 0; i < full; i++) {
    if (digest[i] !== 0) return false;
  }
  if (rem > 0) {
    var mask = (0xff << (8 - rem)) & 0xff;
    if ((digest[full] & mask) !== 0) return false;
  }
  return true;
}

self.onmessage = function (ev) {
  var data = ev.data || {};
  var r = String(data.r || "");
  var bits = Number(data.bits || 0);
  if (bits <= 0) {
    self.postMessage({ solution: 0 });
    return;
  }
  for (var sol = 0; ; sol++) {
    var sum = self.turnstileSHA256(r + ":" + sol);
    if (hasZeroBits(sum, bits)) {
      self.postMessage({ solution: sol });
      return;
    }
  }
};
