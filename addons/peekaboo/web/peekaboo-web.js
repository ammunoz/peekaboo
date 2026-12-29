/*
 * Peekaboo web clean-exit helper (no inline scripts).
 *
 * Include with <script src="peekaboo-web.js"></script>. On Web exports call
 *   window.PeekabooWeb.configure({
 *     endpoint: "https://game.example", game_id: "my-game",
 *     enabled: true, // false when diagnostics are off for this player
 *     install_id: "<32 hex>", app_run_id: "<32 hex>",
 *     context: { game_version: "1.0.0", platform: "web",
 *                room_id: null, match_id: null, round: null }
 *   });
 * from JavaScriptBridge, or set window.PeekabooWebConfig before loading.
 *
 * On visibilitychange (hidden) it writes a localStorage heartbeat and sends a
 * clean-exit run_end(background) with navigator.sendBeacon. On pagehide it
 * sends run_end(pagehide). A localStorage heartbeat older than five minutes
 * on next load can be treated as an unclean exit by the game.
 */
(function () {
  "use strict";
  var STORAGE_PREFIX = "peekaboo:heartbeat:";
  var cfg = window.PeekabooWebConfig || {};
  var lastSentState = "";

  function randomHex32() {
    var bytes = new Uint8Array(16);
    if (window.crypto && window.crypto.getRandomValues) {
      window.crypto.getRandomValues(bytes);
    } else {
      for (var i = 0; i < 16; i++) bytes[i] = Math.floor(Math.random() * 256);
    }
    var out = "";
    for (var j = 0; j < bytes.length; j++) {
      out += (bytes[j] < 16 ? "0" : "") + bytes[j].toString(16);
    }
    return out;
  }

  function heartbeatKey() {
    return STORAGE_PREFIX + (cfg.game_id || "default");
  }

  function writeHeartbeat() {
    try {
      window.localStorage.setItem(
        heartbeatKey(),
        JSON.stringify({ app_run_id: cfg.app_run_id || "", at: Date.now() })
      );
    } catch (e) {
      /* storage may be unavailable (private mode); ignore */
    }
  }

  function sendRunEnd(reason) {
    // Set via configure({enabled: false}) when the player has opted out of
    // diagnostics; the game owns the consent policy.
    if (cfg.enabled === false) return;
    if (!cfg.endpoint || !cfg.game_id) return;
    if (lastSentState === reason) return;
    var ctx = cfg.context || {};
    var context = {
      game_version: ctx.game_version || "",
      platform: ctx.platform || "web",
      app_run_id: cfg.app_run_id || randomHex32(),
      install_id: cfg.install_id || "",
      room_id: ctx.room_id === undefined ? null : ctx.room_id,
      match_id: ctx.match_id === undefined ? null : ctx.match_id,
      round: ctx.round === undefined ? null : ctx.round
    };
    if (!context.install_id) return;
    var body = JSON.stringify({
      schema: 1,
      game_id: cfg.game_id,
      sent_at: Date.now(),
      records: [{
        record_id: randomHex32(),
        type: "run_end",
        time: Date.now(),
        game_id: cfg.game_id,
        server_id: cfg.server_id || "client",
        context: context,
        data: { reason: reason }
      }]
    });
    var url = String(cfg.endpoint).replace(/\/+$/, "") + "/telemetry";
    if (navigator.sendBeacon) {
      try {
        var blob = new Blob([body], { type: "application/json" });
        if (navigator.sendBeacon(url, blob)) {
          lastSentState = reason;
          return;
        }
      } catch (e) {
        /* fall through to fetch keepalive */
      }
    }
    if (window.fetch) {
      try {
        window.fetch(url, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: body,
          keepalive: true,
          credentials: "omit"
        });
        lastSentState = reason;
      } catch (e) {
        /* ignore */
      }
    }
  }

  function onVisibilityChange() {
    if (document.visibilityState === "hidden") {
      writeHeartbeat();
      sendRunEnd("background");
    }
  }

  function onPageHide() {
    writeHeartbeat();
    sendRunEnd("pagehide");
  }

  function onPageShow() {
    lastSentState = "";
    writeHeartbeat();
  }

  function configure(next) {
    if (!next) return;
    cfg = next;
    lastSentState = "";
  }

  window.PeekabooWeb = {
    configure: configure,
    sendRunEnd: sendRunEnd,
    writeHeartbeat: writeHeartbeat,
    lastHeartbeat: function () {
      try {
        var raw = window.localStorage.getItem(heartbeatKey());
        return raw ? JSON.parse(raw) : null;
      } catch (e) {
        return null;
      }
    }
  };

  document.addEventListener("visibilitychange", onVisibilityChange);
  window.addEventListener("pagehide", onPageHide);
  window.addEventListener("pageshow", onPageShow);
  if (typeof document !== "undefined" && document.visibilityState) {
    writeHeartbeat();
  }
})();
