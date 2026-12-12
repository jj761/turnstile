(function () {
  "use strict";

  var elState = document.getElementById("ts-state");
  var elTicket = document.getElementById("ts-ticket");
  var elAhead = document.getElementById("ts-ahead");
  var elEta = document.getElementById("ts-eta");
  var elBar = document.getElementById("ts-bar");
  var elHint = document.getElementById("ts-hint");
  var initialAhead = null;
  var backoffMs = 2000;
  var timerId = null;

  function fmtETA(sec) {
    if (sec === undefined || sec === null || sec < 0) return "—";
    if (sec < 60) return sec + "s";
    var m = Math.floor(sec / 60);
    var s = sec % 60;
    return m + "m " + s + "s";
  }

  function renderStatus(data) {
    if (!data) return;
    if (data.seq && data.seq > 0) {
      elTicket.textContent = "#" + data.seq;
    } else if (data.status === "prequeue") {
      elTicket.textContent = "Pre-queue";
    }
    if (typeof data.ahead === "number") {
      elAhead.textContent = String(data.ahead);
      if (initialAhead === null || data.ahead > initialAhead) {
        initialAhead = Math.max(1, data.ahead);
      }
      var pct = Math.max(8, Math.min(95, Math.round(100 * (1 - data.ahead / initialAhead))));
      elBar.style.width = pct + "%";
    } else {
      elAhead.textContent = "—";
    }
    if (typeof data.eta_seconds === "number") {
      elEta.textContent = fmtETA(data.eta_seconds);
    } else if (typeof data.opens_in_seconds === "number") {
      elEta.textContent = "Opens in " + fmtETA(data.opens_in_seconds);
    } else {
      elEta.textContent = "—";
    }
  }

  async function solveChallenge(ch) {
    if (!ch.bits || ch.bits <= 0) {
      return 0;
    }
    if (typeof Worker !== "undefined") {
      return new Promise(function (resolve, reject) {
        var w = new Worker("/__turnstile/assets/pow-worker.js");
        w.onmessage = function (ev) {
          w.terminate();
          if (ev.data && typeof ev.data.solution === "number") {
            resolve(ev.data.solution);
          } else {
            reject(new Error("pow worker failed"));
          }
        };
        w.onerror = function (err) {
          w.terminate();
          reject(err);
        };
        w.postMessage({ r: ch.r, bits: ch.bits });
      });
    }
    return 0;
  }

  async function joinQueue() {
    elState.textContent = "Securing spot in line...";
    var chRes = await fetch("/__turnstile/challenge", { cache: "no-store", credentials: "same-origin" });
    if (!chRes.ok) throw new Error("challenge failed: " + chRes.status);
    var ch = await chRes.json();

    var sol = 0;
    if (ch.bits > 0) {
      elState.textContent = "Verifying browser (" + ch.bits + "-bit check)...";
      sol = await solveChallenge(ch);
    }

    var jRes = await fetch("/__turnstile/join", {
      method: "POST",
      cache: "no-store",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ nonce: ch.nonce, r: ch.r, solution: sol })
    });
    var data = await jRes.json();
    if (!jRes.ok && jRes.status !== 503) {
      if (jRes.status === 429) {
        elState.textContent = "Rate limited; retrying soon...";
        schedulePoll(data.retry_after_ms || 3000);
        return;
      }
      throw new Error(data.error || "join failed");
    }
    handlePollResponse(data);
  }

  function schedulePoll(ms) {
    if (timerId) clearTimeout(timerId);
    timerId = setTimeout(pollStatus, Math.max(500, Math.min(30000, ms)));
  }

  function handlePollResponse(data) {
    if (!data || !data.status) {
      schedulePoll(backoffMs);
      return;
    }
    switch (data.status) {
      case "admitted":
        elState.textContent = "Admitted! Redirecting...";
        elBar.style.width = "100%";
        window.location.replace(data.redirect || "/");
        return;
      case "prequeue":
        elState.textContent = "Waiting for doors to open";
        renderStatus(data);
        backoffMs = 2000;
        schedulePoll(data.poll_after_ms || 2500);
        return;
      case "waiting":
        elState.textContent = "In line";
        renderStatus(data);
        backoffMs = 2000;
        schedulePoll(data.poll_after_ms || 2500);
        return;
      case "no_ticket":
      case "ticket_used":
        elState.textContent = "Requesting new ticket...";
        joinQueue().catch(onError);
        return;
      case "unavailable":
        elState.textContent = "Queue temporarily busy; retrying...";
        backoffMs = Math.min(30000, Math.round(backoffMs * 1.5));
        schedulePoll(data.retry_after_ms || backoffMs);
        return;
      default:
        schedulePoll(3000);
    }
  }

  async function pollStatus() {
    try {
      var res = await fetch("/__turnstile/status", { cache: "no-store", credentials: "same-origin" });
      var data = await res.json();
      handlePollResponse(data);
    } catch (err) {
      onError(err);
    }
  }

  function onError(err) {
    elState.textContent = "Connection issue; retrying...";
    elHint.textContent = err && err.message ? err.message : "Retrying automatically.";
    backoffMs = Math.min(30000, Math.round(backoffMs * 1.5));
    schedulePoll(backoffMs);
  }

  pollStatus();
})();
