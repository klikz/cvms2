/* CVMS live player: WebRTC first, fragmented-MP4-over-WebSocket (MSE) as
 * fallback when WebRTC cannot connect (e.g. UDP blocked). */
(function () {
  "use strict";
  const t = CVMS.t;
  const el = CVMS.el;

  const PREF_KEY = "cvms.transport";
  function preferMSE() { try { return sessionStorage.getItem(PREF_KEY) === "mse"; } catch (e) { return false; } }
  function setPreferMSE(v) { try { if (v) sessionStorage.setItem(PREF_KEY, "mse"); else sessionStorage.removeItem(PREF_KEY); } catch (e) { /* ignore */ } }
  const MS = window.MediaSource || window.ManagedMediaSource;
  // remembers (per tab session) that this browser cannot decode H.265
  const H265_KEY = "cvms.noh265";
  function noH265() { try { return sessionStorage.getItem(H265_KEY) === "1"; } catch (e) { return false; } }
  function setNoH265(v) { try { if (v) sessionStorage.setItem(H265_KEY, "1"); else sessionStorage.removeItem(H265_KEY); } catch (e) { /* ignore */ } }

  // Browsers allow only 6 parallel HTTP/1.1 requests per host. Snapshots can
  // take seconds (the client grabs a frame from the camera), so a grid of
  // tiles loading them all at once would queue the WebRTC offers behind them
  // and leave tiles on "Connecting...". Load at most SNAP_MAX at a time.
  const SNAP_MAX = 2;
  const snapQueue = [];
  let snapActive = 0;
  function snapPump() {
    while (snapActive < SNAP_MAX && snapQueue.length) {
      const job = snapQueue.shift();
      snapActive++;
      let finished = false;
      const done = () => { if (finished) return; finished = true; clearTimeout(guard); snapActive--; snapPump(); };
      const guard = setTimeout(done, 10000);
      job(done);
    }
  }
  function queueSnapshot(job) { snapQueue.push(job); snapPump(); }

  const OFFER_TIMEOUT = 12000; // POST /webrtc
  const LOADING_TIMEOUT = 40000; // longest "Connecting..." before a fresh attempt

  class Player {
    /* box: element (tile or viewer body). opts: {cameraId, profile, onState(state, info)} */
    constructor(box, opts) {
      this.box = box;
      this.opts = opts;
      this.video = el("video", { muted: true, autoplay: true, playsinline: true });
      this.video.muted = true;
      this.state = el("div", { class: "tile-state" });
      this.snap = null;
      this.stopped = true;
      this.retryTimer = null;
      this.loadTimer = null;
      this.gen = 0;
    }

    start() {
      if (!this.stopped) return;
      this.stopped = false;
      if (!this.video.isConnected) this.box.prepend(this.video);
      if (!this.state.isConnected) this.box.appendChild(this.state);
      this.video.style.visibility = "hidden";
      // connect first: the snapshot is only a placeholder and must not delay it
      this.connect(preferMSE() ? "mse" : "webrtc");
      this.loadSnapshot();
    }

    stop() {
      this.stopped = true;
      this.gen++;
      clearTimeout(this.retryTimer);
      this.clearLoadTimer();
      this.teardown();
      // do not leave a "Connecting..." spinner on a player that is not running
      this.kind = "stopped";
      CVMS.clear(this.state);
      this.state.style.display = "none";
      this.video.removeAttribute("src");
      this.video.srcObject = null;
      try { this.video.load(); } catch (e) { /* ignore */ }
    }

    destroy() {
      this.stop();
      this.video.remove();
      this.state.remove();
      if (this.snap) this.snap.remove();
    }

    clearLoadTimer() { clearTimeout(this.loadTimer); this.loadTimer = null; }

    setState(kind, text) {
      this.kind = kind;
      if (kind === "playing") this.clearLoadTimer();
      else if (kind === "loading" && !this.loadTimer && !this.stopped) {
        // safety net: whatever got stuck (a request that never returns, a
        // stream that never starts), start over instead of spinning forever
        this.loadTimer = setTimeout(() => {
          this.loadTimer = null;
          if (this.stopped || this.kind === "playing") return;
          this.retry(1000);
        }, LOADING_TIMEOUT);
      }
      CVMS.clear(this.state);
      if (kind === "loading") this.state.append(el("div", null, el("div", { class: "spinner" }), el("div", null, text || t("player.connecting"))));
      else if (kind === "error") this.state.append(el("div", null, text));
      else if (kind === "paused") this.state.append(el("div", null, text));
      this.state.style.display = kind === "playing" ? "none" : "grid";
      if (this.opts.onState) this.opts.onState(kind, this.info || {});
    }

    loadSnapshot() {
      if (!this.snap) {
        this.snap = el("img", { alt: "" });
        this.snap.style.visibility = "hidden";
        this.box.prepend(this.snap);
      }
      const snap = this.snap;
      queueSnapshot((done) => {
        // already playing or stopped: the placeholder is not needed
        if (this.stopped || this.kind === "playing" || snap !== this.snap) { done(); return; }
        snap.onerror = () => { snap.style.visibility = "hidden"; done(); };
        snap.onload = () => { snap.style.visibility = "visible"; done(); };
        snap.src = "/api/cameras/" + this.opts.cameraId + "/snapshot?profile=sub&preview=1&_=" + Date.now();
      });
    }

    teardown() {
      if (this.pc) { try { this.pc.close(); } catch (e) { /* ignore */ } this.pc = null; }
      if (this.ws) { try { this.ws.close(); } catch (e) { /* ignore */ } this.ws = null; }
      if (this.liveTimer) { clearInterval(this.liveTimer); this.liveTimer = null; }
      if (this.mseURL) { URL.revokeObjectURL(this.mseURL); this.mseURL = null; }
      clearTimeout(this.frameTimer);
      this.ms = null; this.sb = null; this.queue = [];
    }

    retry(delay, transport) {
      if (this.stopped) return;
      this.teardown();
      clearTimeout(this.retryTimer);
      this.retryTimer = setTimeout(() => { if (!this.stopped) this.connect(transport || (preferMSE() ? "mse" : "webrtc")); }, delay);
    }

    onPlaying() {
      clearTimeout(this.frameTimer);
      this.video.style.visibility = "visible";
      this.setState("playing");
    }

    watchFrames(gen) {
      clearTimeout(this.frameTimer);
      const h265 = this.info && this.info.delivered === "h265";
      this.frameTimer = setTimeout(() => {
        if (gen !== this.gen || this.stopped) return;
        if (h265) {
          // the browser offered H.265 but cannot decode it: fall back to H.264
          setNoH265(true);
          this.retry(100);
          return;
        }
        this.setState("error", t("player.no_video"));
        this.retry(4000);
      }, h265 ? 12000 : 25000);
    }

    async connect(transport) {
      const gen = ++this.gen;
      this.clearLoadTimer(); // the watchdog times each attempt
      this.setState("loading");
      this.video.onplaying = () => { if (gen === this.gen) this.onPlaying(); };
      if (transport === "mse") return this.connectMSE(gen);
      return this.connectWebRTC(gen);
    }

    async connectWebRTC(gen) {
      if (!window.RTCPeerConnection) { setPreferMSE(true); return this.connectMSE(gen); }
      const pc = new RTCPeerConnection({ iceServers: [] });
      this.pc = pc;
      pc.addTransceiver("video", { direction: "recvonly" });
      let connected = false;
      pc.ontrack = (ev) => {
        if (gen !== this.gen) return;
        this.video.srcObject = ev.streams[0] || new MediaStream([ev.track]);
        this.video.play().catch(() => {});
      };
      let graceTimer = null;
      pc.onconnectionstatechange = () => {
        if (gen !== this.gen) return;
        const s = pc.connectionState;
        clearTimeout(graceTimer);
        if (s === "connected") { connected = true; setPreferMSE(false); this.watchFrames(gen); }
        if (s === "disconnected" && connected) {
          // usually transient: ICE often recovers within a few seconds
          graceTimer = setTimeout(() => {
            if (gen !== this.gen || pc.connectionState === "connected") return;
            this.setState("loading", t("player.reconnecting"));
            this.retry(500);
          }, 5000);
          return;
        }
        if (s === "failed" || s === "disconnected" || s === "closed") {
          if (!connected) { setPreferMSE(true); this.retry(200, "mse"); }
          else { this.setState("loading", t("player.reconnecting")); this.retry(2000); }
        }
      };
      const abort = new AbortController();
      const abortTimer = setTimeout(() => abort.abort(), OFFER_TIMEOUT);
      try {
        const offer = await pc.createOffer();
        await pc.setLocalDescription(offer);
        const res = await CVMS.api("/api/cameras/" + this.opts.cameraId + "/webrtc?profile=" + this.opts.profile + (noH265() ? "&codec=h264" : ""), { method: "POST", body: { sdp: offer.sdp }, signal: abort.signal });
        clearTimeout(abortTimer);
        if (gen !== this.gen) return;
        this.info = { codec: res.codec, transcoded: res.transcoded, delivered: res.delivered };
        await pc.setRemoteDescription({ type: "answer", sdp: res.sdp });
      } catch (e) {
        clearTimeout(abortTimer);
        if (gen !== this.gen) return;
        if (e.status === 401 || e.status === 403 || e.status === 404) { this.clearLoadTimer(); this.setState("error", e.message); return; }
        if (e.aborted) { this.retry(2000); return; } // offer timed out: try again
        this.setState("error", e.message);
        this.retry(5000);
        return;
      }
      setTimeout(() => {
        if (gen !== this.gen || connected) return;
        setPreferMSE(true);
        this.retry(100, "mse");
      }, 7000);
    }

    connectMSE(gen) {
      if (!MS) { this.clearLoadTimer(); this.setState("error", t("player.unsupported")); return; }
      const proto = location.protocol === "https:" ? "wss:" : "ws:";
      const wantH265 = !noH265() && MS.isTypeSupported('video/mp4; codecs="hvc1.1.6.L93.B0"');
      const ws = new WebSocket(proto + "//" + location.host + "/api/cameras/" + this.opts.cameraId + "/mse?profile=" + this.opts.profile + "&codec=" + (wantH265 ? "h265" : "h264"));
      ws.binaryType = "arraybuffer";
      this.ws = ws;
      this.queue = [];
      this.info = { transport: "mse" };
      this.watchFrames(gen);
      ws.onmessage = (ev) => {
        if (gen !== this.gen) return;
        if (typeof ev.data === "string") {
          const meta = JSON.parse(ev.data);
          const mime = 'video/mp4; codecs="' + meta.codec + '"';
          const isH265 = meta.codec.startsWith("hvc1") || meta.codec.startsWith("hev1");
          this.info = { transport: "mse", delivered: isH265 ? "h265" : "h264", codec: isH265 ? "h265" : this.opts.codec, transcoded: !isH265 && this.opts.codec === "h265" };
          if (!MS.isTypeSupported(mime)) {
            if (isH265) { setNoH265(true); ws.onclose = null; ws.close(); this.retry(100, "mse"); return; }
            this.clearLoadTimer(); this.setState("error", t("player.unsupported")); ws.onclose = null; ws.close(); return;
          }
          this.watchFrames(gen);
          const ms = new MS();
          this.ms = ms;
          this.mseURL = URL.createObjectURL(ms);
          this.video.disableRemotePlayback = true;
          this.video.src = this.mseURL;
          ms.addEventListener("sourceopen", () => {
            if (gen !== this.gen) return;
            try {
              this.sb = ms.addSourceBuffer(mime);
              this.sb.mode = "segments";
              this.sb.addEventListener("updateend", () => this.pump());
              this.pump();
            } catch (e) { this.setState("error", e.message); }
          });
          this.video.play().catch(() => {});
          this.liveTimer = setInterval(() => this.keepLive(), 1000);
          return;
        }
        this.queue.push(ev.data);
        if (this.queue.length > 300) this.queue.splice(0, this.queue.length - 300);
        this.pump();
      };
      ws.onclose = () => {
        if (gen !== this.gen || this.stopped) return;
        this.setState("loading", t("player.reconnecting"));
        this.retry(3000, "mse");
      };
    }

    pump() {
      const sb = this.sb;
      if (!sb || sb.updating || !this.queue.length) return;
      try { sb.appendBuffer(this.queue.shift()); }
      catch (e) {
        if (e.name === "QuotaExceededError") { this.trim(true); }
        else { this.retry(2000, "mse"); }
      }
    }

    trim(force) {
      const sb = this.sb, v = this.video;
      if (!sb || sb.updating || !sb.buffered.length) return;
      const start = sb.buffered.start(0);
      if (force || v.currentTime - start > 20) {
        try { sb.remove(start, Math.max(start, v.currentTime - 5)); } catch (e) { /* ignore */ }
      }
    }

    keepLive() {
      const sb = this.sb, v = this.video;
      if (!sb || !sb.buffered.length) return;
      const end = sb.buffered.end(sb.buffered.length - 1);
      if (end - v.currentTime > 1.5) v.currentTime = Math.max(0, end - 0.3);
      if (v.paused) v.play().catch(() => {});
      this.trim(false);
    }
  }

  CVMS.Player = Player;
})();
